package network

import (
	"encoding/json"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type common struct {
	Name    string `json:"name"`
	Enabled *bool  `json:"enabled"`
}

func (c common) valid() bool {
	return c.Enabled != nil && strings.TrimSpace(c.Name) != "" && utf8.RuneCountInString(c.Name) <= 100 && !strings.ContainsRune(c.Name, 0)
}

func (x change) credential(b []byte) error {
	if x.action == "delete" {
		var used bool
		if err := x.row(`SELECT EXISTS(SELECT 1 FROM upstream_channels WHERE credential_id=$1 AND deleted_at IS NULL)`, x.id).Scan(&used); err != nil {
			return err
		}
		if used {
			return credentialInUse
		}
		if err := x.run(`UPDATE upstream_credentials SET secret=NULL,proxy_id=NULL,enabled=FALSE,deleted_at=`+x.now+`,updated_at=`+x.now+`,revision=$1 WHERE id=$2`, uuid.NewString(), x.id); err != nil {
			return err
		}
		return x.run(`DELETE FROM credential_identity_mappings WHERE credential_id=$1`, x.id)
	}
	var v struct {
		common
		Kind                          string          `json:"kind"`
		Provider                      *string         `json:"provider_kind"`
		Header                        *string         `json:"header_name"`
		Secret                        json.RawMessage `json:"secret"`
		Proxy                         json.RawMessage `json:"proxy_id"`
		Transport                     json.RawMessage `json:"transport_kind"`
		Threshold                     *int            `json:"quota_threshold_percent"`
		SessionIdentityMappingEnabled *bool           `json:"session_identity_mapping_enabled"`
		Allowed                       []string        `json:"allowed_base_urls"`
	}
	kind := "general"
	v.Provider = &kind
	if !consolehttp.Decode(b, &v) || !v.valid() || v.Provider == nil || len(v.Allowed) == 0 {
		return invalid
	}
	if v.Threshold != nil && (*v.Threshold < 1 || *v.Threshold > 100) {
		return invalid
	}
	p, ok := builtin.From(x.ctx).Lookup(*v.Provider)
	if !ok {
		return invalid
	}
	allowed := false
	for _, spec := range p.Descriptor().Operations {
		allowed = allowed || spec.Allows(v.Kind)
	}
	if !allowed {
		return invalid
	}
	switch v.Kind {
	case "bearer":
		if v.Header != nil {
			return invalid
		}
	case "header":
		if v.Header == nil || !target.ValidHeader(*v.Header) {
			return invalid
		}
		*v.Header = strings.ToLower(*v.Header)
	default:
		return invalid
	}
	seen := map[string]bool{}
	for i, raw := range v.Allowed {
		normalized, err := target.NormalizeBase(raw)
		if err != nil || seen[normalized] {
			return invalid
		}
		v.Allowed[i] = normalized
		seen[normalized] = true
	}
	var secret string
	var proxyID, transportKind *string
	if x.action == "update" {
		var kind, provider string
		if err := x.row(`SELECT provider_kind,kind,secret,proxy_id,transport_kind FROM upstream_credentials WHERE id=$1`, x.id).Scan(&provider, &kind, &secret, &proxyID, &transportKind); err != nil {
			return err
		}
		if kind != v.Kind || provider != *v.Provider {
			return invalid
		}
		rows, err := x.tx.QueryContext(x.ctx, `SELECT a.base_url FROM upstream_channels c JOIN upstream_accesses a ON c.access_id=a.id WHERE c.credential_id=$1 AND c.deleted_at IS NULL`, x.id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var base string
			if err = rows.Scan(&base); err != nil {
				return err
			}
			scope, e := target.NormalizeBase(base)
			if e != nil || !seen[scope] {
				return invalid
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
	}
	if v.Transport != nil {
		if json.Unmarshal(v.Transport, &transportKind) != nil || transportKind != nil && !transport.ValidKind(*transportKind) {
			return invalid
		}
	}
	if v.Proxy != nil {
		var next *string
		if json.Unmarshal(v.Proxy, &next) != nil {
			return invalid
		}
		if next != nil {
			if !consolehttp.ValidID(*next) {
				return invalid
			}
			var ok bool
			if err := x.row(`SELECT EXISTS(SELECT 1 FROM proxies WHERE id=$1 AND enabled)`, *next).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return invalid
			}
		}
		proxyID = next
	}
	if v.Secret != nil {
		var next string
		if json.Unmarshal(v.Secret, &next) != nil {
			return invalid
		}
		secret = next
	}
	if strings.TrimSpace(secret) == "" || strings.IndexFunc(secret, unicode.IsControl) >= 0 {
		return invalid
	}
	scope, _ := json.Marshal(v.Allowed)
	if x.action == "create" {
		mappingEnabled := false
		if v.SessionIdentityMappingEnabled != nil {
			mappingEnabled = *v.SessionIdentityMappingEnabled
		}
		return x.run(`INSERT INTO upstream_credentials(id,name,kind,header_name,secret,allowed_base_urls,enabled,revision,provider_kind,quota_threshold_percent,session_identity_mapping_enabled,proxy_id,transport_kind)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,coalesce($10,95),$11,$12,$13)`, x.id, v.Name, v.Kind, v.Header, secret, string(scope), *v.Enabled, uuid.NewString(), *v.Provider, v.Threshold, mappingEnabled, proxyID, transportKind)
	}
	return x.run(`UPDATE upstream_credentials SET name=$1,header_name=$2,secret=$3,allowed_base_urls=$4,enabled=$5,proxy_id=$6,transport_kind=$7,
 session_identity_mapping_enabled=coalesce($8,session_identity_mapping_enabled),
 revision=CASE WHEN header_name IS DISTINCT FROM $2 OR secret<>$3 OR allowed_base_urls<>$4 OR enabled<>$5 OR proxy_id IS DISTINCT FROM $6
 OR ($8 IS NOT NULL AND session_identity_mapping_enabled<>$8) THEN $9 ELSE revision END,
 quota_threshold_percent=coalesce($10,quota_threshold_percent),updated_at=`+x.now+` WHERE id=$11`, v.Name, v.Header, secret, string(scope), *v.Enabled, proxyID, transportKind, v.SessionIdentityMappingEnabled, uuid.NewString(), v.Threshold, x.id)
}

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func normalizeHost(raw string) (string, error) {
	if addr, err := netip.ParseAddr(raw); err == nil && addr.Zone() == "" {
		return addr.String(), nil
	}
	raw = strings.ToLower(raw)
	dns := strings.TrimPrefix(raw, "*.")
	parts := strings.Split(dns, ".")
	if len(dns) > 253 || len(parts) == 4 && strings.Trim(dns, ".0123456789") == "" {
		return "", invalid
	}
	for _, part := range parts {
		if !label.MatchString(part) {
			return "", invalid
		}
	}
	return raw, nil
}

func (x change) proxy(b []byte) error {
	if x.action == "delete" {
		var used bool
		if err := x.row(`SELECT EXISTS(SELECT 1 FROM upstream_credentials WHERE proxy_id=$1) OR EXISTS(SELECT 1 FROM upstream_accesses WHERE proxy_id=$1) OR EXISTS(SELECT 1 FROM oauth_credentials WHERE proxy_id=$1) OR EXISTS(SELECT 1 FROM oauth_flows WHERE proxy_id=$1)`, x.id).Scan(&used); err != nil {
			return err
		}
		if used {
			return proxyInUse
		}
		return x.run(`DELETE FROM proxies WHERE id=$1`, x.id)
	}
	var v struct {
		common
		URL   string          `json:"proxy_url"`
		User  json.RawMessage `json:"username"`
		Pass  json.RawMessage `json:"password"`
		Hosts []string        `json:"no_proxy_hosts"`
	}
	v.Hosts = []string{}
	if !consolehttp.Decode(b, &v) || !v.valid() || v.Hosts == nil {
		return invalid
	}
	u, err := url.Parse(v.URL)
	if err != nil || !slices.Contains([]string{"http", "https", "socks4", "socks4a", "socks5", "socks5h"}, u.Scheme) || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawPath != "" || strings.ContainsAny(v.URL, "?#\\") {
		return invalid
	}
	if _, err = target.NormalizeBase("http://" + u.Host); err != nil || !strings.HasPrefix(v.URL, u.Scheme+"://") {
		return invalid
	}
	seen := map[string]bool{}
	for i, raw := range v.Hosts {
		host, err := normalizeHost(raw)
		if err != nil || seen[host] {
			return invalid
		}
		seen[host] = true
		v.Hosts[i] = host
	}
	var user, pass *string
	if x.action == "update" {
		var old string
		if err = x.row(`SELECT proxy_url,username,password FROM proxies WHERE id=$1`, x.id).Scan(&old, &user, &pass); err != nil {
			return err
		}
		// An endpoint change must not silently forward saved credentials to a new host.
		if old != v.URL && (user != nil && v.User == nil || pass != nil && v.Pass == nil) {
			return invalid
		}
	}
	if v.User != nil && json.Unmarshal(v.User, &user) != nil || v.Pass != nil && json.Unmarshal(v.Pass, &pass) != nil {
		return invalid
	}
	socks5 := strings.HasPrefix(u.Scheme, "socks5")
	if socks5 && (user == nil) != (pass == nil) {
		return invalid
	}
	for _, value := range []*string{user, pass} {
		if value != nil && (strings.TrimSpace(*value) == "" || strings.IndexFunc(*value, unicode.IsControl) >= 0 || strings.HasPrefix(u.Scheme, "socks4") || socks5 && len(*value) > 255) {
			return invalid
		}
	}
	hosts, _ := json.Marshal(v.Hosts)
	array := `ARRAY(SELECT jsonb_array_elements_text($5::jsonb))`
	if x.sqlite {
		array = `$5`
	}
	args := []any{v.Name, v.URL, user, pass, string(hosts), *v.Enabled, x.id}
	if x.action == "create" {
		return x.run(`INSERT INTO proxies(name,proxy_url,username,password,no_proxy_hosts,enabled,id) VALUES($1,$2,$3,$4,`+array+`,$6,$7)`, args...)
	}
	return x.run(`UPDATE proxies SET name=$1,proxy_url=$2,username=$3,password=$4,no_proxy_hosts=`+array+`,enabled=$6,updated_at=`+x.now+` WHERE id=$7`, args...)
}

func (x change) template(b []byte) error {
	var v struct {
		common
		Description *string         `json:"description"`
		Document    json.RawMessage `json:"document"`
	}
	if !consolehttp.Decode(b, &v) || !v.valid() || v.Description != nil && strings.ContainsRune(*v.Description, 0) {
		return invalid
	}
	if v.Document == nil && x.action == "update" {
		var data []byte
		if err := x.row(`SELECT document FROM config_templates WHERE id=$1`, x.id).Scan(&data); err != nil {
			return err
		}
		v.Document = data
	}
	var doc struct {
		Format string `json:"api_format"`
	}
	if json.Unmarshal(v.Document, &doc) != nil {
		return invalid
	}
	if doc.Format == "" {
		doc.Format = "open_ai_responses"
	}
	if _, err := transform.Compile(doc.Format, "", v.Document, nil); err != nil {
		return invalid
	}
	if x.action == "create" {
		return x.run(`INSERT INTO config_templates(id,name,description,document,enabled) VALUES($1,$2,$3,$4,$5)`, x.id, v.Name, v.Description, string(v.Document), *v.Enabled)
	}
	rows, err := x.tx.QueryContext(x.ctx, `SELECT operation,override_document FROM channel_capabilities WHERE config_template_id=$1 AND deleted_at IS NULL`, x.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var op string
		var override []byte
		if err = rows.Scan(&op, &override); err != nil {
			return err
		}
		if _, err = transform.CompileOperation(op, v.Document, override); err != nil || !*v.Enabled {
			return invalid
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return x.run(`UPDATE config_templates SET name=$1,description=$2,document=$3,enabled=$4,updated_at=`+x.now+` WHERE id=$5`, v.Name, v.Description, string(v.Document), *v.Enabled, x.id)
}
