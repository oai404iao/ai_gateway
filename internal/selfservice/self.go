package selfservice

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type service struct {
	db       *sql.DB
	sqlite   bool
	now      string
	reload   func(context.Context) error
	mu       sync.Mutex
	failures map[string]attempt
	hashes   chan struct{}
}
type attempt struct {
	start time.Time
	count int
}
type obj map[string]any
type endpoint func(*http.Request, auth.Principal) (any, error)
type problem struct {
	status int
	msg    string
}

func (e problem) Error() string { return e.msg }

var invalid = problem{422, "request rejected"}
var conflict = problem{409, "conflict"}
var unauthorized = problem{401, "unauthorized"}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	s := &service{db: db, sqlite: sqlite, now: "now()", reload: reload, failures: map[string]attempt{}, hashes: make(chan struct{}, 2)}
	if sqlite {
		s.now = "ag_now()"
	}
	bind := func(method, path string, status int, handler endpoint) {
		m.HandleFunc(method+" /console/v1/me"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			code := status
			p, admitted := auth.RequireSession(w, r, svc.Authenticate)
			if !admitted {
				return
			}
			var result any
			var err error
			if id := r.PathValue("id"); id != "" {
				v, e := uuid.Parse(id)
				if e != nil {
					err = problem{422, "invalid id"}
				} else {
					r.SetPathValue("id", v.String())
				}
			}
			if err == nil {
				result, err = handler(r, p)
			}
			if err != nil {
				if consolehttp.RequestError(w, err) {
					return
				}
				e := problem{500, "Console operation failed"}
				if errors.Is(err, sql.ErrNoRows) {
					e = problem{404, "not found"}
				} else if !errors.As(err, &e) && strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
					e = conflict
				}
				code = e.status
				result = obj{"error": e.msg}
			} else if method == "DELETE" && r.PathValue("id") == p.SessionID {
				http.SetCookie(w, &http.Cookie{Name: "__Host-ai_gateway_refresh", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
			}
			consolehttp.Write(w, code, result)
		})
	}
	bind("POST", "/password", 204, s.password)
	bind("DELETE", "/sessions", 204, s.sessions)
	bind("DELETE", "/sessions/{id}", 204, s.sessions)
	bind("PATCH", "", 200, s.profile)
	bind("GET", "/api-hosts", 200, s.hosts)
	bind("GET", "/api-key-options", 200, s.options)
	bind("POST", "/api-keys", 201, s.keys)
	bind("PUT", "/api-keys/{id}", 200, s.keys)
	bind("POST", "/api-keys/{id}/revoke", 200, s.keys)
	bind("DELETE", "/api-keys/{id}", 200, s.keys)
}

func (s *service) sessions(r *http.Request, p auth.Principal) (any, error) {
	id := r.PathValue("id")
	q := `UPDATE user_sessions SET revoked_at=` + s.now + ` WHERE user_id=$1 AND revoked_at IS NULL AND `
	if id == "" {
		_, err := s.db.ExecContext(r.Context(), q+`id<>$2 AND expires_at>`+s.now, p.UserID, p.SessionID)
		return nil, err
	}
	var found string
	err := s.db.QueryRowContext(r.Context(), q+`id=$2 RETURNING id`, p.UserID, id).Scan(&found)
	return nil, err
}

func (s *service) profile(r *http.Request, p auth.Principal) (any, error) {
	var input struct {
		Name string `json:"display_name"`
	}
	if err := consolehttp.Bind(r, consolehttp.BodyLimit, &input); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.Name) == "" || len(input.Name) > 200 {
		return nil, invalid
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var email *string
	var role, status, balance, created, updated string
	err = tx.QueryRowContext(ctx, `UPDATE users SET display_name=$1,updated_at=`+s.now+` WHERE id=$2 AND auth_version=$3 AND status='active' AND deleted_at IS NULL RETURNING email,role,status,CAST(balance_amount AS TEXT),created_at,updated_at`, input.Name, p.UserID, p.AuthVersion).Scan(&email, &role, &status, &balance, &created, &updated)
	if err != nil {
		return nil, err
	}
	if strings.Trim(balance, "0.-") == "" {
		balance = "0"
	} else if s.sqlite {
		whole, frac, _ := strings.Cut(balance, ".")
		if len(frac) > 8 {
			return nil, invalid
		}
		balance = whole + "." + frac + strings.Repeat("0", 8-len(frac))
	}
	return obj{"id": p.UserID, "email": email, "display_name": input.Name, "role": role, "status": status, "balance_amount": balance, "created_at": created, "updated_at": updated}, tx.Commit()
}

func (s *service) password(r *http.Request, p auth.Principal) (any, error) {
	var in struct {
		Current string `json:"current_password"`
		Next    string `json:"new_password"`
	}
	if err := consolehttp.Bind(r, consolehttp.BodyLimit, &in); err != nil {
		return nil, err
	}
	if len(in.Current) < 12 || len(in.Next) < 12 || len(in.Current) > 1024 || len(in.Next) > 1024 {
		return nil, invalid
	}
	s.mu.Lock()
	for id, a := range s.failures {
		if time.Since(a.start) >= time.Minute {
			delete(s.failures, id)
		}
	}
	a := s.failures[p.UserID]
	if a.count >= 10 {
		s.mu.Unlock()
		return nil, problem{429, "too many authentication attempts"}
	}
	if a.count == 0 {
		a.start = time.Now()
	}
	a.count++
	s.failures[p.UserID] = a
	s.mu.Unlock()
	ctx := r.Context()
	select {
	case s.hashes <- struct{}{}:
		defer func() { <-s.hashes }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var old string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=$1 AND auth_version=$2 AND status='active' AND NOT password_change_required AND deleted_at IS NULL`, p.UserID, p.AuthVersion).Scan(&old)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err != nil || !auth.VerifyPassword(old, in.Current) {
		return nil, unauthorized
	}
	hash, err := auth.HashPassword(in.Next)
	if err != nil {
		return nil, invalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRowContext(ctx, `UPDATE users SET password_hash=$1,updated_at=`+s.now+`,password_changed_at=`+s.now+`,auth_version=auth_version+1 WHERE id=$2 AND auth_version=$3 AND status='active' AND deleted_at IS NULL AND NOT password_change_required AND password_hash=$4 RETURNING id`, hash, p.UserID, p.AuthVersion, old).Scan(&id)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE user_sessions SET revoked_at=`+s.now+` WHERE user_id=$1 AND revoked_at IS NULL`, id); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	delete(s.failures, id)
	s.mu.Unlock()
	return nil, nil
}

func (s *service) hosts(r *http.Request, _ auth.Principal) (any, error) {
	cfg, err := routing.LoadPolicy(r.Context(), s.db)
	if err != nil {
		return nil, err
	}
	v := map[string][]string{"api_hosts": cfg.Hosts}
	return v, nil
}
