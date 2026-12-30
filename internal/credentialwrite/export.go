package credentialwrite

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/provider"
)

type exported struct {
	Provider  string          `json:"provider_kind"`
	Data      json.RawMessage `json:"provider_data"`
	Label     string          `json:"label"`
	Email     *string         `json:"email"`
	Account   *string         `json:"account_id"`
	User      *string         `json:"user_id"`
	Plan      *string         `json:"plan_type"`
	Fedramp   bool            `json:"is_fedramp"`
	ID        string          `json:"id_token"`
	Access    string          `json:"access_token"`
	Refresh   string          `json:"refresh_token"`
	Proxy     *string         `json:"proxy_key"`
	Threshold int             `json:"quota_threshold_percent"`
	Enabled   bool            `json:"enabled"`
	*exportV4
}

type exportV4 struct {
	Mapping   bool    `json:"session_identity_mapping_enabled"`
	Transport *string `json:"transport_kind"`
}

type proxy struct {
	Key      string   `json:"proxy_key"`
	Name     string   `json:"name"`
	URL      string   `json:"proxy_url"`
	Username *string  `json:"username"`
	Password *string  `json:"password"`
	Hosts    []string `json:"no_proxy_hosts"`
	Enabled  bool     `json:"enabled"`
}

func (x mutation) export(raw []byte) (any, error) {
	in := struct {
		Version  int      `json:"version"`
		Provider *string  `json:"provider_kind"`
		IDs      []string `json:"credential_ids"`
		Proxies  bool     `json:"include_proxies"`
	}{Version: 4, IDs: []string{}, Proxies: true}
	if !parse(raw, &in) || in.IDs == nil || len(in.IDs) > 1000 {
		return nil, invalid
	}
	scope := ""
	if in.Version == 3 {
		scope = "codex"
	} else if in.Version != 4 {
		return nil, invalid
	}
	if in.Provider != nil {
		if !provider.ValidKind(*in.Provider) || scope != "" && scope != *in.Provider {
			return nil, invalid
		}
		scope = *in.Provider
	}
	seen := map[string]bool{}
	args := []any{scope}
	marks := []string{}
	for i, id := range in.IDs {
		if !consolehttp.ValidID(id) || seen[id] {
			return nil, invalid
		}
		seen[id] = true
		args = append(args, id)
		marks = append(marks, fmt.Sprintf("$%d", i+2))
	}
	query := `SELECT c.provider_kind,c.provider_data,c.label,c.email,c.account_id,c.user_id,c.plan_type,c.is_fedramp,c.id_token,c.access_token,c.refresh_token,u.proxy_id,u.quota_threshold_percent,u.enabled,u.session_identity_mapping_enabled,u.transport_kind` + liveRows + ` AND ($1='' OR c.provider_kind=$1)`
	if len(in.IDs) > 0 {
		query += ` AND c.credential_id IN (` + strings.Join(marks, ",") + `)`
	}
	rows, err := x.tx.QueryContext(x.ctx, query+` ORDER BY c.label,c.credential_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []exported{}
	ids := map[string]bool{}
	for rows.Next() {
		var c exported
		var v4 exportV4
		var data []byte
		if err = rows.Scan(&c.Provider, &data, &c.Label, &c.Email, &c.Account, &c.User, &c.Plan, &c.Fedramp, &c.ID, &c.Access, &c.Refresh, &c.Proxy, &c.Threshold, &c.Enabled, &v4.Mapping, &v4.Transport); err != nil {
			return nil, err
		}
		c.Data = data
		if in.Version == 4 {
			c.exportV4 = &v4
		}
		if !in.Proxies {
			c.Proxy = nil
		}
		if c.Proxy != nil {
			ids[*c.Proxy] = true
		}
		items = append(items, c)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(in.IDs) > 0 && len(in.IDs) != len(items) {
		return nil, sql.ErrNoRows
	}
	proxies := []proxy{}
	for id := range ids {
		p, err := loadProxy(x.ctx, x.tx, x.sqlite, id)
		if err != nil {
			return nil, err
		}
		proxies = append(proxies, p)
	}
	slices.SortFunc(proxies, func(a, b proxy) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return strings.Compare(a.Key, b.Key)
	})
	if err = x.audit(x.actor, "export", struct{}{}, map[string]int{"credential_count": len(items), "proxy_count": len(proxies)}); err != nil {
		return nil, err
	}
	kind, version := "ai-gateway-oauth-credentials", 4
	if in.Version == 3 {
		kind, version = "ai-gateway-codex-credentials", 3
	}
	return map[string]any{"type": kind, "version": version, "exported_at": time.Now().UTC(), "proxies": proxies, "credentials": items}, nil
}
