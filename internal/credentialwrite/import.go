package credentialwrite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadProxy(ctx context.Context, db queryer, sqlite bool, id string) (proxy, error) {
	var p proxy
	var raw string
	field := "array_to_json(no_proxy_hosts)::text"
	if sqlite {
		field = "no_proxy_hosts"
	}
	err := db.QueryRowContext(ctx, `SELECT id,name,proxy_url,username,password,`+field+`,enabled FROM proxies WHERE id=$1`, id).Scan(&p.Key, &p.Name, &p.URL, &p.Username, &p.Password, &raw, &p.Enabled)
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal([]byte(raw), &p.Hosts)
}

type importData struct {
	settings
	Provider string          `json:"provider_kind"`
	Data     json.RawMessage `json:"provider_data"`
	ID       string          `json:"id_token"`
	Access   string          `json:"access_token"`
	Refresh  string          `json:"refresh_token"`
	Account  *string         `json:"account_id"`
	User     *string         `json:"user_id"`
	tokens   provider.Tokens
	adapter  provider.Provider
	models   []string
	base     string
	start    time.Time
	network  proxy
}

func (h handler) prepare(ctx context.Context, raw []byte) (*importData, error) {
	c := &importData{settings: settings{Enabled: true, Threshold: 95}, start: time.Now().UTC()}
	if !parse(raw, c) {
		return nil, invalid
	}
	c.Label = strings.TrimSpace(c.Label)
	c.Access = strings.TrimSpace(c.Access)
	c.Refresh = strings.TrimSpace(c.Refresh)
	c.ID = strings.TrimSpace(c.ID)
	if !c.valid() || c.Access == "" || c.Refresh == "" || strings.IndexFunc(c.Access+c.Refresh+c.ID, unicode.IsControl) >= 0 {
		return nil, invalid
	}
	p, ok := builtin.From(ctx).Lookup(c.Provider)
	if !ok {
		return nil, invalid
	}
	importer, ok := p.Provider().(provider.CredentialImporter)
	if !ok {
		return nil, invalid
	}
	c.base = p.Descriptor().DefaultBase
	target := p.Target(provider.Import)
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || c.base == "" {
		return nil, unavailable
	}
	declared := provider.Identity{Account: c.Account, User: c.User}
	tokens := provider.Tokens{Access: &c.Access, Refresh: &c.Refresh, Identity: declared}
	if c.ID != "" {
		tokens.ID = &c.ID
	}
	if c.Data == nil && (c.Account != nil || c.User != nil) {
		c.Data, _ = json.Marshal(map[string]*string{"account_id": c.Account, "user_id": c.User})
	}
	var network *routing.Proxy
	if c.Proxy != nil {
		p, err := loadProxy(ctx, h.db, h.sqlite, *c.Proxy)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if !p.Enabled {
			return nil, invalid
		}
		c.network = p
		network = &routing.Proxy{URL: p.URL, Username: p.Username, Password: p.Password}
		host := strings.ToLower(u.Hostname())
		for _, rule := range p.Hosts {
			rule = strings.ToLower(strings.TrimSuffix(rule, "."))
			if rule == host || strings.HasPrefix(rule, "*.") && strings.HasSuffix(host, rule[1:]) {
				network = nil
				break
			}
		}
	}
	settings, err := maintenance.Settings(ctx, h.db, c.Provider)
	if err != nil {
		if errors.Is(err, provider.ErrInvalid) || errors.Is(err, routing.ErrInvalidConfig) {
			return nil, unavailable
		}
		return nil, err
	}
	sender, err := h.network.Open(ctx, h.db, network, target, c.transportKind())
	if err != nil {
		if errors.Is(err, provider.ErrInvalid) || errors.Is(err, routing.ErrInvalidConfig) {
			return nil, unavailable
		}
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	result, err := importer.Import(ctx, sender, provider.ImportInput{Tokens: tokens, ProviderData: c.Data, Settings: settings})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, provider.ErrInvalid) {
			return nil, invalid
		}
		return nil, upstream
	}
	t := result.Tokens
	if t.Access == nil || t.Refresh == nil || *t.Access == "" || *t.Refresh == "" {
		return nil, invalid
	}
	if !t.Identity.MatchesDeclared(declared) {
		return nil, invalid
	}
	if t.ProviderData == nil {
		t.ProviderData = json.RawMessage(`{}`)
	}
	c.tokens, c.adapter = t, p.Provider()
	_, err = provider.ParseCredentialData(c.adapter, t.ProviderData)
	if err != nil {
		return nil, invalid
	}
	c.models = result.Models
	if c.models == nil {
		c.models = []string{}
	}
	return c, nil
}

func (x mutation) stamp(t time.Time) any {
	if x.sqlite {
		return t.UTC().Format(consolehttp.Micros)
	}
	return t.UTC()
}

type storedImport struct {
	id, scope  string
	generation int64
	settings
}

func (x mutation) lookup(c *importData) (storedImport, error) {
	identity := c.tokens.Identity
	if identity.Account == nil && identity.User == nil {
		return storedImport{}, nil
	}
	lock := " FOR UPDATE OF c,u"
	if x.sqlite {
		lock = ""
	}
	rows, err := x.tx.QueryContext(x.ctx, `SELECT c.credential_id,c.refresh_generation,u.enabled,c.user_id,u.allowed_base_urls,c.email,c.label,u.proxy_id,u.transport_kind,u.quota_threshold_percent,u.session_identity_mapping_enabled`+liveRows+` AND c.account_id IS NOT DISTINCT FROM $1 AND c.provider_kind=$2`+lock, identity.Account, c.Provider)
	if err != nil {
		return storedImport{}, err
	}
	defer rows.Close()
	var records []storedImport
	var candidates []maintenance.IdentityCandidate
	for rows.Next() {
		var v storedImport
		var candidate maintenance.IdentityCandidate
		if err := rows.Scan(&v.id, &v.generation, &v.Enabled, &candidate.User, &v.scope, &candidate.Email, &v.Label, &v.Proxy, &v.Transport, &v.Threshold, &v.SessionIdentityMappingEnabled); err != nil {
			return storedImport{}, err
		}
		records = append(records, v)
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return storedImport{}, err
	}
	i, err := maintenance.IdentityMatch(identity.User, identity.Email, candidates)
	if err != nil {
		return storedImport{}, conflict
	}
	if i < 0 {
		return storedImport{}, nil
	}
	row := records[i]
	var allowed []string
	if json.Unmarshal([]byte(row.scope), &allowed) != nil || !slices.Contains(allowed, c.base) {
		return storedImport{}, conflict
	}
	previous := provider.Identity{Account: identity.Account, User: candidates[i].User}
	c.tokens, err = provider.MergeIdentity(c.adapter, previous, c.tokens)
	if err != nil {
		return storedImport{}, conflict
	}
	return row, nil
}

func (x mutation) save(c *importData) (string, bool, error) {
	if c.Proxy != nil {
		p, err := loadProxy(x.ctx, x.tx, x.sqlite, *c.Proxy)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", false, err
		}
		if !p.Enabled || !reflect.DeepEqual(p, c.network) {
			return "", false, conflict
		}
	}
	old, err := x.lookup(c)
	if err != nil {
		return "", false, err
	}
	t := c.tokens
	id := old.id
	models, _ := json.Marshal(c.models)
	scope, _ := json.Marshal([]string{c.base})
	var expiry any
	if t.Expiry != nil {
		expiry = x.stamp(*t.Expiry)
	}
	created := id == ""
	if created {
		id = uuid.NewString()
	} else {
		c.Enabled = old.Enabled
		if c.Proxy == nil {
			c.Proxy = old.Proxy
		}
		if c.Transport == nil {
			c.Transport = old.Transport
		}
		if c.SessionIdentityMappingEnabled == nil {
			c.SessionIdentityMappingEnabled = old.SessionIdentityMappingEnabled
		}
	}
	args := []any{c.Label, t.Identity.Email, t.Identity.Plan, t.ID, t.Access, t.Refresh, expiry, string(models), t.Identity.User, string(t.ProviderData), id}
	action := "create"
	var before any = struct{}{}
	if created {
		mappingEnabled := c.Provider == "codex"
		if c.SessionIdentityMappingEnabled != nil {
			mappingEnabled = *c.SessionIdentityMappingEnabled
		}
		err = x.one(`INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,enabled,provider_kind,quota_threshold_percent,session_identity_mapping_enabled,proxy_id,transport_kind) VALUES($1,$2,'oauth',$3,$4,$5,$6,$7,$8,$9)`, id, c.Label, string(scope), c.Enabled, c.Provider, c.Threshold, mappingEnabled, c.Proxy, c.Transport)
		if err == nil {
			err = x.one(`INSERT INTO oauth_credentials(label,email,plan_type,id_token,access_token,refresh_token,access_token_expires_at,available_models,user_id,provider_data,credential_id,account_id,last_refreshed_at,provider_kind) VALUES($1,$2,$3,coalesce($4,''),$5,$6,$7,$8,$9,$10,$11,$12,`+x.now+`,$13)`, append(args, t.Identity.Account, c.Provider)...)
		}
	} else {
		before = old.settings
		action = "update"
		err = x.one(`UPDATE upstream_credentials SET name=$1,quota_threshold_percent=$2,proxy_id=$3,session_identity_mapping_enabled=$4,transport_kind=$5,revision=$6,updated_at=`+x.now+` WHERE id=$7 AND deleted_at IS NULL`, c.Label, c.Threshold, c.Proxy, c.SessionIdentityMappingEnabled, c.Transport, uuid.NewString(), id)
		if err == nil {
			err = x.one(`UPDATE oauth_credentials SET label=$1,email=$2,plan_type=$3,id_token=coalesce($4,''),access_token=$5,refresh_token=$6,access_token_expires_at=$7,available_models=$8,user_id=$9,provider_data=$10,refresh_generation=refresh_generation+1,reauth_required=false,last_error_code=NULL,last_error_summary=NULL,updated_at=`+x.now+`,last_refreshed_at=`+x.now+`,refresh_state='idle' WHERE credential_id=$11 AND refresh_generation=$12 AND last_refreshed_at <= $13 AND deleted_at IS NULL`, append(args, old.generation, x.stamp(c.start))...)
		}
	}
	if err != nil {
		return "", false, err
	}
	return id, created, x.audit(id, action, before, c.settings)
}
