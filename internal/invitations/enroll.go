package invitations

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func (s *service) enroll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	var email, name, password, code, token, id string
	var keys []string
	if r.URL.Path == "/console/v1/auth/register" {
		var in struct {
			Email    string `json:"email"`
			Name     string `json:"display_name"`
			Code     string `json:"invitation_code"`
			Password string `json:"password"`
		}
		if err := consolehttp.Bind(r, 16384, &in); err != nil {
			reject(w, err)
			return
		}
		email, name, code, password = strings.TrimSpace(in.Email), strings.TrimSpace(in.Name), strings.TrimSpace(in.Code), in.Password
		if !validUser(email, name) || !validCode(code) {
			reject(w, invalid)
			return
		}
		keys = []string{"email:" + strings.ToLower(email), "code:" + string(digest(code))}
	} else {
		var in struct {
			Token    string `json:"invitation_token"`
			Password string `json:"password"`
		}
		if err := consolehttp.Bind(r, 16384, &in); err != nil {
			reject(w, err)
			return
		}
		token, password = in.Token, in.Password
		raw, secret, ok := strings.Cut(token, ".")
		u, err := uuid.Parse(raw)
		if !ok || err != nil || len(secret) != 64 {
			reject(w, unauthorized)
			return
		}
		id = u.String()
		keys = []string{"activation:" + id}
	}
	if len(password) < 12 || len(password) > 1024 {
		reject(w, invalid)
		return
	}
	if !s.reserve(keys...) {
		reject(w, limited)
		return
	}
	ctx := r.Context()
	select {
	case s.hashes <- struct{}{}:
		defer func() { <-s.hashes }()
	case <-ctx.Done():
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		reject(w, invalid)
		return
	}
	if id != "" {
		email, err = s.activate(ctx, id, token, hash)
	} else {
		err = s.register(ctx, email, name, code, hash)
	}
	if err != nil {
		reject(w, err)
		return
	}
	s.clear(keys...)
	s.publish(ctx)
	s.svc.Login(w, r, email, password)
}

func (s *service) register(ctx context.Context, email, name, code, hash string) error {
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, s.db, nil)
	if err != nil {
		return err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	var codeID, group, initial string
	err = tx.QueryRowContext(ctx, `UPDATE registration_invitation_codes SET used_count=used_count+1,last_used_at=`+s.now+`,updated_at=`+s.now+`
 WHERE code_hash=$1 AND enabled AND (expires_at IS NULL OR expires_at>`+s.now+`) AND (max_uses IS NULL OR used_count<max_uses)
 AND EXISTS(SELECT 1 FROM user_groups g WHERE g.id=registration_invitation_codes.user_group_id AND g.deleted_at IS NULL)
 RETURNING id,user_group_id,CAST(initial_balance_amount AS TEXT)`, digest(code)).Scan(&codeID, &group, &initial)
	if errors.Is(err, sql.ErrNoRows) {
		return failure{422, "invalid_registration_code"}
	}
	if err != nil {
		return err
	}
	user := uuid.NewString()
	var version int64
	err = tx.QueryRowContext(ctx, `INSERT INTO users(id,email,display_name,role,status,password_hash,password_changed_at,balance_amount,user_group_id)
 VALUES($1,$2,$3,'user','active',$4,`+s.now+`,$5,$6) ON CONFLICT DO NOTHING RETURNING auth_version`, user, email, name, hash, initial, group).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return failure{409, "registration_email_conflict"}
	}
	if err != nil {
		return err
	}
	after := object{"id": user, "email": email, "display_name": name, "role": "user", "status": "active", "balance_amount": initial, "user_group_id": group, "registration_invitation_code_id": codeID}
	if err = auditChange(ctx, tx, auth.Principal{UserID: user, Role: "user"}, "register", "user", user, uuid.NewString(), object{}, after); err != nil {
		return err
	}
	return routing.Commit(ctx, write)
}

func (s *service) activate(ctx context.Context, id, token, hash string) (string, error) {
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, s.db, nil)
	if err != nil {
		return "", err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	lock := " FOR UPDATE"
	if s.sqlite {
		lock = ""
	}
	var user, email, role string
	var stored []byte
	err = tx.QueryRowContext(ctx, `SELECT i.user_id,i.token_hash,u.email,u.role FROM user_invitations i JOIN users u ON i.user_id=u.id
 WHERE i.id=$1 AND i.revoked_at IS NULL AND i.accepted_at IS NULL AND i.expires_at>`+s.now+` AND u.status='invited' AND NOT u.is_system AND u.deleted_at IS NULL AND u.password_hash IS NULL`+lock, id).Scan(&user, &stored, &email, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", unauthorized
	}
	if err != nil {
		return "", err
	}
	if subtle.ConstantTimeCompare(stored, digest(token)) != 1 {
		return "", unauthorized
	}
	var version int64
	err = tx.QueryRowContext(ctx, `UPDATE users SET password_hash=$1,password_changed_at=`+s.now+`,updated_at=`+s.now+`,status='active',auth_version=auth_version+1 WHERE id=$2 RETURNING auth_version`, hash, user).Scan(&version)
	if err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE user_invitations SET accepted_at=`+s.now+` WHERE id=$1`, id); err != nil {
		return "", err
	}
	if err = auditChange(ctx, tx, auth.Principal{UserID: user, Role: role}, "activate", "user", user, uuid.NewString(), object{}, object{"status": "active", "auth_version": version}); err != nil {
		return "", err
	}
	return email, routing.Commit(ctx, write)
}
