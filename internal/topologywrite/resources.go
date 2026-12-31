package topologywrite

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

type group struct {
	Name    string `json:"name"`
	Enabled *bool  `json:"enabled"`
}

type access struct {
	group
	LegacyProxy     *string         `json:"proxy_id"`
	LegacyTransport json.RawMessage `json:"transport_kind"`
	Provider        string          `json:"provider_kind"`
	Base            string          `json:"base_url"`
	Connect         *int32          `json:"connect_timeout_ms"`
	Head            *int32          `json:"response_header_timeout_ms"`
	Idle            *int32          `json:"stream_idle_timeout_ms"`
}

type channel struct {
	group
	Group                string          `json:"group_id"`
	Access               string          `json:"access_id"`
	Credential           json.RawMessage `json:"credential_id"`
	AllowExtraCredits    *bool           `json:"allow_extra_credits"`
	AllowedClients       json.RawMessage `json:"allowed_clients"`
	LockSession          *bool           `json:"lock_session"`
	FilterClientMetadata *bool           `json:"filter_client_metadata"`
	SessionHeader        json.RawMessage `json:"upstream_session_header"`
	UpstreamUserAgent    *string         `json:"upstream_user_agent"`
}

type capability struct {
	Channel  string `json:"channel_id"`
	Settings struct {
		Operation             string          `json:"operation"`
		Enabled               *bool           `json:"enabled"`
		Models                []string        `json:"available_models"`
		Compression           string          `json:"request_compression"`
		ResponsesContinuation json.RawMessage `json:"responses_continuation"`
		Test                  json.RawMessage `json:"test_model"`
		Pricing               json.RawMessage `json:"test_pricing_model_id"`
		Auto                  *bool           `json:"auto_disable_allowed"`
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
		if !consolehttp.Decode(b, &g) || g.Enabled == nil {
			return invalid
		}
		return x.save("name,enabled", strings.TrimSpace(g.Name), *g.Enabled)
	case "upstream_accesses":
		var a access
		// Older Consoles send proxy_id:null and the default transport. Never
		// silently discard a credential-level override.
		if !consolehttp.Decode(b, &a) || a.LegacyProxy != nil || a.Enabled == nil {
			return invalid
		}
		if a.LegacyTransport != nil {
			cfg, err := routing.LoadPolicy(x.ctx, x.tx)
			if err != nil {
				return err
			}
			var kind string
			if json.Unmarshal(a.LegacyTransport, &kind) != nil || kind != cfg.Upstream.DefaultTransport {
				return invalid
			}
		}
		if _, ok := builtin.From(x.ctx).Lookup(a.Provider); !ok {
			return invalid
		}
		base, err := target.NormalizeBase(a.Base)
		if err != nil {
			return invalid
		}
		a.Base = base
		if x.action == "update" {
			var provider string
			if err := x.tx.QueryRowContext(x.ctx, `SELECT provider_kind FROM upstream_accesses WHERE id=$1`, x.id).Scan(&provider); err != nil {
				return err
			}
			if provider != a.Provider {
				return invalid
			}
			rows, err := x.tx.QueryContext(x.ctx, `SELECT k.provider_kind,k.allowed_base_urls FROM upstream_channels ch JOIN upstream_credentials k ON k.id=ch.credential_id WHERE ch.access_id=$1 AND ch.deleted_at IS NULL`, x.id)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var kind string
				var raw []byte
				if err := rows.Scan(&kind, &raw); err != nil {
					return err
				}
				if kind != a.Provider || !contains(raw, a.Base) {
					return invalid
				}
			}
			if err = rows.Err(); err != nil {
				return err
			}
		}
		return x.save("name,enabled,provider_kind,base_url,connect_timeout_ms,response_header_timeout_ms,stream_idle_timeout_ms,revision", strings.TrimSpace(a.Name), *a.Enabled, a.Provider, a.Base, a.Connect, a.Head, a.Idle, uuid.NewString())
	case "upstream_channels":
		c := channel{AllowExtraCredits: new(bool)}
		if x.action == "create" {
			c.AllowedClients = json.RawMessage(`[]`)
			c.LockSession = new(bool)
			c.FilterClientMetadata = new(bool)
			c.SessionHeader = json.RawMessage(`null`)
			c.UpstreamUserAgent = new(string)
		}
		if !consolehttp.Decode(b, &c) || c.AllowExtraCredits == nil || c.Enabled == nil || c.LockSession == nil || c.FilterClientMetadata == nil || c.UpstreamUserAgent == nil {
			return invalid
		}
		ua := strings.Trim(*c.UpstreamUserAgent, " \t")
		if len(ua) > 1024 || strings.IndexFunc(ua, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
			return invalid
		}
		var cred, header *string
		if json.Unmarshal(c.Credential, &cred) != nil || !consolehttp.ValidID(c.Group) || !consolehttp.ValidID(c.Access) || cred != nil && !consolehttp.ValidID(*cred) {
			return invalid
		}
		clients, err := clientinfo.ParseSet(c.AllowedClients)
		if err != nil || json.Unmarshal(c.SessionHeader, &header) != nil || header != nil && !target.ValidSessionHeader(*header) {
			return invalid
		}
		if err := x.require(`SELECT 1 FROM routing_groups WHERE id=$1 AND deleted_at IS NULL`, c.Group); err != nil {
			return err
		}
		var kind, base string
		if err := x.tx.QueryRowContext(x.ctx, `SELECT provider_kind,base_url FROM upstream_accesses WHERE id=$1 AND deleted_at IS NULL`, c.Access).Scan(&kind, &base); err != nil {
			return reference(err)
		}
		p, ok := builtin.From(x.ctx).Lookup(kind)
		if !ok {
			return invalid
		}
		var authKind string
		if cred != nil {
			var raw []byte
			if err := x.tx.QueryRowContext(x.ctx, `SELECT kind,allowed_base_urls FROM upstream_credentials WHERE id=$1 AND provider_kind=$2 AND deleted_at IS NULL`, *cred, kind).Scan(&authKind, &raw); err != nil {
				return reference(err)
			}
			if !contains(raw, base) {
				return invalid
			}
		}
		ops := p.Descriptor().Operations
		allowed := false
		for _, spec := range ops {
			allowed = allowed || spec.Allows(authKind)
		}
		if !allowed {
			return invalid
		}
		if x.action == "update" {
			rows, err := x.tx.QueryContext(x.ctx, `SELECT operation FROM channel_capabilities WHERE channel_id=$1 AND deleted_at IS NULL`, x.id)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var op string
				if err := rows.Scan(&op); err != nil {
					return err
				}
				if spec, ok := ops[op]; !ok || !spec.Allows(authKind) {
					return invalid
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		raw, err := clients.MarshalJSON()
		if err != nil {
			return err
		}
		return x.save("name,enabled,group_id,access_id,credential_id,allow_extra_credits,allowed_clients,lock_session,filter_client_metadata,upstream_session_header,upstream_user_agent,binding_revision",
			strings.TrimSpace(c.Name), *c.Enabled, c.Group, c.Access, cred, *c.AllowExtraCredits, string(raw), *c.LockSession, *c.FilterClientMetadata, header, ua, uuid.NewString())
	case "model_routing_profiles":
		var v struct {
			ID string `json:"model_id"`
		}
		if !consolehttp.Decode(b, &v) {
			return invalid
		}
		if err := x.requireModel(v.ID); err != nil {
			return err
		}
		return x.save("model_id", v.ID)
	case "channel_capabilities":
		return x.capability(b)
	case "model_operation_rules":
		return x.rule(b)
	}
	return invalid
}

func (x *mutation) requireModel(id string) error {
	if !consolehttp.ValidID(id) {
		return invalid
	}
	return x.require(`SELECT 1 FROM models WHERE id=$1 AND deleted_at IS NULL`, id)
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
	if !consolehttp.Decode(b, &c) {
		return invalid
	}
	s := c.Settings
	var test, pricing *string
	if s.Enabled == nil || s.Auto == nil || s.Models == nil || json.Unmarshal(s.Test, &test) != nil || json.Unmarshal(s.Pricing, &pricing) != nil {
		return invalid
	}
	if !consolehttp.ValidID(c.Channel) {
		return invalid
	}
	if pricing != nil {
		if err := x.requireModel(*pricing); err != nil {
			return err
		}
	}
	canContinue, err := checkTarget(x.ctx, x.tx, c.Channel, s.Operation)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, m := range s.Models {
		if strings.TrimSpace(m) == "" || utf8.RuneCountInString(m) > 300 || seen[m] {
			return invalid
		}
		seen[m] = true
	}
	mode := "off"
	if x.action == "update" {
		if err := x.tx.QueryRowContext(x.ctx, `SELECT responses_continuation FROM channel_capabilities WHERE id=$1 AND channel_id=$2 AND operation=$3`, x.id, c.Channel, s.Operation).Scan(&mode); err != nil {
			return reference(err)
		}
		rows, err := x.tx.QueryContext(x.ctx, `SELECT upstream_model FROM model_capability_candidates WHERE capability_id=$1`, x.id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m string
			if err := rows.Scan(&m); err != nil {
				return err
			}
			if !seen[m] {
				return invalid
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
	}
	if s.ResponsesContinuation != nil {
		var next string
		if json.Unmarshal(s.ResponsesContinuation, &next) != nil {
			return invalid
		}
		switch next {
		case "off":
		case "observe", "auto":
			if next != mode && !canContinue {
				return invalid
			}
		default:
			return invalid
		}
		mode = next
	}
	var tpl []byte
	if c.Template != nil {
		if !consolehttp.ValidID(*c.Template) {
			return invalid
		}
		if err := x.tx.QueryRowContext(x.ctx, `SELECT document FROM config_templates WHERE id=$1 AND enabled`, *c.Template).Scan(&tpl); err != nil {
			return reference(err)
		}
	}
	if len(c.Override) == 0 {
		c.Override = []byte("{}")
	}
	if _, err := transform.CompileOperation(s.Operation, tpl, c.Override); err != nil {
		return invalid
	}
	mult, err := multiplier(c.Multiplier)
	if err != nil {
		return err
	}
	models, _ := json.Marshal(s.Models)
	return x.save("channel_id,operation,enabled,available_models,request_compression,responses_continuation,test_model,test_pricing_model_id,auto_disable_allowed,status_statistics_enabled,config_template_id,override_document,billing_multiplier,revision", c.Channel, s.Operation, *s.Enabled, string(models), s.Compression, mode, test, pricing, *s.Auto, c.Stats, c.Template, string(c.Override), mult, uuid.NewString())
}

func (x *mutation) allow(channel, operation string) error {
	_, err := checkTarget(x.ctx, x.tx, channel, operation)
	return err
}

func Allows(ctx context.Context, tx *sql.Tx, channel, operation string) (bool, error) {
	_, err := checkTarget(ctx, tx, channel, operation)
	if err == invalid {
		return false, nil
	}
	return err == nil, err
}

func checkTarget(ctx context.Context, tx *sql.Tx, channel, operation string) (canContinue bool, err error) {
	var kind, authKind string
	err = tx.QueryRowContext(ctx, `SELECT a.provider_kind,CASE WHEN c.credential_id IS NULL THEN '' ELSE k.kind END FROM upstream_channels c JOIN upstream_accesses a ON a.id=c.access_id LEFT JOIN upstream_credentials k ON k.id=c.credential_id AND k.provider_kind=a.provider_kind AND k.deleted_at IS NULL WHERE c.id=$1 AND c.deleted_at IS NULL AND a.deleted_at IS NULL`, channel).Scan(&kind, &authKind)
	if err != nil {
		return false, reference(err)
	}
	if spec, ok := builtin.From(ctx).Operation(kind, operation); !ok || !spec.Allows(authKind) {
		return false, invalid
	}
	return routing.SupportsContinuation(kind, authKind, operation), nil
}
