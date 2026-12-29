package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

func (s *Service) handleReset(w http.ResponseWriter, r *http.Request) {
	c, err := s.authenticate(r)
	if err != nil {
		fail(w, err)
		return
	}
	if c.Purpose != "password_change" {
		consolehttp.Error(w, 409, "password_reset_not_required")
		return
	}
	var in struct {
		NewPassword string `json:"new_password"`
	}
	if !consolehttp.Read(w, r, s.cfg.AuthBodyBytes, &in) {
		return
	}
	if !validPassword(in.NewPassword) {
		consolehttp.Error(w, 422, "request rejected")
		return
	}
	select {
	case s.hashes <- struct{}{}:
		defer func() { <-s.hashes }()
	case <-r.Context().Done():
		return
	}
	var old string
	err = s.db.QueryRowContext(r.Context(), `SELECT password_hash FROM users WHERE id=$1 AND auth_version=$2`, c.Subject, c.AuthVersion).Scan(&old)
	if err != nil {
		fail(w, errUnauthorized)
		return
	}
	if verifyPassword(old, in.NewPassword) {
		consolehttp.Error(w, 422, "new_password_matches_temporary")
		return
	}
	hash, err := HashPassword(in.NewPassword)
	if err != nil {
		fail(w, err)
		return
	}
	i, err := s.reset(r.Context(), c, hash, sessionAgent(r))
	respondSession(w, i, err)
}

func (s *Service) reset(ctx context.Context, c claims, hash string, agent any) (issued, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return issued{}, err
	}
	defer tx.Rollback()
	now := s.stamp(time.Now())
	lock := " FOR UPDATE"
	if s.sqlite {
		lock = ""
		if _, err = tx.ExecContext(ctx, `UPDATE user_sessions SET id=id WHERE FALSE`); err != nil {
			return issued{}, err
		}
	}
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+sessionJoin+` AND u.id=$3 AND u.auth_version=$4 AND s.purpose='password_change'`+lock, c.SessionID, now, c.Subject, c.AuthVersion))
	if err != nil {
		return issued{}, err
	}
	updated := "$2"
	if s.sqlite {
		updated = "ag_now()"
	}
	err = tx.QueryRowContext(ctx, `UPDATE users SET updated_at=`+updated+`,password_hash=$1,password_changed_at=$2,auth_version=auth_version+1,password_change_required=FALSE,temporary_password_issued_at=NULL,temporary_password_expires_at=NULL WHERE id=$3 AND auth_version=$4 RETURNING auth_version`, hash, now, u.ID, u.version).Scan(&u.version)
	if errors.Is(err, sql.ErrNoRows) {
		return issued{}, errUnauthorized
	}
	if err != nil {
		return issued{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE user_sessions SET revoked_at=$1 WHERE user_id=$2 AND revoked_at IS NULL`, now, u.ID)
	if err != nil {
		return issued{}, err
	}
	err = audit.Insert(ctx, tx, audit.Entry{
		Actor:  audit.User(u.ID, u.Role),
		Action: "complete_password_reset", ObjectType: "user", ObjectID: u.ID,
		CorrelationID: uuid.NewString(),
		Before:        `{"password_change_required":true}`,
		After:         `{"password_change_required":false}`,
		OccurredAt:    now,
	})
	if err != nil {
		return issued{}, err
	}
	u.ChangeRequired = false
	u.TemporaryExpiry = nil
	sid := uuid.NewString()
	i, err := s.issue(u, sid)
	if err != nil {
		return issued{}, err
	}
	if err = s.insertSession(ctx, tx, sid, i, agent); err != nil {
		return issued{}, err
	}
	return i, tx.Commit()
}
