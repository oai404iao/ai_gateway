package invitations

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func (s *service) invite(r *http.Request, p auth.Principal) (object, error) {
	uid := r.PathValue("id")
	var in struct {
		Email   string  `json:"email"`
		Name    string  `json:"display_name"`
		Role    string  `json:"role"`
		Balance string  `json:"initial_balance_amount"`
		Group   *string `json:"user_group_id"`
		Policy  *string `json:"default_api_key_policy_id"`
	}
	if uid == "" {
		if err := consolehttp.Bind(r, consolehttp.BodyLimit, &in); err != nil {
			return nil, err
		}
		in.Email = strings.TrimSpace(in.Email)
		if !validUser(in.Email, in.Name) || in.Role != "user" && in.Role != "admin" {
			return nil, invalid
		}
	}
	ctx := r.Context()
	routing.Writing(ctx)
	write, err := s.begin(ctx, p, true)
	if err != nil {
		return nil, err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	before := object{}
	action := "invite"
	var updated string
	if uid == "" {
		if in.Group == nil {
			g := "00000000-0000-0000-0000-000000000101"
			if in.Role == "admin" {
				g = "00000000-0000-0000-0000-000000000102"
			}
			in.Group = &g
		}
		if err = checkGroup(ctx, tx, *in.Group); err != nil {
			return nil, err
		}
		if in.Policy != nil {
			if uuid.Validate(*in.Policy) != nil {
				return nil, invalid
			}
			var enabled bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM api_key_policies WHERE id=$1 AND enabled)`, *in.Policy).Scan(&enabled)
			if err != nil {
				return nil, err
			}
			if !enabled {
				return nil, invalid
			}
		}
		in.Balance, err = balance(in.Balance)
		if err != nil {
			return nil, err
		}
		uid = uuid.NewString()
		err = tx.QueryRowContext(ctx, `INSERT INTO users(id,email,display_name,role,status,balance_amount,user_group_id,default_api_key_policy_id) VALUES($1,$2,$3,$4,'invited',$5,$6,$7) RETURNING updated_at`, uid, in.Email, in.Name, in.Role, in.Balance, *in.Group, in.Policy).Scan(&updated)
		if err != nil {
			return nil, err
		}
	} else {
		action = "reinvite"
		var status string
		var eligible bool
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(email,''),display_name,role,status,CAST(balance_amount AS TEXT),user_group_id,default_api_key_policy_id,updated_at,password_hash IS NULL FROM users WHERE id=$1 AND NOT is_system AND deleted_at IS NULL`, uid).Scan(&in.Email, &in.Name, &in.Role, &status, &in.Balance, &in.Group, &in.Policy, &updated, &eligible)
		if err != nil {
			return nil, err
		}
		if !eligible || in.Email == "" || status != "invited" && status != "suspended" && status != "disabled" {
			return nil, invalid
		}
		before = object{"id": uid, "email": in.Email, "display_name": in.Name, "role": in.Role, "status": status, "updated_at": updated}
		_, err = tx.ExecContext(ctx, `UPDATE user_invitations SET revoked_at=`+s.now+` WHERE user_id=$1 AND accepted_at IS NULL AND revoked_at IS NULL`, uid)
		if err != nil {
			return nil, err
		}
		err = tx.QueryRowContext(ctx, `UPDATE users SET status='invited',auth_version=auth_version+1,updated_at=`+s.now+` WHERE id=$1 AND password_hash IS NULL RETURNING updated_at`, uid).Scan(&updated)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE user_sessions SET revoked_at=`+s.now+` WHERE user_id=$1 AND revoked_at IS NULL`, uid); err != nil {
			return nil, err
		}
	}
	id, corr := uuid.NewString(), uuid.NewString()
	var secret [32]byte
	rand.Read(secret[:])
	token := id + "." + hex.EncodeToString(secret[:])
	expiry := time.Now().UTC().Add(7 * 24 * time.Hour).Truncate(time.Microsecond)
	_, err = tx.ExecContext(ctx, `INSERT INTO user_invitations(id,user_id,invited_by,token_hash,expires_at) VALUES($1,$2,$3,$4,$5)`, id, uid, p.UserID, digest(token), s.stamp(expiry))
	if err != nil {
		return nil, err
	}
	after := object{"id": uid, "email": in.Email, "display_name": in.Name, "role": in.Role, "status": "invited", "balance_amount": in.Balance, "user_group_id": in.Group, "default_api_key_policy_id": in.Policy, "updated_at": updated, "invitation_id": id, "invitation_expires_at": expiry}
	if err = auditChange(ctx, tx, p, action, "user", uid, corr, before, after); err != nil {
		return nil, err
	}
	if err = routing.Commit(ctx, write); err != nil {
		return nil, err
	}
	s.publish(ctx)
	return object{"id": id, "user_id": uid, "invitation_token": token, "expires_at": expiry, "correlation_id": corr}, nil
}

func (s *service) temporary(r *http.Request, p auth.Principal) (object, error) {
	uid := r.PathValue("id")
	if uid == p.UserID {
		return nil, failure{409, "cannot_reset_self"}
	}
	var in struct {
		Password string `json:"current_password"`
	}
	if err := consolehttp.Bind(r, consolehttp.BodyLimit, &in); err != nil {
		return nil, err
	}
	if len(in.Password) < 12 || len(in.Password) > 1024 {
		return nil, invalid
	}
	key := "reset:" + p.UserID
	if !s.reserve(key) {
		return nil, limited
	}
	ctx := r.Context()
	routing.Writing(ctx)
	select {
	case s.hashes <- struct{}{}:
		defer func() { <-s.hashes }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var adminHash string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=$1 AND auth_version=$2 AND role='admin' AND status='active' AND NOT password_change_required AND deleted_at IS NULL`, p.UserID, p.AuthVersion).Scan(&adminHash)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err != nil || !auth.VerifyPassword(adminHash, in.Password) {
		return nil, failure{403, "reauthentication_failed"}
	}
	s.clear(key)
	var random [18]byte
	rand.Read(random[:])
	raw := "AGW-" + base64.RawURLEncoding.EncodeToString(random[:])
	hash, err := auth.HashPassword(raw)
	if err != nil {
		return nil, err
	}
	write, err := s.begin(ctx, p, true)
	if err != nil {
		return nil, err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	var active, change bool
	var version int64
	err = tx.QueryRowContext(ctx, `SELECT status='active' AND password_hash IS NOT NULL,password_change_required,auth_version FROM users WHERE id=$1 AND NOT is_system AND deleted_at IS NULL`, uid).Scan(&active, &change, &version)
	if err != nil {
		return nil, err
	}
	if !active {
		return nil, failure{422, "temporary_password_unavailable"}
	}
	expiry := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	var next int64
	err = tx.QueryRowContext(ctx, `UPDATE users SET password_hash=$1,password_change_required=TRUE,temporary_password_issued_at=`+s.now+`,temporary_password_expires_at=$2,auth_version=auth_version+1,updated_at=`+s.now+` WHERE id=$3 AND auth_version=$4 RETURNING auth_version`, hash, s.stamp(expiry), uid, version).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, conflict
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE user_sessions SET revoked_at=`+s.now+` WHERE user_id=$1 AND revoked_at IS NULL`, uid); err != nil {
		return nil, err
	}
	corr := uuid.NewString()
	before := object{"id": uid, "password_change_required": change, "auth_version": version}
	after := object{"id": uid, "password_change_required": true, "auth_version": next, "temporary_password_expires_at": expiry}
	if err = auditChange(ctx, tx, p, "issue_temporary_password", "user", uid, corr, before, after); err != nil {
		return nil, err
	}
	if err = routing.Commit(ctx, write); err != nil {
		return nil, err
	}
	s.publish(ctx)
	return object{"user_id": uid, "temporary_password": raw, "expires_at": expiry, "correlation_id": corr}, nil
}
