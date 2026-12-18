package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const schemaVersion = 12

var ErrConflict = errors.New("ledger: conflicting immutable request")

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

func (e Event) record(projection bool) row {
	r := row{`id,started_at,completed_at,user_id,api_key_id,request_source,api_format,api_operation,request_protocol,client_model,upstream_model,model_rule_id,channel_group_id,channel_id,model_id,outcome,cost_amount,peak_pricing`, []any{
		e.ID, timestamp(e.StartedAt), timestamp(e.CompletedAt), e.UserID, e.APIKeyID, e.Source, e.Format, e.Operation, e.Protocol, e.ClientModel, nullable(e.UpstreamModel), nullable(e.ModelRuleID), nullable(e.ChannelGroupID), nullable(e.ChannelID), nullable(e.ModelID), e.Outcome, nullable(e.CostAmount), e.PeakPricing}}
	r.columns += ",input_tokens,cached_input_tokens,cache_write_tokens,output_tokens,reasoning_tokens"
	if u := e.Usage; u != nil {
		r.args = append(r.args, u.InputTokens, u.CachedInputTokens, u.CacheWriteTokens, u.OutputTokens, u.ReasoningTokens)
	} else {
		r.args = append(r.args, nil, nil, nil, nil, nil)
	}
	r.columns += ",currency,price_unit_tokens,price_effective_at,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price"
	if p := e.Price; p != nil {
		r.args = append(r.args, p.Currency, p.UnitTokens, timestamp(p.EffectiveAt), p.InputUnitPrice, p.CachedInputUnitPrice, p.CacheWriteUnitPrice, p.OutputUnitPrice)
	} else {
		r.args = append(r.args, nil, nil, nil, nil, nil, nil, nil)
	}
	if !projection {
		r.columns += ",upstream_credential_id"
		r.args = append(r.args, nullable(e.UpstreamCredentialID))
	} else {
		var status any
		if e.StatusCode != 0 {
			status = e.StatusCode
		}
		r.columns += ",response_status_code,ttft_ms,total_duration_ms,output_tokens_per_second,error_code,error_summary,reasoning_effort,requested_service_tier,service_tier,response_model"
		r.args = append(r.args, status, e.TTFTMS, e.TotalDurationMS, e.rate(), nullable(e.ErrorCode), nullable(e.ErrorSummary), nullable(e.ReasoningEffort), nullable(e.RequestedServiceTier), nullable(e.ServiceTier), nullable(e.ResponseModel))
	}
	return r
}

func (r row) insert(ctx context.Context, tx *sql.Tx, table string) (bool, error) {
	names := strings.Split(r.columns, ",")
	params := make([]string, len(names))
	equal := make([]string, len(names))
	for i, col := range names {
		params[i] = fmt.Sprintf("$%d", i+1)
		equal[i] = col + " IS NOT DISTINCT FROM " + params[i]
	}
	equal[0] = "id=$1"
	result, err := tx.ExecContext(ctx, "INSERT INTO "+table+" ("+r.columns+") VALUES ("+strings.Join(params, ",")+") ON CONFLICT(id) DO NOTHING", r.args...)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count > 0 {
		return count == 1, err
	}
	var same bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+" WHERE "+strings.Join(equal, " AND ")+")", r.args...).Scan(&same)
	if err == nil && !same {
		return false, ErrConflict
	}
	return false, err
}

func Persist(ctx context.Context, db *sql.DB, sqlite bool, e Event) error {
	return new(Pipeline).Persist(ctx, db, sqlite, e)
}

func (p *Pipeline) Ingest(ctx context.Context, db *sql.DB, sqlite bool, id string, payload []byte) (Event, error) {
	var e Event
	if json.Unmarshal(payload, &e) != nil || e.ID != id {
		p.ingressFailures.Add(1)
		return Event{}, errors.New("invalid terminal event")
	}
	return e, p.Persist(ctx, db, sqlite, e)
}

func (p *Pipeline) Persist(ctx context.Context, db *sql.DB, sqlite bool, e Event) error {
	if err := e.normalize(); err != nil {
		p.ingressFailures.Add(1)
		return err
	}
	payload, err := json.Marshal(e)
	if err != nil {
		p.ingressFailures.Add(1)
		return err
	}
	pending, err := p.stage(ctx, db, sqlite, e, payload)
	if err != nil {
		p.ingressFailures.Add(1)
		return fmt.Errorf("stage: %w", err)
	}
	var settlementErr error
	if e.CostAmount != "" {
		settlementErr = p.settle(ctx, db, sqlite, e.ID)
	}
	projectionErr := p.project(ctx, db, e, payload, pending)
	return errors.Join(settlementErr, projectionErr)
}

func (p *Pipeline) stage(ctx context.Context, db *sql.DB, sqlite bool, e Event, payload []byte) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if sqlite {
		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return false, err
		}
	}
	added, err := e.record(false).insert(ctx, tx, "request_metering_facts")
	if err != nil {
		return false, err
	}
	pending := added
	if !added {
		err = tx.QueryRowContext(ctx, `WITH pending AS (SELECT schema_version,payload FROM request_log_ingest WHERE request_log_id=$1) SELECT schema_version=$2 AND payload=$3 FROM pending`, e.ID, schemaVersion, payload).Scan(&pending)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			pending = false
		case err != nil:
			return false, err
		case !pending:
			return false, ErrConflict
		}
	} else {
		var owned bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM api_keys WHERE id=$1 AND user_id=$2)`, e.APIKeyID, e.UserID).Scan(&owned); err != nil {
			return false, err
		}
		if !owned {
			return false, errors.New("ledger: invalid key ownership")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO request_log_ingest(request_log_id,schema_version,payload,metered_at) VALUES($1,$2,$3,$4)`, e.ID, schemaVersion, payload, timestamp(time.Now()))
		if err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO request_settlement_pending(request_id,completed_at) SELECT id,completed_at FROM request_metering_facts WHERE id=$1 AND amount_state IN ('priced','zero_by_policy')`, e.ID)
		if err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err == nil && added {
		p.ingress.Add(1)
	}
	return pending, err
}

func (p *Pipeline) project(ctx context.Context, db *sql.DB, e Event, payload []byte, pending bool) (err error) {
	defer func() {
		if err != nil {
			p.projectionFailures.Add(1)
			if pending {
				p.deferred.Add(1)
			}
		}
	}()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	added, err := e.record(true).insert(ctx, tx, "request_logs")
	if err != nil {
		return fmt.Errorf("projection: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM request_log_ingest WHERE request_log_id=$1 AND schema_version=$2 AND payload=$3 AND metered_at IS NOT NULL`, e.ID, schemaVersion, payload); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil && added {
		p.projected.Add(1)
	}
	return err
}
