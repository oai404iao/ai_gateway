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
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

func (s *Snapshot) read(ctx context.Context, db *sql.DB, sqlite bool, previous *Snapshot) error {
	opts := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	if sqlite {
		opts = nil
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err = s.load(ctx, tx, sqlite); err != nil {
		return err
	}
	plans, err := readScripts(ctx, tx)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.prepareScripts(ctx, plans, previous)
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

const policySQL = `SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`

func ReadPolicy(row *sql.Row, cfg *Settings) error {
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing forwarding_policy setting")
		}
		return err
	}
	parsed, _, err := forwarding.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	*cfg = parsed
	return nil
}

type policyReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func LoadPolicy(ctx context.Context, db policyReader) (Settings, error) {
	var cfg Settings
	err := ReadPolicy(db.QueryRowContext(ctx, policySQL), &cfg)
	return cfg, err
}

func resolveTransport(cfg *Settings, override string) (string, error) {
	kind := cfg.TransportKind(override)
	if !transport.ValidKind(kind) {
		return "", fmt.Errorf("%w: unknown transport", ErrInvalidConfig)
	}
	return kind, nil
}

func (s *Snapshot) load(ctx context.Context, tx *sql.Tx, sqlite bool) error {
	cfg := &s.Settings
	err := ReadPolicy(tx.QueryRowContext(ctx, policySQL), cfg)
	if err != nil {
		return err
	}
	if rt, _ := ctx.Value(runtimeKey{}).(*Runtime); rt != nil && max(cfg.Limits.Body, cfg.Limits.WS) > rt.State().inputLimit() {
		return ErrInputLimit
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
			return fmt.Errorf("%w: invalid proxy", ErrInvalidConfig)
		}
		proxies[id] = &proxy
		bypass[id] = list
		return nil
	}); err != nil {
		return err
	}
	groupIDs := "to_json(k.allowed_group_ids)"
	if sqlite {
		groupIDs = "k.allowed_group_ids"
	}
	s.keysByID = map[string]*Key{}
	err = query(ctx, tx, `SELECT k.id,k.user_id,k.secret_value,k.expires_at,`+groupIDs+`,coalesce(k.requests_per_minute,0),coalesce(k.max_concurrent_requests,0),cast(k.quota_limit_amount as text),cast(k.quota_used_amount as text)
 FROM api_keys k JOIN users u ON u.id=k.user_id JOIN user_groups g ON g.id=u.user_group_id
 WHERE k.status='active' AND u.status='active' AND NOT k.is_system AND k.deleted_at IS NULL AND u.deleted_at IS NULL AND g.deleted_at IS NULL`, func(row *sql.Rows) error {
		k := new(Key)
		var secret, used string
		var quota *string
		var expires any
		var groups []byte
		if e := row.Scan(&k.ID, &k.User, &secret, &expires, &groups, &k.RPM, &k.Concurrent, &quota, &used); e != nil {
			return e
		}
		var e error
		k.Expires, e = timestamp(expires)
		if e != nil {
			return e
		}
		if json.Unmarshal(groups, &k.Groups) != nil {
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
		k.lookup = hash
		s.keys[hash] = k
		s.keysByID[k.ID] = k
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
		if key := s.keysByID[k]; key != nil {
			key.Channels = append(key.Channels, c)
		}
		return nil
	}); err != nil {
		return err
	}
	registry := builtin.From(ctx)
	policies := make(map[string]ChannelPolicy)
	plans := make(map[string]*transform.Plan)
	compile := func(c *Candidate, template, overrides []byte) error {
		c.Plan = plans[c.ID]
		if c.Plan == nil {
			plan, err := transform.CompileOperation(c.UpstreamOperation(), template, overrides)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
			}
			c.Plan, plans[c.ID] = plan, plan
		}
		return nil
	}
	// Channel policy applies even before the channel has an enabled route or a capability.
	err = query(ctx, tx, `SELECT ch.id,ch.allowed_clients,ch.lock_session,ch.filter_client_metadata,ch.upstream_session_header,ch.upstream_user_agent,
 a.provider_kind,coalesce(k.header_name,''),coalesce(cast(c.id as text),''),coalesce(c.operation,''),ct.document,c.override_document
 FROM upstream_channels ch JOIN upstream_accesses a ON a.id=ch.access_id
 LEFT JOIN upstream_credentials k ON k.id=ch.credential_id
 LEFT JOIN channel_capabilities c ON ch.upstream_session_header IS NOT NULL AND c.channel_id=ch.id AND c.deleted_at IS NULL
 LEFT JOIN config_templates ct ON ct.id=c.config_template_id AND ct.enabled
 WHERE ch.deleted_at IS NULL`, func(row *sql.Rows) error {
		var c Candidate
		var raw, template, overrides []byte
		var header sql.NullString
		if err := row.Scan(&c.Channel, &raw, &c.LockSession, &c.FilterClientMetadata, &header, &c.UpstreamUserAgent, &c.Provider, &c.Header, &c.ID, &c.Operation, &template, &overrides); err != nil {
			return err
		}
		clients, err := clientinfo.ParseSet(raw)
		if err != nil {
			return fmt.Errorf("%w: allowed_clients: %w", ErrInvalidConfig, err)
		}
		c.AllowedClients, c.UpstreamSessionHeader = clients, header.String
		p, registered := registry.Lookup(c.Provider)
		if _, supported := p.Provider().(provider.MetadataPolicy); c.FilterClientMetadata && registered && !supported {
			return fmt.Errorf("%w: provider does not support filter_client_metadata", ErrInvalidConfig)
		}
		if c.UpstreamUserAgent != "" && strings.EqualFold(c.Header, "User-Agent") {
			return fmt.Errorf("%w: upstream_user_agent conflicts with credential header", ErrInvalidConfig)
		}
		policies[c.Channel] = c.ChannelPolicy
		if !header.Valid {
			return nil
		}
		if header.String == "" {
			return fmt.Errorf("%w: invalid upstream_session_header", ErrInvalidConfig)
		}
		if c.ID != "" {
			if err := compile(&c, template, overrides); err != nil {
				return err
			}
		}
		return c.ValidateSessionHeader(p.Provider())
	})
	if err != nil {
		return err
	}
	if err = s.loadModels(ctx, tx, sqlite, policies); err != nil {
		return err
	}
	slices.SortFunc(s.Models, func(a, b ListedModel) int { return strings.Compare(a.Slug, b.Slug) })
	for _, k := range s.keysByID {
		slices.Sort(k.Groups)
		slices.Sort(k.Channels)
		scope, err := json.Marshal([2][]string{k.Groups, k.Channels})
		if err != nil {
			return err
		}
		k.scope = sha256.Sum256(scope)
	}
	records, err := quota.Load(ctx, tx, time.Now())
	if err != nil {
		return fmt.Errorf("load credential quotas: %w", err)
	}
	type parsedCredential struct {
		data provider.CredentialData
		hash [32]byte
	}
	credentials := make(map[string]parsedCredential)
	var bindings map[string]*DisableBinding
	if cfg.Disable.Enabled {
		bindings, err = DisableBindings(ctx, tx, sqlite, cfg, "")
		if err != nil {
			return err
		}
	}
	err = query(ctx, tx, routeSQL, func(row *sql.Rows) error {
		r := Route{registry: registry}
		var c Candidate
		var effective, expiry any
		var advanced, scope, overrides, settings, rawData []byte
		var proxy *string
		var template []byte
		var dial, head, idle sql.NullInt64
		if e := row.Scan(&r.Rule, &r.Operation, &r.ModelID, &r.Model, &r.Currency, &r.Price.Unit, &r.Price.Mode, &r.Price.FlatUnitPrice, &r.Price.Input, &r.Price.Cached, &r.Price.CacheWrite, &r.Price.Output, &effective, &advanced, &c.Priority, &c.Strategy, &c.Weight, &c.Model, &c.ID, &c.TargetOperation, &c.ResponsesContinuation, &c.Compression, &c.Multiplier, &c.Channel, &c.Group, &c.Revision, &c.Base, &c.Provider, &c.Transport, &settings, &c.Credential, &c.Auth, &c.Header, &c.Secret, &scope, &rawData, &expiry, &dial, &head, &idle, &proxy, &template, &overrides, &c.AllowExtraCredits, &c.quotaThreshold, &c.CredentialRevision, &c.Access, &c.OAuthAccount, &c.OAuthUser, &c.RefreshGeneration, &c.SessionIdentityMappingEnabled); e != nil {
			return e
		}
		c.ChannelPolicy = policies[c.Channel]
		c.Disable = bindings[c.ID]
		p, ok := registry.Lookup(c.Provider)
		if !ok {
			return nil
		}
		spec, ok := registry.Operation(c.Provider, c.TargetOperation)
		if !ok || !spec.Allows(c.Auth) {
			if c.Credential == "" {
				return nil
			}
			return fmt.Errorf("%w: unsupported provider operation or credential", ErrInvalidConfig)
		}
		record := records[c.Credential]
		c.Operation = r.Operation
		if !SupportsContinuation(c.Provider, c.Auth, c.TargetOperation) {
			c.ResponsesContinuation = "off"
		}
		c.budget = newBudget(p.Provider(), record.Snapshot, record.FreshUntil, c.AllowExtraCredits, c.quotaThreshold, c.Model, c.TargetOperation)
		if c.Auth == "oauth" {
			parsed, ok := credentials[c.Credential]
			if !ok {
				data, err := provider.ParseCredentialData(p.Provider(), rawData)
				if err != nil {
					return err
				}
				parsed = parsedCredential{data, sha256.Sum256(rawData)}
				credentials[c.Credential] = parsed
			}
			c.Data, c.DataHash = parsed.data, parsed.hash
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
		if e = compile(&c, template, overrides); e != nil {
			return e
		}
		var rules []string
		if proxy != nil {
			c.Proxy = proxies[*proxy]
			if c.Proxy == nil {
				return fmt.Errorf("%w: disabled or missing proxy", ErrInvalidConfig)
			}
			rules = bypass[*proxy]
		}
		c.Settings = settings
		if c.TargetOperation == "responses-ws" {
			c.Settings = builtin.WebSocketSettings(p.Provider(), settings)
			if c.Proxy != nil {
				c.Proxy = c.Proxy.canonical()
			}
			if c.Plan.Empty() {
				template, overrides = nil, nil
			}
		}
		if c.Transport, e = resolveTransport(cfg, c.Transport); e != nil {
			return e
		}
		if e = c.ConfigureExecution(cfg, dial, head, idle, rules, template, overrides); e != nil {
			return fmt.Errorf("%w: %w", ErrInvalidConfig, e)
		}
		if c.Auth == "header" && !target.ValidHeader(c.Header) {
			return fmt.Errorf("%w: forbidden credential header", ErrInvalidConfig)
		}
		if c.Credential != "" {
			var allowed []string
			if json.Unmarshal(scope, &allowed) != nil || !slices.ContainsFunc(allowed, func(raw string) bool {
				canonical, err := target.NormalizeBase(raw)
				return err == nil && canonical == c.Base
			}) {
				return fmt.Errorf("%w: credential scope mismatch", ErrInvalidConfig)
			}
		}
		if c.Weight < 1 {
			return fmt.Errorf("%w: invalid channel limits", ErrInvalidConfig)
		}
		key := [2]string{r.Operation, r.Model}
		v := s.Routes[key]
		if v == nil {
			r.Policy, e = billing.ParseAdvanced(advanced)
			if e != nil {
				return fmt.Errorf("%w: %w", ErrInvalidConfig, e)
			}
			v = &r
			s.Routes[key] = v
		} else if v.Rule != r.Rule {
			return fmt.Errorf("%w: ambiguous operation rule", ErrInvalidConfig)
		}
		if e = v.Policy.ValidatePrice(v.Price, c.Multiplier); e != nil {
			return fmt.Errorf("%w: %w", ErrInvalidConfig, e)
		}
		v.Candidates = append(v.Candidates, &c)
		for _, key := range c.keys() {
			delete(s.inactive, key.owner())
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, r := range s.Routes {
		r.compileRotation()
	}
	return nil
}

const routeSQL = `SELECT r.id,r.operation,m.id,m.source_model_id,m.currency,m.price_unit_tokens,m.billing_mode,cast(m.flat_unit_price as text),
 cast(m.input_unit_price as text),cast(m.cached_input_unit_price as text),cast(m.cache_write_unit_price as text),cast(m.output_unit_price as text),m.price_effective_at,m.advanced_billing,
 t.priority,t.strategy,x.weight,x.upstream_model,c.id,x.target_operation,c.responses_continuation,c.request_compression,cast(c.billing_multiplier as text),ch.id,g.id,
 cast(ch.binding_revision as text)||':'||cast(c.revision as text)||':'||cast(a.revision as text)||':'||coalesce(cast(k.revision as text),''),a.base_url,a.provider_kind,coalesce(k.transport_kind,''),ps.settings_value,
 coalesce(cast(k.id as text),''),coalesce(k.kind,''),coalesce(k.header_name,''),coalesce(o.access_token,k.secret,''),k.allowed_base_urls,
 o.provider_data,o.access_token_expires_at,a.connect_timeout_ms,a.response_header_timeout_ms,a.stream_idle_timeout_ms,k.proxy_id,ct.document,c.override_document,ch.allow_extra_credits,coalesce(k.quota_threshold_percent,0),coalesce(cast(k.revision as text),''),a.id,coalesce(o.account_id,''),coalesce(o.user_id,''),coalesce(o.refresh_generation,0),coalesce(k.session_identity_mapping_enabled,false)
 FROM model_operation_rules r JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id JOIN models m ON m.id=p.model_id
 JOIN model_capability_tiers t ON t.rule_id=r.id AND t.operation=r.operation JOIN model_capability_candidates x ON x.tier_id=t.id AND x.operation=t.operation
 JOIN channel_capabilities c ON c.id=x.capability_id AND c.operation=x.target_operation JOIN upstream_channels ch ON ch.id=c.channel_id
 JOIN routing_groups g ON g.id=ch.group_id JOIN upstream_accesses a ON a.id=ch.access_id
 LEFT JOIN config_templates ct ON ct.id=c.config_template_id AND ct.enabled
 LEFT JOIN upstream_credentials k ON k.id=ch.credential_id AND k.provider_kind=a.provider_kind
 LEFT JOIN provider_settings ps ON ps.provider_kind=a.provider_kind AND ps.schema_version=1
 LEFT JOIN oauth_credentials o ON o.credential_id=k.id AND k.kind='oauth' AND o.provider_kind=a.provider_kind
 WHERE (c.config_template_id IS NULL OR ct.id IS NOT NULL) AND r.enabled AND m.enabled AND m.deleted_at IS NULL AND c.enabled AND NOT c.auto_disabled AND c.deleted_at IS NULL AND ch.enabled AND ch.deleted_at IS NULL
 AND g.enabled AND g.deleted_at IS NULL AND a.enabled AND a.deleted_at IS NULL AND (ch.credential_id IS NULL OR (k.enabled AND k.deleted_at IS NULL))
 AND (k.id IS NULL OR k.kind!='oauth' OR (NOT o.reauth_required AND o.deleted_at IS NULL AND o.refresh_state='idle'))`

var ErrInvalidConfig = errors.New("invalid routing configuration")

func Validate(ctx context.Context, tx *sql.Tx, sqlite bool) error {
	s := &Snapshot{keys: make(map[[32]byte]*Key), Routes: make(map[[2]string]*Route)}
	err := s.load(ctx, tx, sqlite)
	if errors.Is(err, ErrInputLimit) {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return err
}
