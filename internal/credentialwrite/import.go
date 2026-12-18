package credentialwrite

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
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
	ID       string  `json:"id_token"`
	Access   string  `json:"access_token"`
	Refresh  string  `json:"refresh_token"`
	Account  *string `json:"account_id"`
	User     *string `json:"user_id"`
	identity struct {
		Email   *string `json:"email"`
		Account *string `json:"account_id"`
		User    *string `json:"user_id"`
		Plan    *string `json:"plan_type"`
		Fedramp bool    `json:"is_fedramp"`
	}
	expiry  *time.Time
	models  []string
	base    string
	start   time.Time
	network proxy
}

func resolve(claim, provided *string) (*string, error) {
	if provided == nil {
		return claim, nil
	}
	s := strings.TrimSpace(*provided)
	if s == "" || len(s) > 300 || strings.IndexFunc(s, unicode.IsControl) >= 0 || claim != nil && s != *claim {
		return nil, invalid
	}
	return &s, nil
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
	if h.child == nil {
		return nil, unavailable
	}
	if c.ID == "" {
		c.ID = c.Access
	}
	var ep struct {
		Base string `json:"responses_base_url"`
	}
	call := h.child.Control
	if call(ctx, "oauth.endpoints/v1", struct{}{}, &ep) != nil {
		return nil, upstream
	}
	u, err := url.Parse(ep.Base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, upstream
	}
	c.base = ep.Base
	if call(ctx, "parse_identity", map[string]string{"token": c.ID}, &c.identity) != nil || call(ctx, "parse_expiration", map[string]string{"token": c.Access}, &c.expiry) != nil {
		return nil, invalid
	}
	if c.Account, err = resolve(c.identity.Account, c.Account); err != nil {
		return nil, err
	}
	if c.User, err = resolve(c.identity.User, c.User); err != nil {
		return nil, err
	}
	if c.Account == nil && c.User == nil {
		return nil, invalid
	}
	var network any
	if c.Proxy != nil {
		p, err := loadProxy(ctx, h.db, h.sqlite, *c.Proxy)
		if err != nil || !p.Enabled {
			return nil, invalid
		}
		c.network = p
		network = map[string]any{"url": p.URL, "username": p.Username, "password": p.Password}
		host := strings.ToLower(u.Hostname())
		for _, rule := range p.Hosts {
			rule = strings.ToLower(strings.TrimSuffix(rule, "."))
			if rule == host || strings.HasPrefix(rule, "*.") && strings.HasSuffix(host, rule[1:]) {
				network = nil
				break
			}
		}
	}
	meta := map[string]any{"access_token": c.Access, "account_id": c.Account, "is_fedramp": c.identity.Fedramp}
	if err = h.child.ControlProxy(ctx, "models", meta, network, &c.models); err != nil || len(c.models) == 0 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, upstream
	}
	return c, nil
}

func (x mutation) stamp(t time.Time) any {
	if x.sqlite {
		return t.UTC().Format("2006-01-02T15:04:05.000000Z")
	}
	return t.UTC()
}

func (x mutation) save(c *importData) (string, bool, error) {
	if c.Proxy != nil {
		p, err := loadProxy(x.ctx, x.tx, x.sqlite, *c.Proxy)
		if err != nil || !p.Enabled || !reflect.DeepEqual(p, c.network) {
			return "", false, conflict
		}
	}
	lock := " FOR UPDATE OF c,u"
	if x.sqlite {
		lock = ""
	}
	rows, err := x.tx.QueryContext(x.ctx, `SELECT c.channel_id,c.refresh_generation,c.enabled,c.user_id,u.allowed_base_urls,c.email,c.label,c.proxy_id,c.quota_threshold_percent`+liveRows+` AND c.account_id IS NOT DISTINCT FROM $1`+lock, c.Account)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	var id string
	var generation int64
	var old settings
	for rows.Next() {
		var candidate, scope string
		var gen int64
		var user, email *string
		var s settings
		if err = rows.Scan(&candidate, &gen, &s.Enabled, &user, &scope, &email, &s.Label, &s.Proxy, &s.Threshold); err != nil {
			return "", false, err
		}
		if c.User != nil && user != nil && *user != *c.User {
			continue
		}
		if user == nil || c.User == nil {
			if email == nil || c.identity.Email == nil || !strings.EqualFold(*email, *c.identity.Email) {
				return "", false, conflict
			}
		}
		var allowed []string
		if id != "" || json.Unmarshal([]byte(scope), &allowed) != nil || !slices.Contains(allowed, c.base) {
			return "", false, conflict
		}
		id, generation, old = candidate, gen, s
	}
	if err = rows.Err(); err != nil {
		return "", false, err
	}
	models, _ := json.Marshal(c.models)
	scope, _ := json.Marshal([]string{c.base})
	var expiry any
	if c.expiry != nil {
		expiry = x.stamp(*c.expiry)
	}
	created := id == ""
	if created {
		id = uuid.NewString()
	} else {
		c.Enabled = old.Enabled
	}
	args := []any{c.Label, c.Enabled, c.Threshold, c.Proxy, c.identity.Email, c.identity.Plan, c.identity.Fedramp, c.ID, c.Access, c.Refresh, expiry, string(models), c.User, id}
	action := "create"
	var before any = struct{}{}
	if created {
		err = x.one(`INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,enabled,connector_kind) VALUES($1,$2,'codex_oauth',$3,$4,'codex')`, id, c.Label, string(scope), c.Enabled)
		if err == nil {
			err = x.one(`INSERT INTO codex_oauth_credentials(label,enabled,quota_threshold_percent,proxy_id,email,plan_type,is_fedramp,id_token,access_token,refresh_token,access_token_expires_at,available_models,user_id,channel_id,account_id,last_refreshed_at,runtime_status,plugin_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,`+x.now+`,CASE WHEN $2 THEN 'active' ELSE 'disabled' END,'codex')`, append(args, c.Account)...)
		}
	} else {
		before = old
		action = "update"
		err = x.one(`UPDATE upstream_credentials SET name=$1,revision=$2,updated_at=`+x.now+` WHERE id=$3 AND deleted_at IS NULL`, c.Label, uuid.NewString(), id)
		if err == nil {
			err = x.one(`UPDATE codex_oauth_credentials SET label=$1,enabled=$2,quota_threshold_percent=$3,proxy_id=$4,email=$5,plan_type=$6,is_fedramp=$7,id_token=$8,access_token=$9,refresh_token=$10,access_token_expires_at=$11,available_models=$12,user_id=COALESCE($13,user_id),refresh_generation=refresh_generation+1,reauth_required=false,last_error_code=NULL,last_error_summary=NULL,updated_at=`+x.now+`,last_refreshed_at=`+x.now+`,runtime_status=`+statusPrefix+statusQuota+` WHERE channel_id=$14 AND refresh_generation=$15 AND last_refreshed_at <= $16 AND deleted_at IS NULL`, append(args, generation, x.stamp(c.start))...)
		}
	}
	if err != nil {
		return "", false, err
	}
	return id, created, x.audit(id, action, before, c.settings)
}
