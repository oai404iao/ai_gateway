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

type discoveryCredential struct {
	provider.Credential
	owner, transport string
	proxy            *string
	scopes           []string
	rawData          []byte
}

func (s service) credential(ctx context.Context, id string) (discoveryCredential, error) {
	var c discoveryCredential
	c.ID = id
	var scopes []byte
	now := "now()"
	if s.sqlite {
		now = "ag_now()"
	}
	// Reauthorization replaces the token and its network policy in one commit.
	err := s.db.QueryRowContext(ctx, `SELECT u.provider_kind,u.kind,coalesce(o.access_token,u.secret,''),coalesce(u.header_name,''),
 u.allowed_base_urls,CAST(u.proxy_id AS TEXT),coalesce(u.transport_kind,''),o.provider_data
 FROM upstream_credentials u LEFT JOIN oauth_credentials o
 ON u.kind='oauth' AND o.credential_id=u.id AND o.provider_kind=u.provider_kind
 AND o.refresh_state='idle' AND o.deleted_at IS NULL AND NOT o.reauth_required
 AND (o.access_token_expires_at IS NULL OR o.access_token_expires_at>`+now+`)
 WHERE u.id=$1 AND u.enabled AND u.deleted_at IS NULL AND (u.kind!='oauth' OR o.credential_id IS NOT NULL)`, id).
		Scan(&c.owner, &c.Kind, &c.Token, &c.Header, &scopes, &c.proxy, &c.transport, &c.rawData)
	if err != nil {
		return discoveryCredential{}, reference(err)
	}
	if c.Token == "" || json.Unmarshal(scopes, &c.scopes) != nil {
		return discoveryCredential{}, ErrInvalid
	}
	return c, nil
}

func (s service) oauthModels(ctx context.Context, impl provider.Registration, discovery provider.ModelDiscovery, c discoveryCredential, settings json.RawMessage) (object, error) {
	if !slices.Contains(c.scopes, impl.Descriptor().DefaultBase) {
		return nil, ErrInvalid
	}
	data, err := provider.ParseCredentialData(impl.Provider(), c.rawData)
	if err != nil {
		return nil, ErrInvalid
	}
	c.Data = data
	base := impl.Target(provider.Models)
	p, err := s.proxy(ctx, c.proxy, base)
	if err != nil {
		return nil, err
	}
	sender, err := s.network.Open(ctx, s.db, p, base, c.transport)
	if err != nil {
		if err == provider.ErrInvalid {
			return nil, ErrUpstream
		}
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return models(ctx, discovery, sender, provider.Account{Base: base, Credential: c.Credential, Settings: settings})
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
	c := discoveryCredential{owner: d.Provider, proxy: d.Proxy}
	if id != nil {
		if uuid.Validate(*id) != nil {
			return nil, ErrInvalid
		}
		var err error
		c, err = s.credential(ctx, *id)
		if err != nil {
			return nil, err
		}
		if d.Provider != "" && d.Provider != c.owner {
			return nil, ErrInvalid
		}
	} else if c.owner == "" {
		c.owner = "general"
	}
	impl, _ := builtin.From(ctx).Lookup(c.owner)
	discovery, ok := impl.Provider().(provider.ModelDiscovery)
	if !ok || !allows(impl.Descriptor(), d.Format, c.Kind) {
		return nil, ErrInvalid
	}
	settings, err := maintenance.Settings(ctx, s.db, c.owner)
	if err != nil {
		if err == provider.ErrInvalid {
			return nil, ErrUpstream
		}
		return nil, err
	}
	if c.Kind == "oauth" {
		return s.oauthModels(ctx, impl, discovery, c, settings)
	}
	base, err := target.NormalizeBase(d.Base)
	if err != nil {
		return nil, ErrInvalid
	}
	if id == nil {
		var found bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM upstream_accesses WHERE base_url=$1 AND provider_kind=$2 AND enabled AND deleted_at IS NULL)`, base, c.owner).Scan(&found); err != nil {
			return nil, reference(err)
		}
		if !found {
			return nil, ErrInvalid
		}
	} else if !slices.ContainsFunc(c.scopes, func(scope string) bool { normal, e := target.NormalizeBase(scope); return e == nil && base == normal }) {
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
	if c.Kind == "header" && !target.ValidHeader(c.Header) {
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
	p, e := s.proxy(ctx, c.proxy, base)
	if e != nil {
		return nil, e
	}
	tr, err := s.network.OpenWithTimeouts(p, base, cfg.TransportKind(c.transport), time.Duration(connect)*time.Millisecond, time.Duration(head)*time.Millisecond)
	if err != nil {
		return nil, ErrUpstream
	}
	ctx, cancel := context.WithTimeout(ctx, (time.Duration(connect)+time.Duration(head)+time.Duration(idle))*time.Millisecond)
	defer cancel()
	return models(ctx, discovery, tr, provider.Account{Base: base, Format: d.Format, Headers: h, Credential: c.Credential, Settings: settings})
}

func reference(err error) error {
	if err == sql.ErrNoRows {
		return ErrInvalid
	}
	return err
}
