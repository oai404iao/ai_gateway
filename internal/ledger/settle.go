package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

func (p *Pipeline) settle(ctx context.Context, db *sql.DB, sqlite bool, id string) (err error) {
	defer func() {
		if err != nil {
			p.settlementFailures.Add(1)
		}
	}()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if sqlite {
		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return err
		}
	}
	var cost string
	err = tx.QueryRowContext(ctx, `INSERT INTO request_settlements(request_id,cost_amount,currency)
 SELECT id,cost_amount,currency FROM request_metering_facts WHERE id=$1 AND amount_state IN ('priced','zero_by_policy')
 ON CONFLICT(request_id) DO NOTHING RETURNING CAST(cost_amount AS TEXT)`, id).Scan(&cost)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("claim: %w", err)
	}
	claimed := err == nil
	if claimed {
		var user, key string
		err = tx.QueryRowContext(ctx, `SELECT CAST(f.user_id AS TEXT),CAST(f.api_key_id AS TEXT) FROM request_metering_facts f JOIN api_keys k ON k.id=f.api_key_id AND k.user_id=f.user_id WHERE f.id=$1`, id).Scan(&user, &key)
		if err != nil {
			return fmt.Errorf("key owner: %w", err)
		}
		balance, quota := cost, cost
		updateUser, updateKey := `UPDATE users SET balance_amount=balance_amount-$1 WHERE id=$2`, `UPDATE api_keys SET quota_used_amount=quota_used_amount+$1 WHERE id=$2 AND user_id=$3`
		if sqlite {
			var oldBalance, oldQuota string
			err = tx.QueryRowContext(ctx, `SELECT u.balance_amount,k.quota_used_amount FROM users u JOIN api_keys k ON k.user_id=u.id WHERE u.id=$1 AND k.id=$2`, user, key).Scan(&oldBalance, &oldQuota)
			if err != nil {
				return err
			}
			balance, err = adjust(oldBalance, cost, true)
			if err != nil {
				return err
			}
			quota, err = adjust(oldQuota, cost, false)
			if err != nil {
				return err
			}
			updateUser = `UPDATE users SET balance_amount=$1,updated_at=ag_now() WHERE id=$2`
			updateKey = `UPDATE api_keys SET quota_used_amount=$1,updated_at=ag_now() WHERE id=$2 AND user_id=$3`
		}
		if err = updateOne(ctx, tx, updateUser, balance, user); err != nil {
			return err
		}
		if err = updateOne(ctx, tx, updateKey, quota, key, user); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM request_settlement_pending WHERE request_id=$1`, id); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil && claimed {
		p.settled.Add(1)
	}
	return err
}

func updateOne(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	r, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("ledger: settlement target missing")
	}
	return nil
}

// Recover drains committed work after a crash between metering, projection and settlement.
func Recover(ctx context.Context, db *sql.DB, sqlite bool) error {
	return new(Pipeline).Recover(ctx, db, sqlite)
}

func (p *Pipeline) Recover(ctx context.Context, db *sql.DB, sqlite bool) error {
	for {
		var id string
		err := db.QueryRowContext(ctx, `SELECT CAST(request_id AS TEXT) FROM request_settlement_pending ORDER BY completed_at,request_id LIMIT 1`).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		if err = p.settle(ctx, db, sqlite, id); err != nil {
			return err
		}
	}
	for {
		var payload []byte
		var id string
		var version int
		var metered bool
		err := db.QueryRowContext(ctx, `SELECT CAST(request_log_id AS TEXT),schema_version,payload,metered_at IS NOT NULL FROM request_log_ingest ORDER BY sequence LIMIT 1`).Scan(&id, &version, &payload, &metered)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var e Event
		if !metered || version != schemaVersion || json.Unmarshal(payload, &e) != nil || e.ID != id {
			return errors.New("ledger: invalid or unsupported ingress record")
		}
		if err = e.normalize(); err != nil {
			return err
		}
		if err = p.project(ctx, db, e, payload, true); err != nil {
			return err
		}
	}
}
