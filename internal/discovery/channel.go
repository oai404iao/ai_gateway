package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

type draft struct {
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
	if s.db.QueryRowContext(ctx, `SELECT proxy_url,username,password,`+field+` FROM proxies WHERE enabled AND id=$1`, *id).Scan(&p.URL, &p.Username, &p.Password, &b) != nil || json.Unmarshal(b, &rules) != nil {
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

func (s service) codex(ctx context.Context, id string, scopes []string) (object, error) {
	if s.child == nil || len(scopes) != 1 {
		return nil, ErrInvalid
	}
	var token string
	var account, proxy *string
	var fed bool
	var raw []byte
	now := "now()"
	if s.sqlite {
		now = "ag_now()"
	}
	if s.db.QueryRowContext(ctx, `SELECT access_token,account_id,is_fedramp,CAST(proxy_id AS TEXT) FROM codex_oauth_credentials WHERE channel_id=$1 AND plugin_id='codex' AND enabled AND deleted_at IS NULL AND NOT reauth_required AND (access_token_expires_at IS NULL OR access_token_expires_at>`+now+`)`, id).Scan(&token, &account, &fed, &proxy) != nil {
		return nil, ErrInvalid
	}
	meta := object{"access_token": token, "account_id": account, "is_fedramp": fed}
	err := s.db.QueryRowContext(ctx, `SELECT settings_value FROM plugin_settings WHERE plugin_id='codex' AND schema_version=1`).Scan(&raw)
	if err == nil {
		meta["settings"] = json.RawMessage(raw)
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	var ep struct {
		Base string `json:"responses_base_url"`
	}
	if s.child.Control(ctx, "oauth.endpoints/v1", object{}, &ep) != nil {
		return nil, unavailable
	}
	a, e := target.NormalizeBase(ep.Base)
	b, f := target.NormalizeBase(scopes[0])
	if e != nil || f != nil || a != b {
		return nil, ErrInvalid
	}
	p, e := s.proxy(ctx, proxy, a)
	if e != nil {
		return nil, e
	}
	var models []string
	if s.child.ControlProxy(ctx, "models", meta, p, &models) != nil || len(models) == 0 || len(models) > 10000 {
		return nil, unavailable
	}
	return object{"models": models}, nil
}

func (s service) discover(ctx context.Context, raw []byte) (object, error) {
	var d draft
	if !decode(raw, &d) || d.Credential == nil || !slices.Contains([]string{"open_ai_responses", "open_ai_chat_completions", "open_ai_images"}, d.Format) {
		return nil, ErrInvalid
	}
	var id *string
	if json.Unmarshal(d.Credential, &id) != nil {
		return nil, ErrInvalid
	}
	var secret, header, kind string
	var scopes []string
	if id != nil {
		var b []byte
		var provider string
		if uuid.Validate(*id) != nil || s.db.QueryRowContext(ctx, `SELECT connector_kind,kind,coalesce(secret,''),coalesce(header_name,''),allowed_base_urls FROM upstream_credentials WHERE id=$1 AND enabled AND deleted_at IS NULL`, *id).Scan(&provider, &kind, &secret, &header, &b) != nil || json.Unmarshal(b, &scopes) != nil {
			return nil, ErrInvalid
		}
		if provider == "codex" && kind == "codex_oauth" {
			return s.codex(ctx, *id, scopes)
		}
		if provider != "general" || secret == "" {
			return nil, ErrInvalid
		}
	}
	base, err := target.NormalizeBase(d.Base)
	if err != nil {
		return nil, ErrInvalid
	}
	if id == nil {
		var found bool
		if s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM upstream_accesses WHERE connector_kind='general' AND enabled AND deleted_at IS NULL AND base_url=$1)`, base).Scan(&found) != nil || !found {
			return nil, ErrInvalid
		}
	} else if !slices.ContainsFunc(scopes, func(scope string) bool { normal, e := target.NormalizeBase(scope); return e == nil && base == normal }) {
		return nil, ErrInvalid
	}
	var template []byte
	if d.Template != nil {
		if uuid.Validate(*d.Template) != nil || s.db.QueryRowContext(ctx, `SELECT document FROM config_templates WHERE id=$1 AND enabled`, *d.Template).Scan(&template) != nil {
			return nil, ErrInvalid
		}
	}
	plan, e := transform.Compile(d.Format, "", template, d.Override)
	h := http.Header{"Accept": {"application/json"}}
	if e != nil || plan.RequestHeaders(h) != nil {
		return nil, ErrInvalid
	}
	switch kind {
	case "bearer":
		h.Set("Authorization", "Bearer "+secret)
	case "header":
		if !target.ValidHeader(header) {
			return nil, ErrInvalid
		}
		h.Set(header, secret)
	case "":
	default:
		return nil, ErrInvalid
	}
	var cfg routing.Settings
	var settings []byte
	if s.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&settings) != nil || json.Unmarshal(settings, &cfg) != nil {
		return nil, ErrInvalid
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
	if connect < 1 || connect >= head || idle < 1 || max(head, idle) > 2147483647 {
		return nil, ErrInvalid
	}
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: time.Duration(connect) * time.Millisecond}).DialContext, ResponseHeaderTimeout: time.Duration(head) * time.Millisecond, TLSHandshakeTimeout: time.Duration(connect) * time.Millisecond, DisableCompression: true}
	defer tr.CloseIdleConnections()
	p, e := s.proxy(ctx, d.Proxy, base)
	if e != nil {
		return nil, e
	}
	if p != nil {
		u := proxy.WithCredentials(proxy.Endpoint(p.URL), p.Username, p.Password)
		if u == nil {
			return nil, ErrInvalid
		}
		proxy.Configure(tr, u, time.Duration(connect)*time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(head+idle)*time.Millisecond)
	defer cancel()
	body, e := get(ctx, tr, base+"/v1/models", h, 2<<20)
	var envelope struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if e != nil || json.Unmarshal(body, &envelope) != nil || envelope.Data == nil || len(envelope.Data) > 10000 {
		return nil, unavailable
	}
	models := []string{}
	seen := map[string]bool{}
	for _, m := range envelope.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || len(id) > 1024 {
			return nil, unavailable
		}
		if !seen[id] {
			models = append(models, id)
			seen[id] = true
		}
	}
	return object{"models": models}, nil
}
