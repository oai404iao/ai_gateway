package provideradmin

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

type grant struct {
	principal auth.Principal
	expires   time.Time
}
type attempts struct {
	count int
	until time.Time
}
type authorizations struct {
	mu       sync.Mutex
	tokens   map[[32]byte]grant
	failures map[string]attempts
}

func (a *authorizations) consume(token string, p auth.Principal) bool {
	if len(token) != 43 {
		return false
	}
	key := sha256.Sum256([]byte(token))
	a.mu.Lock()
	defer a.mu.Unlock()
	g, ok := a.tokens[key]
	delete(a.tokens, key)
	return ok && g.principal == p && time.Now().Before(g.expires)
}

func (h *handler) reauth(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in struct {
		Password string `json:"password"`
	}
	if !consolehttp.Read(w, r, 16384, &in) {
		return
	}
	if len(in.Password) < 12 || len(in.Password) > 1024 {
		consolehttp.Error(w, 422, "request rejected")
		return
	}
	a := &h.grants
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if a.tokens == nil {
		a.tokens = make(map[[32]byte]grant)
		a.failures = make(map[string]attempts)
	}
	for id, f := range a.failures {
		if !now.Before(f.until) {
			delete(a.failures, id)
		}
	}
	f := a.failures[p.UserID]
	if f.count >= 5 {
		consolehttp.Error(w, 429, "too many authentication attempts")
		return
	}
	var hash string
	err := h.db.QueryRowContext(r.Context(), `SELECT password_hash FROM users WHERE id=$1 AND auth_version=$2 AND status='active' AND role='admin' AND NOT password_change_required AND deleted_at IS NULL AND password_hash IS NOT NULL`, p.UserID, p.AuthVersion).Scan(&hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		consolehttp.Error(w, 500, "Console operation failed")
		return
	}
	if err != nil || !auth.VerifyPassword(hash, in.Password) {
		if f.count == 0 {
			f.until = now.Add(time.Minute)
		}
		f.count++
		a.failures[p.UserID] = f
		consolehttp.Error(w, 401, "unauthorized")
		return
	}
	delete(a.failures, p.UserID)
	for key, g := range a.tokens {
		if !now.Before(g.expires) || g.principal.SessionID == p.SessionID {
			delete(a.tokens, key)
		}
	}
	if len(a.tokens) >= 1024 {
		consolehttp.Error(w, 429, "too many authentication attempts")
		return
	}
	var buf [32]byte
	rand.Read(buf[:])
	token := base64.RawURLEncoding.EncodeToString(buf[:])
	expires := time.Now().Add(5 * time.Minute)
	a.tokens[sha256.Sum256([]byte(token))] = grant{p, expires}
	consolehttp.Write(w, 200, object{"token": token, "expires_at": expires.UTC()})
}
