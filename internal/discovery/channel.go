package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/protocol"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

type draft struct {
	Provider   string          `json:"provider_kind"`
	Format     string          `json:"api_format"`
	Base       string          `json:"base_url"`
	Credential json.RawMessage `json:"credential_id"`
	Proxy      *string         `json:"proxy_id"`
	Template   *string         `json:"config_template_id"`
	Override   json.RawMessage `json:"override_document"`
	Connect    *int            `json:"connect_timeout_ms"`
	Head       *int            `json:"response_header_timeout_ms"`
	Idle       *int            `json:"stream_idle_timeout_ms"`
}

func (s service) proxy(ctx context.Context, id *string, base string) (*routing.Proxy, error) {
	if id == nil {
		return nil, nil
	}
	if uuid.Validate(*id) != nil {
		return nil, ErrInvalid
	}
	field := "to_json(no_proxy_hosts)"
	if s.sqlite {
		field = "no_proxy_hosts"
	}
	var p routing.Proxy
	var b []byte
	var rules []string
	if err := s.db.QueryRowContext(ctx, `SELECT proxy_url,username,password,`+field+` FROM proxies WHERE enabled AND id=$1`, *id).Scan(&p.URL, &p.Username, &p.Password, &b); err != nil {
		return nil, reference(err)
	}
	if json.Unmarshal(b, &rules) != nil {
		return nil, ErrInvalid
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, ErrInvalid
	}
	host := strings.ToLower(u.Hostname())
	for _, r := range rules {
		r = strings.TrimSuffix(strings.ToLower(r), ".")
		if r == host || strings.HasPrefix(r, "*.") && strings.HasSuffix(host, r[1:]) {
			return nil, nil
		}
	}
	return &p, nil
}

func (s service) oauthModels(ctx context.Context, impl provider.Registration, discovery provider.ModelDiscovery, id string, proxy *string, scopes []string, settings json.RawMessage) (object, error) {
	desc := impl.Descriptor()
	if !slices.Contains(scopes, desc.DefaultBase) {
		return nil, ErrInvalid
	}
	var token string
	var raw []byte
	now := "now()"
	if s.sqlite {
		now = "ag_now()"
	}
	err := s.db.QueryRowContext(ctx, `SELECT access_token,provider_data FROM oauth_credentials WHERE credential_id=$1 AND provider_kind=$2 AND refresh_state='idle' AND deleted_at IS NULL AND NOT reauth_required AND (access_token_expires_at IS NULL OR access_token_expires_at>`+now+`)`, id, desc.ID).Scan(&token, &raw)
	if err != nil {
		return nil, reference(err)
	}
	data, err := provider.ParseCredentialData(impl.Provider(), raw)
	if err != nil {
		return nil, ErrInvalid
	}
	base := desc.Targets[provider.Models]
	p, err := s.proxy(ctx, proxy, base)
	if err != nil {
		return nil, err
	}
	sender, err := s.network.Open(ctx, s.db, p, base)
	if err != nil {
		if err == provider.ErrInvalid {
			return nil, ErrUpstream
		}
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return models(ctx, discovery, sender, provider.Account{Base: base, Credential: provider.Credential{ID: id, Kind: "oauth", Token: token, Data: data}, Settings: settings})
}
func models(ctx context.Context, discovery provider.ModelDiscovery, sender http.RoundTripper, account provider.Account) (object, error) {
	list, err := discovery.Models(ctx, sender, account)
	if err != nil {
		return nil, ErrUpstream
	}
	return object{"models": list}, nil
}
func allows(desc provider.Descriptor, format, kind string) bool {
	f := protocol.Format(format)
	if !f.Valid() {
		return false
	}
	for operation, spec := range desc.Operations {
		if spec.Allows(kind) && protocol.ForOperation(operation) == f {
			return true
		}
	}
	return false
}

func (s service) discover(ctx context.Context, raw []byte) (object, error) {
	var d draft
	if !consolehttp.Decode(raw, &d) || d.Credential == nil {
		return nil, ErrInvalid
	}
	var id *string
	if json.Unmarshal(d.Credential, &id) != nil {
		return nil, ErrInvalid
	}
	var secret, header, kind string
	var credProxy *string
	var scopes []string
	owner := d.Provider
	if id != nil {
		var b []byte

		if uuid.Validate(*id) != nil {
			return nil, ErrInvalid
		}
		if err := s.db.QueryRowContext(ctx, `SELECT provider_kind,kind,coalesce(secret,''),coalesce(header_name,''),allowed_base_urls,CAST(proxy_id AS TEXT) FROM upstream_credentials WHERE id=$1 AND enabled AND deleted_at IS NULL`, *id).Scan(&owner, &kind, &secret, &header, &b, &credProxy); err != nil {
			return nil, reference(err)
		}
		if json.Unmarshal(b, &scopes) != nil {
			return nil, ErrInvalid
		}
		if d.Provider != "" && d.Provider != owner || kind != "oauth" && secret == "" {
			return nil, ErrInvalid
		}
	} else if owner == "" {
		owner = "general"
	}
	impl, _ := builtin.From(ctx).Lookup(owner)
	discovery, ok := impl.Provider().(provider.ModelDiscovery)
	if !ok || !allows(impl.Descriptor(), d.Format, kind) {
		return nil, ErrInvalid
	}
	settings, err := maintenance.Settings(ctx, s.db, owner)
	if err != nil {
		if err == provider.ErrInvalid {
			return nil, ErrUpstream
		}
		return nil, err
	}
	if kind == "oauth" {
		return s.oauthModels(ctx, impl, discovery, *id, credProxy, scopes, settings)
	}
	base, err := target.NormalizeBase(d.Base)
	if err != nil {
		return nil, ErrInvalid
	}
	if id == nil {
		var found bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM upstream_accesses WHERE base_url=$1 AND provider_kind=$2 AND enabled AND deleted_at IS NULL)`, base, owner).Scan(&found); err != nil {
			return nil, reference(err)
		}
		if !found {
			return nil, ErrInvalid
		}
	} else if !slices.ContainsFunc(scopes, func(scope string) bool { normal, e := target.NormalizeBase(scope); return e == nil && base == normal }) {
		return nil, ErrInvalid
	}
	var template []byte
	if d.Template != nil {
		if uuid.Validate(*d.Template) != nil {
			return nil, ErrInvalid
		}
		if err := s.db.QueryRowContext(ctx, `SELECT document FROM config_templates WHERE id=$1 AND enabled`, *d.Template).Scan(&template); err != nil {
			return nil, reference(err)
		}
	}
	plan, e := transform.Compile(d.Format, "", template, d.Override)
	h := http.Header{"Accept": {"application/json"}}
	if e != nil || plan.RequestHeaders(h) != nil {
		return nil, ErrInvalid
	}
	if kind == "header" && !target.ValidHeader(header) {
		return nil, ErrInvalid
	}
	if fixed := impl.Target(provider.Models); fixed != "" && fixed != base {
		return nil, ErrInvalid
	}
	cfg, err := routing.LoadPolicy(ctx, s.db)
	if err != nil {
		return nil, err
	}
	connect, head, idle := cfg.Upstream.Connect*1000, cfg.Upstream.Head*1000, cfg.Upstream.Idle*1000
	if d.Connect != nil {
		connect = *d.Connect
	}
	if d.Head != nil {
		head = *d.Head
	}
	if d.Idle != nil {
		idle = *d.Idle
	}
	if min(connect, head, idle) < 1 || max(connect, head, idle) > math.MaxInt32 {
		return nil, ErrInvalid
	}
	proxyID := credProxy
	if proxyID == nil && id == nil {
		proxyID = d.Proxy
	}
	p, e := s.proxy(ctx, proxyID, base)
	if e != nil {
		return nil, e
	}
	cred := provider.Credential{Kind: kind, Token: secret, Header: header}
	if id != nil {
		cred.ID = *id
	}
	tr, err := s.network.OpenWithTimeouts(p, base, cfg.Upstream.MaintenanceTransport, time.Duration(connect)*time.Millisecond, time.Duration(head)*time.Millisecond)
	if err != nil {
		return nil, ErrUpstream
	}
	ctx, cancel := context.WithTimeout(ctx, (time.Duration(connect)+time.Duration(head)+time.Duration(idle))*time.Millisecond)
	defer cancel()
	return models(ctx, discovery, tr, provider.Account{Base: base, Format: d.Format, Headers: h, Credential: cred, Settings: settings})
}

func reference(err error) error {
	if err == sql.ErrNoRows {
		return ErrInvalid
	}
	return err
}
