package credentialwrite

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

type exported struct {
	Label     string  `json:"label"`
	Email     *string `json:"email"`
	Account   *string `json:"account_id"`
	User      *string `json:"user_id"`
	Plan      *string `json:"plan_type"`
	Fedramp   bool    `json:"is_fedramp"`
	ID        string  `json:"id_token"`
	Access    string  `json:"access_token"`
	Refresh   string  `json:"refresh_token"`
	Proxy     *string `json:"proxy_key"`
	Threshold int     `json:"quota_threshold_percent"`
	Enabled   bool    `json:"enabled"`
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
		IDs     []string `json:"credential_ids"`
		Proxies bool     `json:"include_proxies"`
	}{[]string{}, true}
	if !parse(raw, &in) || in.IDs == nil || len(in.IDs) > 1000 {
		return nil, invalid
	}
	seen := map[string]bool{}
	args := make([]any, 0, len(in.IDs))
	marks := []string{}
	for i, id := range in.IDs {
		if !validID(id) || seen[id] {
			return nil, invalid
		}
		seen[id] = true
		args = append(args, id)
		marks = append(marks, fmt.Sprintf("$%d", i+1))
	}
	query := `SELECT c.label,c.email,c.account_id,c.user_id,c.plan_type,c.is_fedramp,c.id_token,c.access_token,c.refresh_token,c.proxy_id,c.quota_threshold_percent,c.enabled` + liveRows
	if len(args) > 0 {
		query += ` AND c.channel_id IN (` + strings.Join(marks, ",") + `)`
	}
	rows, err := x.tx.QueryContext(x.ctx, query+` ORDER BY c.label,c.channel_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []exported{}
	ids := map[string]bool{}
	for rows.Next() {
		var c exported
		if err = rows.Scan(&c.Label, &c.Email, &c.Account, &c.User, &c.Plan, &c.Fedramp, &c.ID, &c.Access, &c.Refresh, &c.Proxy, &c.Threshold, &c.Enabled); err != nil {
			return nil, err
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
	if len(args) > 0 && len(args) != len(items) {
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
	return map[string]any{"type": "ai-gateway-codex-credentials", "version": 3, "exported_at": time.Now().UTC(), "proxies": proxies, "credentials": items}, nil
}
