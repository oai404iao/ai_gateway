package routing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oai404iao/ai_gateway/internal/affinity"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

type Key struct {
	scope                         [32]byte
	ID, User                      string
	Permissions, Groups, Channels []string
	Expires                       time.Time
	RPM, Concurrent               int
	Quota, Used                   *big.Rat
}

func (k *Key) Permits(c *Candidate) bool {
	return slices.Contains(k.Groups, c.Group) || slices.Contains(k.Channels, c.Channel)
}

type Proxy struct {
	URL      string  `json:"url"`
	Username *string `json:"username,omitempty"`
	Password *string `json:"password,omitempty"`
}
type Candidate struct {
	proxyHash                                                                                                                 [32]byte
	Plan                                                                                                                      *transform.Plan
	Proxy                                                                                                                     *Proxy
	Settings                                                                                                                  json.RawMessage
	ID, Group, Channel, Credential, Revision, Base, Connector, Model, Auth, Secret, Header, Multiplier, Compression, Strategy string
	Account                                                                                                                   string
	Fedramp                                                                                                                   bool
	TokenExpiry                                                                                                               time.Time
	Priority, Weight                                                                                                          int
	Connect, Head, Idle                                                                                                       time.Duration
}
type Route struct {
	Rule, ModelID, Model, Operation, Currency string
	Price                                     billing.Price
	Effective                                 time.Time
	Policy                                    billing.Advanced
	Candidates                                []*Candidate
}
type Settings struct {
	Diagnostics diagnostics.Settings `json:"diagnostics"`
	Affinity    affinity.Policy      `json:"-"`
	AffinityRaw json.RawMessage      `json:"session_affinity"`
	WS          struct {
		Idle int `json:"max_idle_connections"`
		TTL  int `json:"idle_timeout_seconds"`
		Age  int `json:"max_connection_age_seconds"`
	} `json:"websocket"`
	Limits struct {
		Body int64 `json:"proxy_body_bytes"`
		WS   int64 `json:"websocket_message_bytes"`
		Edit int64 `json:"image_edit_body_bytes"`
		File int64 `json:"image_edit_file_bytes"`
	} `json:"request_limits"`
	Retry struct {
		Enabled bool
		Max     int   `json:"max_retries"`
		Status  []int `json:"retryable_status_codes"`
	} `json:"request_retry"`
	Upstream struct {
		Connect int `json:"connect_timeout_seconds"`
		Head    int `json:"response_header_timeout_seconds"`
		Images  int `json:"images_response_header_timeout_seconds"`
		Search  int `json:"standalone_web_search_response_header_timeout_seconds"`
		Idle    int `json:"stream_idle_timeout_seconds"`
	} `json:"upstream"`
	Health struct {
		Threshold int `json:"connection_failure_threshold"`
		Cooldown  int `json:"cooldown_seconds"`
	} `json:"passive_health"`
}
type Snapshot struct {
	Models   []ListedModel
	keys     map[[32]byte]*Key
	Routes   map[[2]string]*Route
	Settings Settings
}

func (s *Snapshot) Authenticate(secret string) *Key {
	k := s.keys[sha256.Sum256([]byte(secret))]
	if k != nil && !k.Expires.IsZero() && !time.Now().Before(k.Expires) {
		return nil
	}
	return k
}

type Runtime struct {
	active    atomic.Pointer[Snapshot]
	mu        sync.Mutex
	reconcile func(*Snapshot)
}

func (r *Runtime) SetReconciler(fn func(*Snapshot)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reconcile = fn
	if s := r.Current(); s != nil {
		fn(s)
	}
}
func (r *Runtime) publish(s *Snapshot) {
	if r.reconcile != nil {
		r.reconcile(s)
	}
	r.active.Store(s)
}
func (r *Runtime) Current() *Snapshot { return r.active.Load() }
func (r *Runtime) Reload(ctx context.Context, db *sql.DB, sqlite bool) error {
	return r.reload(ctx, db, sqlite, false)
}
func (r *Runtime) Publish(ctx context.Context, db *sql.DB, sqlite bool) error {
	return r.reload(ctx, db, sqlite, true)
}
func (r *Runtime) reload(ctx context.Context, db *sql.DB, sqlite, afterCommit bool) (err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// A committed revocation cannot fall back to the previous authorization snapshot.
	defer func() {
		if err != nil && afterCommit {
			r.publish(&Snapshot{})
		}
	}()
	opts := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	if sqlite {
		opts = nil
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	s := &Snapshot{keys: make(map[[32]byte]*Key), Routes: make(map[[2]string]*Route)}
	if err = s.load(ctx, tx, sqlite); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.publish(s)
	return nil
}
func timestamp(v any) (time.Time, error) {
	switch x := v.(type) {
	case nil:
		return time.Time{}, nil
	case time.Time:
		return x, nil
	case string:
		return time.Parse(time.RFC3339Nano, x)
	}
	return time.Time{}, errors.New("invalid timestamp")
}
func query(ctx context.Context, tx *sql.Tx, q string, scan func(*sql.Rows) error) error {
	rows, e := tx.QueryContext(ctx, q)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		if e = scan(rows); e != nil {
			return e
		}
	}
	return rows.Err()
}
func (s *Snapshot) load(ctx context.Context, tx *sql.Tx, sqlite bool) error {
	cfg := &s.Settings
	cfg.Diagnostics = diagnostics.Settings{Capture: true, SkipImages: true, MaxBody: 4 << 20, Tail: 64 << 10, Days: 7}
	cfg.WS.Idle = 32
	cfg.Limits.Body = 32 << 20
	cfg.Limits.WS = 16 << 20
	cfg.Limits.Edit = 64 << 20
	cfg.Limits.File = 32 << 20
	cfg.Upstream.Connect = 5
	cfg.Upstream.Head = 60
	cfg.Upstream.Idle = 60
	cfg.Upstream.Images = 300
	cfg.Upstream.Search = 300
	cfg.Health.Threshold = 3
	cfg.Health.Cooldown = 30
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&raw)
	if err == nil {
		if err = json.Unmarshal(raw, cfg); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if d := cfg.Diagnostics; d.MaxBody < 1 || d.MaxBody > 64<<20 || d.Tail < 1 || d.Tail > 4<<20 || d.Days < 1 || d.Days > 3650 {
		return errors.New("invalid diagnostics settings")
	}
	if cfg.Limits.Body <= 0 || cfg.Limits.WS <= 0 || cfg.Limits.Edit <= 0 || cfg.Limits.File <= 0 || cfg.Retry.Max < 0 || cfg.Retry.Max > 100 || cfg.Health.Threshold < 1 {
		return errors.New("invalid forwarding policy")
	}
	if cfg.AffinityRaw != nil {
		cfg.Affinity, err = affinity.Parse(cfg.AffinityRaw)
		if err != nil {
			return err
		}
	}
	var settings []byte
	err = tx.QueryRowContext(ctx, `SELECT settings_value FROM plugin_settings WHERE plugin_id='codex' AND schema_version=1`).Scan(&settings)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	proxies := map[string]*Proxy{}
	bypass := map[string][]string{}
	hosts := "to_json(no_proxy_hosts)"
	if sqlite {
		hosts = "no_proxy_hosts"
	}
	if err = query(ctx, tx, `SELECT id,proxy_url,username,password,`+hosts+` FROM proxies WHERE enabled`, func(row *sql.Rows) error {
		var id string
		var proxy Proxy
		var b []byte
		var list []string
		if e := row.Scan(&id, &proxy.URL, &proxy.Username, &proxy.Password, &b); e != nil {
			return e
		}
		u, e := url.Parse(proxy.URL)
		if e != nil || u.Hostname() == "" || u.User != nil || !slices.Contains([]string{"http", "https", "socks5", "socks5h", "socks4", "socks4a"}, u.Scheme) || json.Unmarshal(b, &list) != nil {
			return errors.New("invalid proxy")
		}
		proxies[id] = &proxy
		bypass[id] = list
		return nil
	}); err != nil {
		return err
	}
	perms := "to_json(k.permissions),to_json(k.allowed_group_ids)"
	if sqlite {
		perms = "k.permissions,k.allowed_group_ids"
	}
	byID := map[string]*Key{}
	err = query(ctx, tx, `SELECT k.id,k.user_id,k.secret_value,k.expires_at,`+perms+`,coalesce(k.requests_per_minute,0),coalesce(k.max_concurrent_requests,0),cast(k.quota_limit_amount as text),cast(k.quota_used_amount as text)
 FROM api_keys k JOIN users u ON u.id=k.user_id JOIN user_groups g ON g.id=u.user_group_id
 WHERE k.status='active' AND u.status='active' AND NOT k.is_system AND k.deleted_at IS NULL AND u.deleted_at IS NULL AND g.deleted_at IS NULL`, func(row *sql.Rows) error {
		k := new(Key)
		var secret, used string
		var quota *string
		var expires any
		var permissions, groups []byte
		if e := row.Scan(&k.ID, &k.User, &secret, &expires, &permissions, &groups, &k.RPM, &k.Concurrent, &quota, &used); e != nil {
			return e
		}
		var e error
		k.Expires, e = timestamp(expires)
		if e != nil {
			return e
		}
		if json.Unmarshal(permissions, &k.Permissions) != nil || json.Unmarshal(groups, &k.Groups) != nil {
			return errors.New("invalid grants")
		}
		if quota != nil {
			k.Quota, _ = new(big.Rat).SetString(*quota)
			if k.Quota == nil {
				return errors.New("invalid quota")
			}
		}
		k.Used, _ = new(big.Rat).SetString(used)
		if k.Used == nil {
			return errors.New("invalid usage")
		}
		hash := sha256.Sum256([]byte(secret))
		if secret == "" || s.keys[hash] != nil {
			return errors.New("invalid key")
		}
		s.keys[hash] = k
		byID[k.ID] = k
		return nil
	})
	if err != nil {
		return fmt.Errorf("load keys: %w", err)
	}
	if err = query(ctx, tx, `SELECT api_key_id,channel_id FROM api_key_channel_grants`, func(row *sql.Rows) error {
		var k, c string
		if e := row.Scan(&k, &c); e != nil {
			return e
		}
		if key := byID[k]; key != nil {
			key.Channels = append(key.Channels, c)
		}
		return nil
	}); err != nil {
		return err
	}
	if err = s.loadModels(ctx, tx, sqlite); err != nil {
		return err
	}
	slices.SortFunc(s.Models, func(a, b ListedModel) int { return strings.Compare(a.Slug, b.Slug) })
	for _, k := range byID {
		slices.Sort(k.Groups)
		slices.Sort(k.Channels)
		scope, err := json.Marshal([2][]string{k.Groups, k.Channels})
		if err != nil {
			return err
		}
		k.scope = sha256.Sum256(scope)
	}
	return query(ctx, tx, routeSQL, func(row *sql.Rows) error {
		var r Route
		var c Candidate
		var effective, expiry any
		var advanced, scope, overrides []byte
		var proxy *string
		var template []byte
		var dial, head, idle sql.NullInt64
		if e := row.Scan(&r.Rule, &r.Operation, &r.ModelID, &r.Model, &r.Currency, &r.Price.Unit, &r.Price.Input, &r.Price.Cached, &r.Price.CacheWrite, &r.Price.Output, &effective, &advanced, &c.Priority, &c.Strategy, &c.Weight, &c.Model, &c.ID, &c.Compression, &c.Multiplier, &c.Channel, &c.Group, &c.Revision, &c.Base, &c.Connector, &c.Credential, &c.Auth, &c.Header, &c.Secret, &scope, &c.Account, &c.Fedramp, &expiry, &dial, &head, &idle, &proxy, &template, &overrides); e != nil {
			return e
		}
		var e error
		r.Effective, e = timestamp(effective)
		if e != nil {
			return e
		}
		c.TokenExpiry, e = timestamp(expiry)
		if e != nil {
			return e
		}
		format := "open_ai_responses"
		if r.Operation == "chat_completion" {
			format = "open_ai_chat_completions"
		} else if strings.HasPrefix(r.Operation, "images_") {
			format = "open_ai_images"
		}
		c.Plan, e = transform.Compile(format, r.Operation, template, overrides)
		if e != nil {
			return e
		}
		c.Base, e = target.NormalizeBase(c.Base)
		if e != nil {
			return e
		}
		u, e := url.Parse(c.Base)
		if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("invalid upstream base")
		}
		if proxy != nil {
			c.Proxy = proxies[*proxy]
			if c.Proxy == nil {
				return errors.New("disabled or missing proxy")
			}
			host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
			for _, rule := range bypass[*proxy] {
				rule = strings.ToLower(strings.TrimSuffix(rule, "."))
				if host == rule || strings.HasPrefix(rule, "*.") && strings.HasSuffix(host, rule[1:]) {
					c.Proxy = nil
					break
				}
			}
			if c.Proxy != nil {
				raw, err := json.Marshal(c.Proxy)
				if err != nil {
					return err
				}
				c.proxyHash = sha256.Sum256(raw)
			}
		}
		if c.Connector == "codex" {
			c.Settings = settings
		}
		if c.Auth == "header" && !target.ValidHeader(c.Header) {
			return errors.New("forbidden credential header")
		}
		if c.Credential != "" {
			var allowed []string
			if json.Unmarshal(scope, &allowed) != nil || !slices.ContainsFunc(allowed, func(raw string) bool {
				canonical, err := target.NormalizeBase(raw)
				return err == nil && canonical == c.Base
			}) {
				return errors.New("credential scope mismatch")
			}
		}
		if c.Connector != "general" && c.Connector != "codex" {
			return errors.New("unknown connector")
		}
		if c.Connector == "codex" && c.Auth != "codex_oauth" {
			return errors.New("missing connector credential")
		}
		h := cfg.Upstream.Head
		switch r.Operation {
		case "web_search":
			h = cfg.Upstream.Search
		case "images_generation", "images_edit":
			h = cfg.Upstream.Images
		}
		timeout := func(v sql.NullInt64, d int) time.Duration {
			if v.Valid {
				return time.Duration(v.Int64) * time.Millisecond
			}
			return time.Duration(d) * time.Second
		}
		c.Connect = timeout(dial, cfg.Upstream.Connect)
		c.Head = timeout(head, h)
		c.Idle = timeout(idle, cfg.Upstream.Idle)
		if c.Connect <= 0 || c.Head <= 0 || c.Idle <= 0 || c.Weight < 1 {
			return errors.New("invalid channel limits")
		}
		key := [2]string{r.Operation, r.Model}
		v := s.Routes[key]
		if v == nil {
			r.Policy, e = billing.ParseAdvanced(advanced)
			if e != nil {
				return e
			}
			v = &r
			s.Routes[key] = v
		} else if v.Rule != r.Rule {
			return errors.New("ambiguous operation rule")
		}
		if e = v.Policy.ValidatePrice(v.Price, c.Multiplier); e != nil {
			return e
		}
		v.Candidates = append(v.Candidates, &c)
		return nil
	})
}

const routeSQL = `SELECT r.id,r.operation,m.id,m.source_model_id,m.currency,m.price_unit_tokens,
 cast(m.input_unit_price as text),cast(m.cached_input_unit_price as text),cast(m.cache_write_unit_price as text),cast(m.output_unit_price as text),m.price_effective_at,m.advanced_billing,
 t.priority,t.strategy,x.weight,x.upstream_model,c.id,c.request_compression,cast(c.billing_multiplier as text),ch.id,g.id,
 cast(ch.binding_revision as text)||':'||cast(c.revision as text)||':'||cast(a.revision as text)||':'||coalesce(cast(k.revision as text),''),a.base_url,a.connector_kind,
 coalesce(cast(k.id as text),''),coalesce(k.kind,''),coalesce(k.header_name,''),coalesce(o.access_token,k.secret,''),k.allowed_base_urls,
 coalesce(o.account_id,''),coalesce(o.is_fedramp,false),o.access_token_expires_at,a.connect_timeout_ms,a.response_header_timeout_ms,a.stream_idle_timeout_ms,a.proxy_id,ct.document,c.override_document
 FROM model_operation_rules r JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id JOIN models m ON m.id=p.model_id
 JOIN model_capability_tiers t ON t.rule_id=r.id AND t.operation=r.operation JOIN model_capability_candidates x ON x.tier_id=t.id AND x.operation=t.operation
 JOIN channel_capabilities c ON c.id=x.capability_id AND c.operation=x.operation JOIN upstream_channels ch ON ch.id=c.channel_id
 JOIN routing_groups g ON g.id=ch.group_id JOIN upstream_accesses a ON a.id=ch.access_id
 LEFT JOIN config_templates ct ON ct.id=c.config_template_id AND ct.enabled
 LEFT JOIN upstream_credentials k ON k.id=ch.credential_id AND k.connector_kind=a.connector_kind
 LEFT JOIN codex_oauth_credentials o ON o.channel_id=k.id AND o.plugin_id=a.connector_kind
 WHERE (c.config_template_id IS NULL OR ct.id IS NOT NULL) AND r.enabled AND m.enabled AND m.deleted_at IS NULL AND c.enabled AND NOT c.auto_disabled AND c.deleted_at IS NULL AND ch.enabled AND ch.deleted_at IS NULL
 AND g.enabled AND g.deleted_at IS NULL AND a.enabled AND a.deleted_at IS NULL AND (ch.credential_id IS NULL OR (k.enabled AND k.deleted_at IS NULL))
 AND (a.connector_kind!='codex' OR (o.enabled AND NOT o.reauth_required AND o.deleted_at IS NULL AND o.runtime_status='active')) ORDER BY t.priority,c.id`

func Validate(ctx context.Context, tx *sql.Tx, sqlite bool) error {
	s := &Snapshot{keys: make(map[[32]byte]*Key), Routes: make(map[[2]string]*Route)}
	return s.load(ctx, tx, sqlite)
}

type ListedModel struct {
	Slug, DisplayName string
	Capabilities      json.RawMessage
	ServiceTiers      []ModelTier
	grants            []modelGrant
}

type ModelTier struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
}

type modelGrant struct{ group, channel, operation string }

func (m *ListedModel) Access(k *Key) (visible, websocket bool) {
	for _, g := range m.grants {
		if k.Permits(&Candidate{Group: g.group, Channel: g.channel}) {
			visible = true
			if g.operation == "responses-ws" {
				return true, true
			}
		}
	}
	return visible, false
}

// A disabled channel can still advertise a model, but only to keys with a grant
// for a capability that actually lists the chosen upstream model.
func (s *Snapshot) loadModels(ctx context.Context, tx *sql.Tx, sqlite bool) error {
	available := "x.upstream_model=ANY(c.available_models)"
	if sqlite {
		available = "ag_array_contains(c.available_models,x.upstream_model)"
	}
	return query(ctx, tx, `SELECT m.source_model_id,m.display_name,m.advanced_billing,g.id,ch.id,r.operation
 FROM model_operation_rules r JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id JOIN models m ON m.id=p.model_id
 JOIN model_capability_tiers t ON t.rule_id=r.id AND t.operation=r.operation JOIN model_capability_candidates x ON x.tier_id=t.id AND x.operation=t.operation
 JOIN channel_capabilities c ON c.id=x.capability_id AND c.operation=x.operation JOIN upstream_channels ch ON ch.id=c.channel_id
 JOIN routing_groups g ON g.id=ch.group_id JOIN upstream_accesses a ON a.id=ch.access_id
 WHERE r.enabled AND m.enabled AND m.deleted_at IS NULL AND c.deleted_at IS NULL AND ch.deleted_at IS NULL AND g.deleted_at IS NULL AND a.deleted_at IS NULL AND `+available+` ORDER BY m.id`, func(row *sql.Rows) error {
		var slug, displayName string
		var raw []byte
		var grant modelGrant
		if err := row.Scan(&slug, &displayName, &raw, &grant.group, &grant.channel, &grant.operation); err != nil {
			return err
		}
		if len(s.Models) == 0 || s.Models[len(s.Models)-1].Slug != slug {
			var metadata struct {
				Capabilities json.RawMessage `json:"client_capabilities"`
				Tiers        []struct {
					ID          string
					Enabled     *bool
					Description *string
				} `json:"service_tiers"`
			}
			if err := json.Unmarshal(raw, &metadata); err != nil {
				return err
			}
			if strings.TrimSpace(displayName) == "" {
				displayName = slug
			}
			m := ListedModel{Slug: slug, DisplayName: displayName, Capabilities: metadata.Capabilities, ServiceTiers: []ModelTier{}}
			for _, tier := range metadata.Tiers {
				if tier.Enabled == nil || *tier.Enabled {
					m.ServiceTiers = append(m.ServiceTiers, ModelTier{tier.ID, tier.ID, tier.Description})
				}
			}
			s.Models = append(s.Models, m)
		}
		m := &s.Models[len(s.Models)-1]
		m.grants = append(m.grants, grant)
		return nil
	})
}
