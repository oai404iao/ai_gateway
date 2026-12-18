package topologywrite

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

type group struct {
	Name    string `json:"name"`
	Enabled *bool  `json:"enabled"`
}

type access struct {
	group
	Connector string  `json:"connector_kind"`
	Base      string  `json:"base_url"`
	Proxy     *string `json:"proxy_id"`
	Connect   *int32  `json:"connect_timeout_ms"`
	Head      *int32  `json:"response_header_timeout_ms"`
	Idle      *int32  `json:"stream_idle_timeout_ms"`
}

type channel struct {
	group
	Group      string          `json:"group_id"`
	Access     string          `json:"access_id"`
	Credential json.RawMessage `json:"credential_id"`
}

type capability struct {
	Channel  string `json:"channel_id"`
	Settings struct {
		Operation   string          `json:"operation"`
		Enabled     *bool           `json:"enabled"`
		Models      []string        `json:"available_models"`
		Compression string          `json:"request_compression"`
		Test        json.RawMessage `json:"test_model"`
		Pricing     json.RawMessage `json:"test_pricing_model_id"`
		Auto        *bool           `json:"auto_disable_allowed"`
	} `json:"settings"`
	Stats      bool            `json:"status_statistics_enabled"`
	Template   *string         `json:"config_template_id"`
	Override   json.RawMessage `json:"override_document"`
	Multiplier *string         `json:"billing_multiplier"`
}

func (x *mutation) write(b []byte) error {
	switch x.table {
	case "routing_groups":
		var g group
		if !parse(b, &g) || g.Enabled == nil {
			return invalid
		}
		return x.save("name,enabled", strings.TrimSpace(g.Name), *g.Enabled)
	case "upstream_accesses":
		var a access
		if !parse(b, &a) || a.Enabled == nil || (a.Connector != "general" && a.Connector != "codex") {
			return invalid
		}
		base, err := target.NormalizeBase(a.Base)
		if err != nil {
			return invalid
		}
		a.Base = base
		if a.Proxy != nil && !x.exists(`SELECT 1 FROM proxies WHERE id=$1 AND enabled`, *a.Proxy) {
			return invalid
		}
		if x.action == "update" {
			if !x.exists(`SELECT 1 FROM upstream_accesses WHERE id=$1 AND connector_kind=$2`, x.id, a.Connector) {
				return invalid
			}
			rows, err := x.tx.QueryContext(x.ctx, `SELECT k.connector_kind,k.allowed_base_urls FROM upstream_channels ch JOIN upstream_credentials k ON k.id=ch.credential_id WHERE ch.access_id=$1 AND ch.deleted_at IS NULL`, x.id)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var kind string
				var raw []byte
				if rows.Scan(&kind, &raw) != nil || kind != a.Connector || !contains(raw, a.Base) {
					return invalid
				}
			}
			if err = rows.Err(); err != nil {
				return err
			}
		}
		return x.save("name,enabled,connector_kind,base_url,proxy_id,connect_timeout_ms,response_header_timeout_ms,stream_idle_timeout_ms,revision", strings.TrimSpace(a.Name), *a.Enabled, a.Connector, a.Base, a.Proxy, a.Connect, a.Head, a.Idle, uuid.NewString())
	case "upstream_channels":
		var c channel
		var cred *string
		if !parse(b, &c) || c.Enabled == nil || json.Unmarshal(c.Credential, &cred) != nil || !x.exists(`SELECT 1 FROM routing_groups WHERE id=$1 AND deleted_at IS NULL`, c.Group) {
			return invalid
		}
		var kind, base string
		if x.tx.QueryRowContext(x.ctx, `SELECT connector_kind,base_url FROM upstream_accesses WHERE id=$1 AND deleted_at IS NULL`, c.Access).Scan(&kind, &base) != nil {
			return invalid
		}
		if cred == nil && kind != "general" {
			return invalid
		}
		if cred != nil {
			var raw []byte
			if x.tx.QueryRowContext(x.ctx, `SELECT allowed_base_urls FROM upstream_credentials WHERE id=$1 AND connector_kind=$2 AND deleted_at IS NULL`, *cred, kind).Scan(&raw) != nil || !contains(raw, base) {
				return invalid
			}
		}
		return x.save("name,enabled,group_id,access_id,credential_id,binding_revision", strings.TrimSpace(c.Name), *c.Enabled, c.Group, c.Access, cred, uuid.NewString())
	case "model_routing_profiles":
		var v struct {
			ID string `json:"model_id"`
		}
		if !parse(b, &v) || !x.exists(`SELECT 1 FROM models WHERE id=$1 AND deleted_at IS NULL`, v.ID) {
			return invalid
		}
		return x.save("model_id", v.ID)
	case "channel_capabilities":
		return x.capability(b)
	case "model_operation_rules":
		return x.rule(b)
	}
	return invalid
}

func contains(raw []byte, s string) bool {
	var list []string
	return json.Unmarshal(raw, &list) == nil && slices.Contains(list, s)
}

var decimal = regexp.MustCompile(`^[0-9]{1,12}(\.[0-9]{1,12})?$`)

func multiplier(s *string) (string, error) {
	if s == nil {
		return "1", nil
	}
	if !decimal.MatchString(*s) {
		return "", invalid
	}
	v := strings.TrimLeft(*s, "0")
	if strings.Contains(v, ".") {
		v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
	}
	if v == "" || v[0] == '.' {
		v = "0" + v
	}
	return v, nil
}

func (x *mutation) capability(b []byte) error {
	var c capability
	if !parse(b, &c) {
		return invalid
	}
	s := c.Settings
	var test, pricing *string
	if s.Enabled == nil || s.Auto == nil || s.Models == nil || json.Unmarshal(s.Test, &test) != nil || json.Unmarshal(s.Pricing, &pricing) != nil {
		return invalid
	}
	var kind string
	if err := x.tx.QueryRowContext(x.ctx, `SELECT a.connector_kind FROM upstream_channels c JOIN upstream_accesses a ON a.id=c.access_id WHERE c.id=$1 AND c.deleted_at IS NULL AND a.deleted_at IS NULL`, c.Channel).Scan(&kind); err != nil {
		return invalid
	}
	if kind == "codex" && s.Operation == "chat_completion" {
		return invalid
	}
	seen := map[string]bool{}
	for _, m := range s.Models {
		if strings.TrimSpace(m) == "" || utf8.RuneCountInString(m) > 300 || seen[m] {
			return invalid
		}
		seen[m] = true
	}
	if x.action == "update" {
		if !x.exists(`SELECT 1 FROM channel_capabilities WHERE id=$1 AND channel_id=$2 AND operation=$3`, x.id, c.Channel, s.Operation) {
			return invalid
		}
		rows, err := x.tx.QueryContext(x.ctx, `SELECT upstream_model FROM model_capability_candidates WHERE capability_id=$1`, x.id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m string
			if rows.Scan(&m) != nil || !seen[m] {
				return invalid
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
	}
	var tpl []byte
	if c.Template != nil && x.tx.QueryRowContext(x.ctx, `SELECT document FROM config_templates WHERE id=$1 AND enabled`, *c.Template).Scan(&tpl) != nil {
		return invalid
	}
	format := "open_ai_responses"
	if s.Operation == "chat_completion" {
		format = "open_ai_chat_completions"
	} else if strings.HasPrefix(s.Operation, "images_") {
		format = "open_ai_images"
	}
	if len(c.Override) == 0 {
		c.Override = []byte("{}")
	}
	if _, err := transform.Compile(format, s.Operation, tpl, c.Override); err != nil {
		return err
	}
	mult, err := multiplier(c.Multiplier)
	if err != nil {
		return err
	}
	models, _ := json.Marshal(s.Models)
	return x.save("channel_id,operation,enabled,available_models,request_compression,test_model,test_pricing_model_id,auto_disable_allowed,status_statistics_enabled,config_template_id,override_document,billing_multiplier,revision", c.Channel, s.Operation, *s.Enabled, string(models), s.Compression, test, pricing, *s.Auto, c.Stats, c.Template, string(c.Override), mult, uuid.NewString())
}
