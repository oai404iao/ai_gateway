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
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

const route = "/console/v1/routing/upstream-credentials/{provider}/oauth/flows"

type handler struct {
	db           *sql.DB
	sqlite       bool
	authenticate func(*http.Request) (auth.Principal, error)
	network      maintenance.Network
	reload       func(context.Context) error
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, socket string, reload func(context.Context) error) {
	h := handler{db: db, sqlite: sqlite, authenticate: svc.Authenticate, reload: reload}
	h.network.Socket = socket
	h.register(m)
	h.actions(m)
}

func (h handler) register(m *http.ServeMux) {
	m.HandleFunc("POST "+route, h.admin(h.start))
	m.HandleFunc("POST "+route+"/{id}/complete", h.admin(h.complete))
}

func (h handler) admin(next func(http.ResponseWriter, *http.Request, auth.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, admitted := auth.RequireAdmin(w, r, h.authenticate)
		if !admitted {
			return
		}
		next(w, r, p)
	}
}
func secret(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func (h handler) hash(p auth.Principal, kind, id, state string) []byte {
	sum := sha256.Sum256([]byte("gateway/oauth/v3/" + kind + "\x00" + p.UserID + "\x00" + id + "\x00" + state))
	return sum[:]
}
func (h handler) stamp(t time.Time) any {
	if h.sqlite {
		return t.UTC().Format(consolehttp.Micros)
	}
	return t.UTC()
}
func (h handler) now() string {
	if h.sqlite {
		return "ag_now()"
	}
	return "now()"
}

type networkPolicy struct {
	Proxy     *string `json:"proxy_id"`
	Transport *string `json:"transport_kind"`
}

type flow struct {
	networkPolicy
	Label     string `json:"label"`
	Threshold int    `json:"quota_threshold_percent"`
}

func (h handler) start(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	in := flow{Threshold: 95}
	if !consolehttp.Read(w, r, consolehttp.BodyLimit, &in) {
		return
	}
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" || len(in.Label) > 100 || strings.IndexFunc(in.Label, unicode.IsControl) >= 0 || in.Threshold < 1 || in.Threshold > 100 ||
		in.Proxy != nil && uuid.Validate(*in.Proxy) != nil || in.Transport != nil && !transport.ValidKind(*in.Transport) {
		consolehttp.Error(w, 422, "request rejected")
		return
	}
	ctx := r.Context()
	if _, err := h.proxy(ctx, in.Proxy, ""); err != nil {
		networkError(w, r, err)
		return
	}
	kind := r.PathValue("provider")
	impl, _ := builtin.From(ctx).Lookup(kind)
	oauth, ok := impl.Provider().(provider.OAuth)
	if !ok {
		consolehttp.Error(w, 422, "unsupported_operation")
		return
	}
	settings, err := maintenance.Settings(ctx, h.db, kind)
	if err != nil {
		providerError(w, err)
		return
	}
	id, state, verifier := uuid.NewString(), secret(32), secret(64)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	link, err := oauth.AuthorizeURL(challenge, state, settings)
	if err != nil {
		consolehttp.Error(w, 502, r.PathValue("provider")+"_endpoint_invalid")
		return
	}
	expiry := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Microsecond)
	_, err = h.db.ExecContext(ctx, `INSERT INTO oauth_flows(id,actor_user_id,label,proxy_id,quota_threshold_percent,state_hash,code_verifier,expires_at,provider_kind,transport_kind) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, id, p.UserID, in.Label, in.Proxy, in.Threshold, h.hash(p, kind, id, state), verifier, h.stamp(expiry), kind, in.Transport)
	if err != nil {
		consolehttp.Error(w, 500, r.PathValue("provider")+"_persistence_failed")
		return
	}
	consolehttp.Write(w, 201, map[string]any{"flow_id": id, "authorization_url": link, "expires_at": expiry})
}

func (h handler) proxy(ctx context.Context, id *string, target string) (*routing.Proxy, error) {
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
		return nil, provider.ErrInvalid
	}
	u, err := url.Parse(target)
	if err != nil {
		return nil, provider.ErrInvalid
	}
	host := strings.ToLower(u.Hostname())
	for _, pattern := range rules {
		rule := strings.ToLower(strings.TrimSuffix(pattern, "."))
		if rule == host || strings.HasPrefix(rule, "*.") && strings.HasSuffix(host, rule[1:]) {
			return nil, nil
		}
	}
	return &routing.Proxy{URL: address, Username: user, Password: password}, nil
}

type credential struct {
	flow
	Base string
	provider.Tokens
	Kind   string
	Models []string
}

func (h handler) complete(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in struct {
		URL string `json:"callback_url"`
	}
	if !consolehttp.Read(w, r, consolehttp.BodyLimit, &in) {
		return
	}
	id := r.PathValue("id")
	if uuid.Validate(id) != nil || in.URL == "" {
		consolehttp.Error(w, 422, r.PathValue("provider")+"_oauth_callback_invalid")
		return
	}
	ctx := r.Context()
	var c credential
	var expected []byte
	var verifier string
	where := ` WHERE id=$1 AND actor_user_id=$2 AND provider_kind=$3 AND completed_at IS NULL AND expires_at>` + h.now()
	err := h.db.QueryRowContext(ctx, `SELECT provider_kind,label,proxy_id,transport_kind,quota_threshold_percent,state_hash,code_verifier FROM oauth_flows`+where, id, p.UserID, r.PathValue("provider")).Scan(&c.Kind, &c.Label, &c.Proxy, &c.Transport, &c.Threshold, &expected, &verifier)
	if errors.Is(err, sql.ErrNoRows) {
		consolehttp.Error(w, 410, r.PathValue("provider")+"_oauth_flow_expired")
		return
	}
	if err != nil {
		consolehttp.Error(w, 500, r.PathValue("provider")+"_persistence_failed")
		return
	}
	impl, _ := builtin.From(ctx).Lookup(c.Kind)
	oauth, ok := impl.Provider().(provider.OAuth)
	if !ok {
		consolehttp.Error(w, 422, "unsupported_operation")
		return
	}
	code, state, err := oauth.Callback(in.URL)
	if err != nil {
		consolehttp.Error(w, 422, r.PathValue("provider")+"_oauth_callback_invalid")
		return
	}
	if subtle.ConstantTimeCompare(expected, h.hash(p, c.Kind, id, state)) != 1 {
		consolehttp.Error(w, 422, r.PathValue("provider")+"_oauth_state_mismatch")
		return
	}
	c.Base = impl.Descriptor().DefaultBase
	settings, err := maintenance.Settings(ctx, h.db, c.Kind)
	if err != nil {
		providerError(w, err)
		return
	}
	sender, err := h.sender(ctx, impl, c.networkPolicy, provider.Exchange)
	if err != nil {
		networkError(w, r, err)
		return
	}
	// Claim before exchange: a lost provider reply must never trigger a second redemption.
	result, err := h.db.ExecContext(ctx, `UPDATE oauth_flows SET completed_at=`+h.now()+`,code_verifier='-------------------------------------------'`+where+` AND state_hash=$4`, id, p.UserID, c.Kind, expected)
	if err != nil {
		consolehttp.Error(w, 500, r.PathValue("provider")+"_persistence_failed")
		return
	}
	if n, _ := result.RowsAffected(); n != 1 {
		consolehttp.Error(w, 410, r.PathValue("provider")+"_oauth_flow_expired")
		return
	}
	if err = h.exchange(ctx, &c, code, verifier, impl, sender, settings); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			consolehttp.Error(w, 504, r.PathValue("provider")+"_token_exchange_failed")
		} else if errors.Is(err, errStorage) {
			consolehttp.Error(w, 500, "credential_persistence_failed")
		} else {
			consolehttp.Error(w, 502, r.PathValue("provider")+"_token_exchange_failed")
		}
		return
	}
	resultID, action, correlation, err := h.persist(ctx, p, id, c)
	if err != nil {
		if errors.Is(err, auth.ErrForbidden) {
			consolehttp.Error(w, 403, "forbidden")
		} else if errors.Is(err, errConflict) {
			consolehttp.Error(w, 409, "conflict")
		} else {
			consolehttp.Error(w, 500, r.PathValue("provider")+"_persistence_failed")
		}
		return
	}
	if h.reload != nil {
		publish, cancel := routing.CompletionContext(ctx, 15*time.Second)
		defer cancel()
		if h.reload(publish) != nil {
			consolehttp.Error(w, 500, "runtime_reload_failed")
			return
		}
	}
	status := 201
	if action == "update" {
		status = 200
	}
	consolehttp.Write(w, status, map[string]string{"id": resultID, "correlation_id": correlation})
}

func (h handler) sender(ctx context.Context, impl provider.Registration, policy networkPolicy, purpose provider.Purpose) (*maintenance.Sender, error) {
	base := impl.Target(purpose)
	if base == "" {
		return nil, provider.ErrInvalid
	}
	proxy, err := h.proxy(ctx, policy.Proxy, base)
	var sender *maintenance.Sender
	if err == nil {
		var override string
		if policy.Transport != nil {
			override = *policy.Transport
		}
		sender, err = h.network.Open(ctx, h.db, proxy, base, override)
	}
	if err != nil && !invalidNetwork(err) {
		return nil, errors.Join(errStorage, err)
	}
	return sender, err
}
func (h handler) exchange(parent context.Context, c *credential, code, verifier string, impl provider.Registration, sender http.RoundTripper, settings json.RawMessage) error {
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	tokens, err := impl.Provider().(provider.OAuth).Exchange(ctx, sender, code, verifier, settings)
	if err != nil {
		return err
	}
	if tokens.Access == nil || *tokens.Access == "" || tokens.Refresh == nil || *tokens.Refresh == "" {
		return provider.ErrInvalid
	}
	if tokens.ProviderData == nil {
		tokens.ProviderData = json.RawMessage(`{}`)
	}
	data, err := provider.ParseCredentialData(impl.Provider(), tokens.ProviderData)
	if err != nil {
		return err
	}
	c.Tokens = tokens
	c.Models = []string{}
	discovery, ok := impl.Provider().(provider.ModelDiscovery)
	if !ok {
		return nil
	}
	sender, err = h.sender(ctx, impl, c.networkPolicy, provider.Models)
	if err != nil {
		return err
	}
	c.Models, err = discovery.Models(ctx, sender, provider.Account{Base: impl.Target(provider.Models), Credential: provider.Credential{Kind: "oauth", Token: *tokens.Access, Data: data}, Settings: settings})
	return err
}

func invalidNetwork(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, provider.ErrInvalid) || errors.Is(err, routing.ErrInvalidConfig)
}

func networkError(w http.ResponseWriter, r *http.Request, err error) {
	if invalidNetwork(err) {
		consolehttp.Error(w, 422, r.PathValue("provider")+"_network_policy_invalid")
		return
	}
	consolehttp.Error(w, 500, "Console operation failed")
}
func providerError(w http.ResponseWriter, err error) {
	if errors.Is(err, provider.ErrInvalid) {
		consolehttp.Error(w, 503, "provider_unavailable")
		return
	}
	consolehttp.Error(w, 500, "Console operation failed")
}
