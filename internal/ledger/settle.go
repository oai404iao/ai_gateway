package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

func settle(ctx context.Context, tx *sql.Tx, sqlite bool, id string) error {
	var cost string
	err := tx.QueryRowContext(ctx, `INSERT INTO request_settlements(request_id,cost_amount,currency)
 SELECT id,cost_amount,currency FROM request_metering_facts WHERE id=$1 AND amount_state IN ('priced','zero_by_policy')
 ON CONFLICT(request_id) DO NOTHING RETURNING CAST(cost_amount AS TEXT)`, id).Scan(&cost)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("claim: %w", err)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	var user, key string
	err = tx.QueryRowContext(ctx, `SELECT CAST(f.user_id AS TEXT),CAST(f.api_key_id AS TEXT) FROM request_metering_facts f JOIN api_keys k ON k.id=f.api_key_id AND k.user_id=f.user_id WHERE f.id=$1`, id).Scan(&user, &key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		return fmt.Errorf("key owner: %w", err)
	}
	if strings.Trim(cost, "0.") == "" {
		return nil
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
	return nil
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
