package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/connector"
)

const route = "/console/v1/routing/upstream-credentials/codex/oauth/flows"

type control interface {
	Digest() string
	ControlProxy(context.Context, string, any, any, any) error
}
type handler struct {
	db           *sql.DB
	sqlite       bool
	authenticate func(*http.Request) (auth.Principal, error)
	child        control
	reload       func(context.Context) error
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, client *connector.Client, reload func(context.Context) error) {
	h := handler{db: db, sqlite: sqlite, authenticate: svc.Authenticate, reload: reload}
	if client != nil {
		h.child = client
	}
	h.register(m)
	h.actions(m)
}

func (h handler) register(m *http.ServeMux) {
	m.HandleFunc("POST "+route, h.admin(h.start))
	m.HandleFunc("POST "+route+"/{id}/complete", h.admin(h.complete))
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func reject(w http.ResponseWriter, status int, code string) {
	reply(w, status, map[string]string{"error": code})
}
func (h handler) admin(next func(http.ResponseWriter, *http.Request, auth.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := h.authenticate(r)
		switch {
		case errors.Is(err, auth.ErrPasswordChangeRequired):
			reject(w, 403, "password_change_required")
		case err != nil:
			reject(w, 401, "unauthorized")
		case p.Role != "admin":
			reject(w, 403, "forbidden")
		case h.child == nil:
			reject(w, 503, "connector_plugin_unavailable")
		default:
			next(w, r, p)
		}
	}
}
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if typ != "application/json" {
		reject(w, 415, "request rejected")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		reject(w, 422, "request rejected")
		return false
	}
	return true
}
func secret(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func (h handler) hash(p auth.Principal, id, state string) []byte {
	sum := sha256.Sum256([]byte("gateway/oauth/v2\x00" + h.child.Digest() + "\x00" + p.UserID + "\x00" + id + "\x00" + state))
	return sum[:]
}
func (h handler) stamp(t time.Time) any {
	if h.sqlite {
		return t.UTC().Format("2006-01-02T15:04:05.000000Z")
	}
	return t.UTC()
}
func (h handler) now() string {
	if h.sqlite {
		return "ag_now()"
	}
	return "now()"
}

type endpoints struct {
	Issuer string `json:"issuer"`
	Base   string `json:"responses_base_url"`
}

func (h handler) endpoints(ctx context.Context) (endpoints, error) {
	var ep endpoints
	if err := h.child.ControlProxy(ctx, "oauth.endpoints/v1", struct{}{}, nil, &ep); err != nil {
		return ep, err
	}
	for _, s := range []string{ep.Issuer, ep.Base} {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return ep, connector.ErrProtocol
		}
	}
	return ep, nil
}

type flow struct {
	Label     string  `json:"label"`
	Proxy     *string `json:"proxy_id"`
	Threshold int     `json:"quota_threshold_percent"`
}

func (h handler) start(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	in := flow{Threshold: 95}
	if !read(w, r, &in) {
		return
	}
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" || len(in.Label) > 100 || strings.IndexFunc(in.Label, unicode.IsControl) >= 0 || in.Threshold < 1 || in.Threshold > 100 || in.Proxy != nil && uuid.Validate(*in.Proxy) != nil {
		reject(w, 422, "request rejected")
		return
	}
	ctx := r.Context()
	if _, err := h.proxy(ctx, in.Proxy, ""); err != nil {
		reject(w, 422, "codex_network_policy_invalid")
		return
	}
	ep, err := h.endpoints(ctx)
	if err != nil {
		reject(w, 502, "codex_endpoint_invalid")
		return
	}
	id, state, verifier := uuid.NewString(), secret(32), secret(64)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	var link string
	err = h.child.ControlProxy(ctx, "oauth.authorize_url/v1", map[string]string{"challenge": challenge, "state": state}, nil, &link)
	u, parseErr := url.Parse(link)
	issuer, _ := url.Parse(ep.Issuer)
	if err != nil || parseErr != nil || u.Scheme != "https" || u.Host != issuer.Host || u.User != nil || u.Fragment != "" || u.Query().Get("state") != state || u.Query().Get("code_challenge") != challenge || u.Query().Get("code_challenge_method") != "S256" {
		reject(w, 502, "codex_endpoint_invalid")
		return
	}
	expiry := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Microsecond)
	_, err = h.db.ExecContext(ctx, `INSERT INTO codex_oauth_flows(id,actor_user_id,label,proxy_id,quota_threshold_percent,state_hash,code_verifier,expires_at,plugin_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'codex')`, id, p.UserID, in.Label, in.Proxy, in.Threshold, h.hash(p, id, state), verifier, h.stamp(expiry))
	if err != nil {
		reject(w, 500, "codex_persistence_failed")
		return
	}
	reply(w, 201, map[string]any{"flow_id": id, "authorization_url": link, "expires_at": expiry})
}

func (h handler) proxy(ctx context.Context, id *string, target string) (any, error) {
	if id == nil {
		return nil, nil
	}
	var address string
	var user, password *string
	var rules []string
	var raw string
	field := "array_to_json(no_proxy_hosts)::text"
	if h.sqlite {
		field = "no_proxy_hosts"
	}
	if err := h.db.QueryRowContext(ctx, `SELECT proxy_url,username,password,`+field+` FROM proxies WHERE id=$1 AND enabled`, *id).Scan(&address, &user, &password, &raw); err != nil {
		return nil, err
	}
	if json.Unmarshal([]byte(raw), &rules) != nil {
		return nil, connector.ErrProtocol
	}
	u, _ := url.Parse(target)
	host := strings.ToLower(u.Hostname())
	for _, pattern := range rules {
		rule := strings.ToLower(strings.TrimSuffix(pattern, "."))
		if rule == host || strings.HasPrefix(rule, "*.") && strings.HasSuffix(host, rule[1:]) {
			return nil, nil
		}
	}
	return map[string]any{"url": address, "username": user, "password": password}, nil
}

type credential struct {
	flow
	Base   string
	Tokens struct {
		ID      string `json:"id_token"`
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	Identity struct {
		Email   *string `json:"email"`
		Account *string `json:"account_id"`
		User    *string `json:"user_id"`
		Plan    *string `json:"plan_type"`
		Fedramp bool    `json:"is_fedramp"`
	}
	Expiry *time.Time
	Models []string
}

func (h handler) complete(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in struct {
		URL string `json:"callback_url"`
	}
	if !read(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	if uuid.Validate(id) != nil || in.URL == "" {
		reject(w, 422, "codex_oauth_callback_invalid")
		return
	}
	ctx := r.Context()
	var c credential
	var expected []byte
	var verifier string
	where := ` WHERE id=$1 AND actor_user_id=$2 AND plugin_id='codex' AND completed_at IS NULL AND expires_at>` + h.now()
	err := h.db.QueryRowContext(ctx, `SELECT label,proxy_id,quota_threshold_percent,state_hash,code_verifier FROM codex_oauth_flows`+where, id, p.UserID).Scan(&c.Label, &c.Proxy, &c.Threshold, &expected, &verifier)
	if errors.Is(err, sql.ErrNoRows) {
		reject(w, 410, "codex_oauth_flow_expired")
		return
	}
	if err != nil {
		reject(w, 500, "codex_persistence_failed")
		return
	}
	var cb struct{ Code, State string }
	if h.child.ControlProxy(ctx, "oauth.parse_callback/v1", map[string]string{"url": in.URL}, nil, &cb) != nil || cb.Code == "" || cb.State == "" {
		reject(w, 422, "codex_oauth_callback_invalid")
		return
	}
	if subtle.ConstantTimeCompare(expected, h.hash(p, id, cb.State)) != 1 {
		reject(w, 422, "codex_oauth_state_mismatch")
		return
	}
	ep, err := h.endpoints(ctx)
	if err != nil {
		reject(w, 502, "codex_endpoint_invalid")
		return
	}
	c.Base = ep.Base
	proxy, err := h.proxy(ctx, c.Proxy, ep.Issuer)
	if err != nil {
		reject(w, 422, "codex_network_policy_invalid")
		return
	}
	// Claim before exchange: a lost provider reply must never trigger a second redemption.
	result, err := h.db.ExecContext(ctx, `UPDATE codex_oauth_flows SET completed_at=`+h.now()+`,code_verifier='-------------------------------------------'`+where+` AND state_hash=$3`, id, p.UserID, expected)
	if err != nil {
		reject(w, 500, "codex_persistence_failed")
		return
	}
	if n, _ := result.RowsAffected(); n != 1 {
		reject(w, 410, "codex_oauth_flow_expired")
		return
	}
	if err = h.exchange(ctx, &c, cb.Code, verifier, proxy); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			reject(w, 504, "codex_token_exchange_failed")
		} else {
			reject(w, 502, "codex_token_exchange_failed")
		}
		return
	}
	resultID, action, correlation, err := h.persist(ctx, p, id, c)
	if err != nil {
		if errors.Is(err, errConflict) {
			reject(w, 409, "conflict")
		} else {
			reject(w, 500, "codex_persistence_failed")
		}
		return
	}
	if h.reload != nil && h.reload(ctx) != nil {
		reject(w, 500, "runtime_reload_failed")
		return
	}
	status := 201
	if action == "update" {
		status = 200
	}
	reply(w, status, map[string]string{"id": resultID, "correlation_id": correlation})
}

func (h handler) exchange(ctx context.Context, c *credential, code, verifier string, proxy any) error {
	call := h.child.ControlProxy
	if err := call(ctx, "oauth.exchange/v1", map[string]string{"code": code, "verifier": verifier}, proxy, &c.Tokens); err != nil {
		return err
	}
	if c.Tokens.ID == "" || c.Tokens.Access == "" || c.Tokens.Refresh == "" {
		return connector.ErrProtocol
	}
	if err := call(ctx, "parse_identity", map[string]string{"token": c.Tokens.ID}, nil, &c.Identity); err != nil {
		return err
	}
	if c.Identity.User == nil && c.Identity.Account == nil {
		return connector.ErrProtocol
	}
	if err := call(ctx, "parse_expiration", map[string]string{"token": c.Tokens.Access}, nil, &c.Expiry); err != nil {
		return err
	}
	proxy, err := h.proxy(ctx, c.Proxy, c.Base)
	if err != nil {
		return err
	}
	if err = call(ctx, "models", map[string]any{"access_token": c.Tokens.Access, "account_id": c.Identity.Account, "is_fedramp": c.Identity.Fedramp}, proxy, &c.Models); err != nil {
		return err
	}
	if len(c.Models) == 0 {
		return connector.ErrProtocol
	}
	return nil
}
