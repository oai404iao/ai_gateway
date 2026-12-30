package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/store"
)

const billingVersion = 3

var ErrConflict = errors.New("ledger: conflicting immutable request")
var errPendingConflict = fmt.Errorf("%w: different terminal pending", ErrConflict)
var ErrQuota = errors.New("ledger: settled quota exhausted")

func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z") }
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type row struct {
	columns string
	args    []any
}

func (e Event) FactColumns() (string, []any) {
	r := row{`id,started_at,completed_at,user_id,api_key_id,request_source,api_format,api_operation,request_protocol,client_model,upstream_model,model_rule_id,channel_group_id,channel_id,model_id,outcome,cost_amount,peak_pricing`, []any{
		e.ID, timestamp(e.StartedAt), timestamp(e.CompletedAt), e.UserID, e.APIKeyID, e.Source, e.Format, e.Operation, e.Protocol, e.ClientModel, nullable(e.UpstreamModel), nullable(e.ModelRuleID), nullable(e.ChannelGroupID), nullable(e.ChannelID), nullable(e.ModelID), e.Outcome, nullable(e.BillableAmount), e.PeakPricing}}
	r.columns += ",input_tokens,cached_input_tokens,cache_write_tokens,output_tokens,reasoning_tokens"
	if u := e.Usage; u != nil {
		r.args = append(r.args, u.InputTokens, u.CachedInputTokens, u.CacheWriteTokens, u.OutputTokens, u.ReasoningTokens)
	} else {
		r.args = append(r.args, nil, nil, nil, nil, nil)
	}
	r.columns += ",currency,price_unit_tokens,price_effective_at,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,billing_mode,flat_unit_price,billable_units"
	if p := e.Price; p != nil {
		r.args = append(r.args, p.Currency, p.UnitTokens, timestamp(p.EffectiveAt), p.InputUnitPrice, p.CachedInputUnitPrice, p.CacheWriteUnitPrice, p.OutputUnitPrice, p.BillingMode, p.FlatUnitPrice, nullable(e.BillableUnits))
	} else {
		r.args = append(r.args, nil, nil, nil, nil, nil, nil, nil, nil, nil, nullable(e.BillableUnits))
	}
	r.columns += ",upstream_credential_id"
	r.args = append(r.args, nullable(e.UpstreamCredentialID))
	r.columns += ",upstream_outcome,delivery_outcome,usage_state,upstream_status_code,calculated_amount"
	var upstreamStatus any
	if e.UpstreamStatusCode != 0 {
		upstreamStatus = e.UpstreamStatusCode
	}
	r.args = append(r.args, nullable(e.UpstreamOutcome), nullable(e.DeliveryOutcome), nullable(e.UsageState), upstreamStatus, nullable(e.CalculatedAmount))
	return r.columns, r.args
}

func (r row) insertFact(ctx context.Context, tx *sql.Tx) error {
	params := make([]string, len(r.args))
	for i := range params {
		params[i] = fmt.Sprintf("$%d", i+1)
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO request_metering_facts ("+r.columns+") VALUES ("+strings.Join(params, ",")+") ON CONFLICT(id) DO NOTHING", r.args...)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrConflict
	}
	return err
}

func (p *Pipeline) checkIdentity(ctx context.Context, tx *sql.Tx, sqlite bool) error {
	if p.blocked.Load() {
		return errUnavailable
	}
	table := "public._gateway_database_identity"
	if sqlite {
		table = "_gateway_sqlite_identity"
	}
	query := `SELECT CAST(database_id AS TEXT) FROM ` + table
	if !sqlite {
		query += ` FOR SHARE`
	}
	var id string
	if err := tx.QueryRowContext(ctx, query).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			p.blocked.Store(true)
			slog.Error("ledger database identity missing; admission stopped")
		}
		return err
	}
	p.identity.CompareAndSwap(nil, &id)
	if id == "" || id != *p.identity.Load() {
		p.blocked.Store(true)
		slog.Error("ledger database identity changed; admission stopped")
		return errors.New("ledger: database identity changed")
	}
	return nil
}

func (p *Pipeline) Admit(ctx context.Context, db *sql.DB, sqlite bool, e Event) error {
	return p.AdmitWithQuota(ctx, db, sqlite, e, nil)
}

func quotaUsed(ctx context.Context, tx *sql.Tx, e Event) (*big.Rat, error) {
	var amount string
	if err := tx.QueryRowContext(ctx, `SELECT CAST(quota_used_amount AS TEXT) FROM api_keys WHERE id=$1 AND user_id=$2`, e.APIKeyID, e.UserID).Scan(&amount); err != nil {
		return nil, err
	}
	used, ok := new(big.Rat).SetString(amount)
	if !ok {
		return nil, errDecimal
	}
	return used, nil
}

func (p *Pipeline) AdmitWithQuota(ctx context.Context, db *sql.DB, sqlite bool, e Event, limit *big.Rat) error {
	return p.admit(ctx, db, sqlite, e, limit, nil)
}

func (p *Pipeline) AdmitProbe(ctx context.Context, db *sql.DB, sqlite bool, e Event, check func(context.Context, *sql.Tx) error) error {
	return p.admit(ctx, db, sqlite, e, nil, check)
}

func (p *Pipeline) admit(ctx context.Context, db *sql.DB, sqlite bool, e Event, limit *big.Rat, check func(context.Context, *sql.Tx) error) (result error) {
	defer func() { p.checkFailure(result) }()
	ctx, end := context.WithTimeout(ctx, 5*time.Second)
	defer end()
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.blocked.Load() {
		return errors.New("ledger: integrity failure")
	}
	p.mu.Lock()
	if p.sealed {
		p.mu.Unlock()
		return errUnavailable
	}
	if p.first == nil {
		p.first = make(map[string]struct{})
	}
	p.first[e.ID] = struct{}{}
	p.mu.Unlock()
	defer func() {
		if result != nil && !errors.Is(result, errAdmissionUnknown) {
			p.mu.Lock()
			delete(p.first, e.ID)
			p.mu.Unlock()
		}
	}()
	// pgx commits with BeginTx's context. Honor cancellation until the commit
	// decision, then keep the same absolute deadline for its acknowledgement.
	deadline, _ := ctx.Deadline()
	commit, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	tx, err := db.BeginTx(commit, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = p.checkIdentity(ctx, tx, sqlite); err != nil {
		return err
	}
	if check != nil {
		if err = check(ctx, tx); err != nil {
			return err
		}
	}
	// A lost COMMIT acknowledgement can leave the runtime behind the database.
	if limit != nil {
		used, err := quotaUsed(ctx, tx, e)
		if err != nil {
			return err
		}
		if used.Cmp(limit) >= 0 {
			if p.OnSettled != nil {
				p.OnSettled(e.APIKeyID, used)
			}
			return ErrQuota
		}
	}
	if !p.Stats().Available {
		return errUnavailable
	}
	err = updateOne(ctx, tx, `INSERT INTO request_intents(id,user_id,api_key_id,started_at,api_operation,client_model) SELECT $1,user_id,id,$2,$3,$4 FROM api_keys WHERE id=$5 AND user_id=$6`, e.ID, timestamp(e.StartedAt), e.Operation, e.ClientModel, e.APIKeyID, e.UserID)
	if err != nil {
		return err
	}
	if ctx.Err() != nil || !stop() {
		return ctx.Err()
	}
	err = tx.Commit()
	if err == nil || store.CommitRejected(err) || err == sql.ErrTxDone && commit.Err() != nil || tx.Rollback() == nil {
		return err
	}
	p.mu.Lock()
	delete(p.first, e.ID)
	p.unknownAdmissions = append(p.unknownAdmissions, e.ID)
	p.mu.Unlock()
	slog.Error("accounting_admission_commit_unknown", "id", e.ID)
	return errors.Join(errAdmissionUnknown, err)
}

// Check the intent before submitting potentially out-of-range fields to SQL.
// SQLite already holds the writer lock; PostgreSQL locks this UUID until commit.
func (e Event) claimIntent(ctx context.Context, tx *sql.Tx, sqlite bool) (bool, error) {
	query := `SELECT CAST(user_id AS TEXT)=$1 AND CAST(api_key_id AS TEXT)=$2
 AND started_at=$3 AND api_operation=$4 AND client_model=$5
 AND failure_code IS NULL AND failed_terminal IS NULL FROM request_intents WHERE id=$6`
	if !sqlite {
		query += ` FOR UPDATE`
	}
	var matches bool
	err := tx.QueryRowContext(ctx, query, e.UserID, e.APIKeyID, timestamp(e.StartedAt), e.Operation, e.ClientModel, e.ID).Scan(&matches)
	if errors.Is(err, sql.ErrNoRows) {
		var digest []byte
		err = tx.QueryRowContext(ctx, `SELECT terminal_digest FROM request_metering_facts WHERE id=$1`, e.ID).Scan(&digest)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !bytes.Equal(digest, e.frozen[:]) {
			return false, ErrConflict
		}
		return false, err
	}
	if err == nil && !matches {
		return false, ErrConflict
	}
	return matches, err
}

func (p *Pipeline) Persist(ctx context.Context, db *sql.DB, sqlite bool, e Event) (result error) {
	defer func() { p.checkFailure(result) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(payload)
	p.mu.Lock()
	item, pending := p.retry[e.ID]
	p.mu.Unlock()
	if pending && (item.event.frozen != digest || digest != e.frozen) {
		return errPendingConflict
	}
	if digest != e.frozen {
		return ErrConflict
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = p.checkIdentity(ctx, tx, sqlite); err != nil {
		return err
	}
	if sqlite {
		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return err
		}
	}
	added, err := e.claimIntent(ctx, tx, sqlite)
	if err != nil {
		return err
	}
	if added {
		var fact row
		fact.columns, fact.args = e.FactColumns()
		fact.columns += ",billing_version,terminal_digest"
		fact.args = append(fact.args, e.BillingVersion, digest[:])
		if err = fact.insertFact(ctx, tx); err != nil {
			return err
		}
		if e.BillableAmount != "" {
			if err = settle(ctx, tx, sqlite, e.ID); err != nil {
				return err
			}
		}
		if err = updateOne(ctx, tx, `DELETE FROM request_intents WHERE id=$1 AND failure_code IS NULL AND failed_terminal IS NULL`, e.ID); err != nil {
			return err
		}
	}
	var used *big.Rat
	if e.BillableAmount != "" {
		used, err = quotaUsed(ctx, tx, e)
		if err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		if added {
			return fmt.Errorf("%w: %w", errCommitUnknown, err)
		}
		return err
	}
	if used != nil && p.OnSettled != nil {
		p.OnSettled(e.APIKeyID, used)
	}
	// A matching retry can be the first confirmation of a lost COMMIT reply.
	p.mu.Lock()
	delete(p.first, e.ID)
	if item, ok := p.retry[e.ID]; ok && item.event.frozen == digest {
		delete(p.retry, e.ID)
		added = added || item.unconfirmed
	}
	p.mu.Unlock()
	if added {
		p.committed.Add(1)
		if used != nil {
			p.settled.Add(1)
		}
	}
	return nil
}
