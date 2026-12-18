package probe

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"github.com/google/uuid"
)

const userID = "2c2e3fd5-07e6-4c44-b5c7-cfe47bda2b10"
const keyID = "729d37d8-2ad3-44ef-9e65-bf7e410b0f2f"

func (w *Worker) identity(ctx context.Context) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var valid int
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM users WHERE role='admin' AND status='active' AND deleted_at IS NULL AND NOT is_system LIMIT 1`).Scan(&valid); err != nil {
		return err
	}
	u, err := tx.ExecContext(ctx, `INSERT INTO users(id,display_name,role,status,user_group_id,is_system) VALUES($1,'ai-gateway-system-scheduled-tests-2c2e3fd5','admin','active','00000000-0000-0000-0000-000000000102',TRUE) ON CONFLICT DO NOTHING`, userID)
	if err != nil {
		return err
	}
	permissions := `ARRAY['proxy','models.read']::text[]`
	if w.sqlite {
		permissions = `'["proxy","models.read"]'`
	}
	var key [32]byte
	rand.Read(key[:])
	k, err := tx.ExecContext(ctx, `INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions,is_system) VALUES($1,$2,'system-scheduled-tests',$3,'active',`+permissions+`,TRUE) ON CONFLICT DO NOTHING`, keyID, userID, hex.EncodeToString(key[:]))
	if err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM users u JOIN api_keys k ON k.user_id=u.id WHERE u.id=$1 AND k.id=$2 AND k.is_system AND u.is_system AND k.deleted_at IS NULL AND u.deleted_at IS NULL AND u.status='active' AND u.role='admin' AND k.status='active'`, userID, keyID).Scan(&valid); err != nil {
		return err
	}
	a, _ := u.RowsAffected()
	b, _ := k.RowsAffected()
	if a+b > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_type,action,object_type,object_id,before_redacted,after_redacted) VALUES($1,'system','initialize','system_probe_identity',$2,'{}','{}')`, uuid.NewString(), keyID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
