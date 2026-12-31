package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

type object = map[string]any

type snapshot struct {
	ctx    context.Context
	tx     *sql.Tx
	sqlite bool
}

func (s snapshot) query(q string, args ...any) ([]object, error) {
	rows, err := s.tx.QueryContext(s.ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := make([]any, len(columns))
	dest := make([]any, len(columns))
	for i := range values {
		dest[i] = &values[i]
	}
	out := []object{}
	for rows.Next() {
		if err = rows.Scan(dest...); err != nil {
			return nil, err
		}
		item := object{}
		for i, key := range columns {
			v := values[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			if stamp, ok := v.(time.Time); ok {
				v = stamp.UTC().Format(consolehttp.Micros)
			}
			switch key {
			case "allow_extra_credits", "lock_session", "filter_client_metadata", "session_identity_mapping_enabled", "enabled", "model_enabled", "has_routing_profile", "auto_disabled", "auto_disable_allowed", "status_statistics_enabled", "credential_configured", "provider_managed":
				if n, ok := v.(int64); ok {
					v = n != 0
				}
			case "allowed_clients":
				text, _ := v.(string)
				clients, err := clientinfo.ParseSet([]byte(text))
				if err != nil {
					return nil, err
				}
				v = clients.List()
			case "available_models", "override_document", "allowed_base_urls", "no_proxy_hosts", "document", "channel_ids":
				text, ok := v.(string)
				if !ok {
					return nil, errors.New("invalid topology JSON")
				}
				d := json.NewDecoder(strings.NewReader(text))
				d.UseNumber()
				if err = d.Decode(&v); err != nil {
					return nil, err
				}
				if key == "allowed_base_urls" {
					list, ok := v.([]any)
					if !ok {
						return nil, errors.New("invalid URL list")
					}
					for i, raw := range list {
						list[i] = safeURL(raw)
					}
				} else if key == "document" || key == "override_document" {
					redact(v)
				}
			case "proxy_url", "base_url":
				v = safeURL(v)
			}
			item[key] = v
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func safeURL(raw any) string {
	str, _ := raw.(string)
	u, err := url.Parse(str)
	if err != nil || u.Host == "" {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String()
}

func sensitive(key string) bool {
	key = strings.ToLower(strings.ReplaceAll(key, "_", "-"))
	for _, word := range []string{"authorization", "cookie", "api-key", "apikey", "password", "secret", "access-token", "refresh-token", "id-token"} {
		if strings.Contains(key, word) {
			return true
		}
	}
	return strings.HasSuffix(key, "token")
}

func redact(v any) {
	switch x := v.(type) {
	case []any:
		for _, val := range x {
			redact(val)
		}
	case object:
		path, _ := x["path"].(string)
		for k, val := range x {
			if sensitive(k) || (k == "value" && sensitive(path)) {
				x[k] = "[redacted]"
			} else {
				redact(val)
			}
		}
	}
}

func (s snapshot) array(column string) string {
	if s.sqlite {
		return column
	}
	return "CAST(to_json(" + column + ") AS text) AS " + column
}

func (s snapshot) list(resource, id string) ([]object, error) {
	var q string
	switch resource {
	case groups:
		q = `SELECT id,name,enabled,created_at,updated_at,deleted_at FROM routing_groups WHERE deleted_at IS NULL`
	case accesses:
		q = `SELECT id,name,provider_kind,base_url,connect_timeout_ms,response_header_timeout_ms,stream_idle_timeout_ms,enabled,revision,created_at,updated_at,deleted_at FROM upstream_accesses WHERE deleted_at IS NULL`
	case channels:
		q = `SELECT c.id,c.group_id,c.access_id,c.credential_id,c.name,c.enabled,c.allow_extra_credits,c.allowed_clients,c.lock_session,c.filter_client_metadata,c.upstream_session_header,c.upstream_user_agent,coalesce(u.session_identity_mapping_enabled,false) AS session_identity_mapping_enabled,c.binding_revision,c.created_at,c.updated_at,c.deleted_at FROM upstream_channels c LEFT JOIN upstream_credentials u ON u.id=c.credential_id AND u.deleted_at IS NULL WHERE c.deleted_at IS NULL`
		if id != "" {
			return s.query(q+" AND c.id=$1", id)
		}
		return s.query(q + " ORDER BY c.id")
	case capabilities:
		return s.capabilities(id, "")
	case profiles:
		q = `SELECT p.id,p.model_id,m.source_model_id AS client_model,m.display_name AS model_display_name,m.enabled AS model_enabled,p.created_at,p.updated_at FROM model_routing_profiles p JOIN models m ON p.model_id=m.id WHERE m.deleted_at IS NULL`
		if id != "" {
			return s.query(q+" AND p.id=$1", id)
		}
		return s.query(q + " ORDER BY m.source_model_id,p.id")
	case rules:
		return s.rules(id)
	case credentials:
		ids := `(SELECT COALESCE(json_agg(c.id ORDER BY c.id),'[]') FROM upstream_channels c WHERE c.deleted_at IS NULL AND c.credential_id=u.id)`
		if s.sqlite {
			ids = `(SELECT json_group_array(c.id ORDER BY c.id) FROM upstream_channels c WHERE c.deleted_at IS NULL AND c.credential_id=u.id)`
		}
		q = `SELECT id,name,provider_kind,kind,header_name,allowed_base_urls,proxy_id,transport_kind,enabled,quota_threshold_percent,session_identity_mapping_enabled,kind='oauth' AS provider_managed,` + ids + ` AS channel_ids,created_at,updated_at`
		if id != "" {
			q += `,NULL AS secret`
		}
		q += ` FROM upstream_credentials u WHERE deleted_at IS NULL`
	case proxies:
		q = `SELECT id,name,proxy_url,` + s.array("no_proxy_hosts") + `,enabled,(username IS NOT NULL OR password IS NOT NULL) AS credential_configured,created_at,updated_at FROM proxies WHERE TRUE`
	case templates:
		q = `SELECT id,name,description,document->>'api_format' AS api_format,enabled,created_at,updated_at`
		if id != "" {
			q += `,document`
		}
		q += ` FROM config_templates WHERE TRUE`
	default:
		return nil, sql.ErrNoRows
	}
	if id != "" {
		return s.query(q+" AND id=$1", id)
	}
	return s.query(q + " ORDER BY id")
}

func (s snapshot) capabilities(id, channel string) ([]object, error) {
	q := `SELECT id,channel_id,operation,enabled,` + s.array("available_models") + `,request_compression,responses_continuation,test_model,test_pricing_model_id,auto_disable_allowed,auto_disabled,auto_disable_reason,auto_disable_at,status_statistics_enabled,config_template_id,override_document,CAST(billing_multiplier AS text) AS billing_multiplier,revision,created_at,updated_at,deleted_at FROM channel_capabilities WHERE deleted_at IS NULL`
	var args []any
	if id != "" {
		q += " AND id=$1"
		args = append(args, id)
	} else if channel != "" {
		q += " AND channel_id=$1"
		args = append(args, channel)
	}
	rows, err := s.query(q+" ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		settings := object{}
		for _, k := range []string{"operation", "enabled", "available_models", "request_compression", "responses_continuation", "test_model", "test_pricing_model_id", "auto_disable_allowed"} {
			settings[k] = r[k]
			delete(r, k)
		}
		r["settings"] = settings
	}
	return rows, nil
}

func (s snapshot) rules(id string) ([]object, error) {
	q := `SELECT r.id,r.model_routing_profile_id,r.operation,r.enabled,r.created_at,r.updated_at,t.id AS tier_id,t.priority,t.strategy,c.capability_id,c.target_operation,c.upstream_model,c.weight FROM model_operation_rules r LEFT JOIN model_capability_tiers t ON t.rule_id=r.id LEFT JOIN model_capability_candidates c ON c.tier_id=t.id`
	var args []any
	if id != "" {
		q += " WHERE r.id=$1"
		args = append(args, id)
	}
	rows, err := s.query(q+" ORDER BY r.id,t.priority,t.id,c.capability_id,c.upstream_model", args...)
	if err != nil {
		return nil, err
	}
	out := []object{}
	var rule, tier object
	var lastTier any
	for _, r := range rows {
		if rule == nil || r["id"] != rule["id"] {
			rule = object{"routing_tiers": []object{}}
			for _, k := range []string{"id", "model_routing_profile_id", "operation", "enabled", "created_at", "updated_at"} {
				rule[k] = r[k]
			}
			out = append(out, rule)
			lastTier = nil
		}
		if r["tier_id"] == nil {
			continue
		}
		if r["tier_id"] != lastTier {
			tier = object{"priority": r["priority"], "selection_strategy": r["strategy"], "candidates": []object{}}
			rule["routing_tiers"] = append(rule["routing_tiers"].([]object), tier)
			lastTier = r["tier_id"]
		}
		if r["capability_id"] != nil {
			tier["candidates"] = append(tier["candidates"].([]object), object{"capability_id": r["capability_id"], "target_operation": r["target_operation"], "upstream_model": r["upstream_model"], "weight": r["weight"]})
		}
	}
	return out, nil
}
