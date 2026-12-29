package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

var ErrForbidden = errors.New("forbidden")

type AdminLock int

const (
	ShareAdmin AdminLock = iota
	UpdateAdmin
)

// CheckAdmin rechecks the normal session inside the transaction that uses it.
func CheckAdmin(ctx context.Context, tx *sql.Tx, sqlite bool, p Principal, lock AdminLock) error {
	if p.Role != "admin" || !consolehttp.ValidID(p.UserID) || !consolehttp.ValidID(p.SessionID) {
		return ErrForbidden
	}
	query := `SELECT 1 FROM users u JOIN user_sessions s ON s.user_id=u.id
 WHERE u.id=$1 AND s.id=$2 AND u.auth_version=$3 AND u.role='admin'
 AND u.status='active' AND NOT u.is_system AND u.deleted_at IS NULL AND NOT u.password_change_required
 AND s.purpose='normal' AND s.revoked_at IS NULL AND s.expires_at>$4`
	current := time.Now().UTC()
	var now any = current
	if sqlite {
		now = current.Format(consolehttp.Micros)
	} else if lock == UpdateAdmin {
		query += " FOR UPDATE OF u,s"
	} else {
		query += " FOR SHARE OF u,s"
	}
	var live int
	err := tx.QueryRowContext(ctx, query, p.UserID, p.SessionID, p.AuthVersion, now).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	return err
}
