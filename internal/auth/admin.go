package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
)

const adminGroupID = "00000000-0000-0000-0000-000000000102"

func BootstrapAdmin(ctx context.Context, db *sql.DB, sqlite bool, email, displayName, password string) error {
	if strings.TrimSpace(email) == "" || strings.TrimSpace(displayName) == "" {
		return errors.New("administrator email and display name are required")
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	id := uuid.NewString()
	result, err := tx.ExecContext(ctx, `INSERT INTO users(id,email,display_name,role,status,password_hash,password_changed_at,user_group_id)
 SELECT $1,$2,$3,'admin','active',$4,`+now+`,$5
 WHERE NOT EXISTS (SELECT 1 FROM users WHERE status='active' AND role='admin')`, id, email, displayName, hash, adminGroupID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("active administrator already exists")
	}
	after := map[string]any{"id": id, "email": email, "display_name": displayName, "role": "admin", "status": "active"}
	if err = systemAudit(ctx, tx, "bootstrap", id, map[string]any{}, after); err != nil {
		return err
	}
	return tx.Commit()
}

func ResetAdminPassword(ctx context.Context, db *sql.DB, sqlite bool, email, password string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now, lower := "now()", "lower"
	if sqlite {
		now, lower = "ag_now()", "ag_lower"
	}
	var id, storedEmail string
	var version int64
	err = tx.QueryRowContext(ctx, `UPDATE users SET password_hash=$1,password_changed_at=`+now+`,updated_at=`+now+`,
 auth_version=auth_version+1,password_change_required=FALSE,temporary_password_issued_at=NULL,temporary_password_expires_at=NULL
 WHERE `+lower+`(email)=`+lower+`($2) AND role='admin' AND status='active' AND deleted_at IS NULL
 RETURNING id,email,auth_version`, hash, email).Scan(&id, &storedEmail, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("no active administrator exists with the supplied email")
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE user_sessions SET revoked_at=`+now+` WHERE user_id=$1 AND revoked_at IS NULL`, id); err != nil {
		return err
	}
	before := map[string]any{"email": storedEmail, "role": "admin", "status": "active"}
	after := map[string]any{"email": storedEmail, "role": "admin", "status": "active", "auth_version": version, "password_changed": true}
	if err = systemAudit(ctx, tx, "reset_password", id, before, after); err != nil {
		return err
	}
	return tx.Commit()
}

func systemAudit(ctx context.Context, tx *sql.Tx, action, id string, before, after map[string]any) error {
	b, err := json.Marshal(before)
	if err != nil {
		return err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_type,action,object_type,object_id,before_redacted,after_redacted,correlation_id)
 VALUES($1,'system',$2,'user',$3,$4,$5,$6)`, uuid.NewString(), action, id, string(b), string(a), uuid.NewString())
	return err
}
