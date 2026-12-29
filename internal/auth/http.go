package auth

import (
	"net/http"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

const refreshCookie = "__Host-ai_gateway_refresh"

func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /console/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /console/v1/auth/refresh", s.handleRefresh)
	mux.HandleFunc("POST /console/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("POST /console/v1/auth/complete-password-reset", s.handleReset)
	mux.HandleFunc("GET /console/v1/me", s.handleMe)
}

func fail(w http.ResponseWriter, err error) {
	switch err {
	case errUnauthorized:
		consolehttp.Error(w, 401, "unauthorized")
	case errRateLimited:
		consolehttp.Error(w, 429, err.Error())
	case ErrPasswordChangeRequired:
		consolehttp.Error(w, 403, err.Error())
	default:
		consolehttp.Error(w, 500, "Console operation failed")
	}
}

func RequireSession(w http.ResponseWriter, r *http.Request, authenticate func(*http.Request) (Principal, error)) (Principal, bool) {
	p, err := authenticate(r)
	if err != nil {
		fail(w, err)
		return Principal{}, false
	}
	if p.UserID == "" {
		fail(w, errUnauthorized)
		return Principal{}, false
	}
	return p, true
}

func RequireAdmin(w http.ResponseWriter, r *http.Request, authenticate func(*http.Request) (Principal, error)) (Principal, bool) {
	p, ok := RequireSession(w, r, authenticate)
	if ok && p.Role != "admin" {
		consolehttp.Error(w, 403, "forbidden")
		return Principal{}, false
	}
	return p, ok
}

func sessionAgent(r *http.Request) any {
	agent := []rune(strings.TrimSpace(r.UserAgent()))
	if len(agent) == 0 {
		return nil
	}
	return string(agent[:min(512, len(agent))])
}

func writeCookie(w http.ResponseWriter, token string, age int) {
	http.SetCookie(w, &http.Cookie{Name: refreshCookie, Value: token, MaxAge: age, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

func respondSession(w http.ResponseWriter, i issued, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	writeCookie(w, i.refresh, max(1, int(time.Until(i.refreshExpiry).Seconds())))
	consolehttp.Write(w, 200, i)
}

func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !consolehttp.Read(w, r, s.cfg.AuthBodyBytes, &in) {
		return
	}
	in.Email = strings.TrimSpace(in.Email)
	if len(in.Email) > 320 || !strings.Contains(in.Email, "@") || strings.ContainsAny(in.Email, " \n\r\t\v\f\x00") || !validPassword(in.Password) {
		consolehttp.Error(w, 422, "request rejected")
		return
	}
	i, err := s.login(r.Context(), in.Email, in.Password, sessionAgent(r))
	respondSession(w, i, err)
}

func (s *Service) handleRefresh(w http.ResponseWriter, r *http.Request) {
	cookies := r.CookiesNamed(refreshCookie)
	if len(cookies) != 1 {
		fail(w, errUnauthorized)
		return
	}
	i, err := s.refresh(r.Context(), cookies[0].Value, sessionAgent(r))
	respondSession(w, i, err)
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	c, err := s.authenticate(r)
	if err != nil {
		fail(w, err)
		return
	}
	_, err = s.db.ExecContext(r.Context(), `UPDATE user_sessions SET revoked_at=$1 WHERE id=$2 AND user_id=$3 AND revoked_at IS NULL`, s.stamp(time.Now()), c.SessionID, c.Subject)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeCookie(w, "", -1)
	w.WriteHeader(204)
}

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	p, ok := RequireSession(w, r, s.Authenticate)
	if !ok {
		return
	}
	var email *string
	var name, status, amount, created, updated string
	err := s.db.QueryRowContext(r.Context(), `SELECT email,display_name,status,CAST(balance_amount AS TEXT),created_at,updated_at FROM users WHERE id=$1 AND status='active' AND auth_version=$2 AND deleted_at IS NULL`, p.UserID, p.AuthVersion).Scan(&email, &name, &status, &amount, &created, &updated)
	if err != nil {
		fail(w, err)
		return
	}
	if strings.Trim(amount, "0.-") == "" {
		amount = "0"
	} else if s.sqlite {
		whole, frac, _ := strings.Cut(amount, ".")
		if len(frac) > 8 {
			consolehttp.Error(w, 500, "Console operation failed")
			return
		}
		amount = whole + "." + frac + strings.Repeat("0", 8-len(frac))
	}
	consolehttp.Write(w, 200, map[string]any{"id": p.UserID, "email": email, "display_name": name, "role": p.Role, "status": status, "balance_amount": amount, "created_at": created, "updated_at": updated})
}
func (s *Service) Login(w http.ResponseWriter, r *http.Request, email, password string) {
	i, err := s.login(r.Context(), email, password, sessionAgent(r))
	respondSession(w, i, err)
}
