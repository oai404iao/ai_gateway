package catalog

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/google/uuid"
)

var ErrConflict = errConflict
var ErrInvalid = errInvalid

func CreateTx(ctx context.Context, tx *sql.Tx, sqlite bool, raw json.RawMessage, imported bool) (string, error) {
	var in modelInput
	if err := in.decode(raw); err != nil {
		return "", err
	}
	id := uuid.NewString()
	if err := (catalog{sqlite: sqlite}).save(ctx, tx, id, in, model{}); err != nil {
		return "", err
	}
	if imported {
		now := "now()"
		if sqlite {
			now = "ag_now()"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE models SET last_synced_at=`+now+`,updated_at=`+now+` WHERE id=$1`, id); err != nil {
			return "", err
		}
	}
	return id, nil
}

func ModelTx(ctx context.Context, tx *sql.Tx, id string, lock bool) (model, error) {
	q := selectModel + ` WHERE id=$1 AND deleted_at IS NULL`
	if lock {
		q += " FOR UPDATE"
	}
	return scan(tx.QueryRowContext(ctx, q, id))
}
