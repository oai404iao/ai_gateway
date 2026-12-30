package report

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const listLogs = `SELECT
 CAST(l.id AS TEXT) AS id,l.started_at,l.completed_at,
 CAST(l.user_id AS TEXT) AS user_id,u.display_name AS user_name,
 CAST(l.api_key_id AS TEXT) AS api_key_id,l.request_source,l.client_kind,l.session_source,l.session_id,
 CAST(l.api_format AS TEXT) AS api_format,l.api_operation,l.request_protocol,l.client_model,l.reasoning_effort,l.requested_service_tier,l.service_tier,l.upstream_model,l.response_model,
 CAST(l.upstream_credential_id AS TEXT) AS upstream_credential_id,l.provider_kind,l.allow_extra_credits,
 l.expected_funding_source,l.actual_funding_source,l.credits_cost,l.credits_unit,
 CAST(l.model_rule_id AS TEXT) AS model_rule_id,
 CAST(l.channel_group_id AS TEXT) AS channel_group_id,g.label AS channel_group_name,
 CAST(l.channel_id AS TEXT) AS channel_id,c.label AS channel_name,l.outcome,l.response_status_code,l.ttft_ms,l.total_duration_ms,
 CAST(l.output_tokens_per_second AS TEXT) AS output_tokens_per_second,l.input_tokens,l.cached_input_tokens,l.cache_write_tokens,l.output_tokens,l.reasoning_tokens,
 l.upstream_outcome,l.delivery_outcome,l.usage_state,l.upstream_status_code,
 CAST(l.calculated_amount AS TEXT) AS calculated_amount,CAST(b.cost_amount AS TEXT) AS charged_amount,
 CAST(l.cost_amount AS TEXT) AS cost_amount,l.peak_pricing,l.error_code,l.error_summary,b.settled_at AS billed_at
 FROM request_logs l
 JOIN users u ON u.id=l.user_id
 LEFT JOIN request_settlements b ON b.request_id=l.id
 LEFT JOIN group_identity_registry g ON g.id=l.channel_group_id
 LEFT JOIN channel_identity_registry c ON c.id=l.channel_id WHERE TRUE`
const listAudit = `SELECT CAST(l.id AS TEXT) AS id,l.occurred_at,
 CAST(l.actor_user_id AS TEXT) AS actor_user_id,l.actor_type,l.actor_role,l.action,l.object_type,
 CAST(l.object_id AS TEXT) AS object_id,
 CAST(l.before_redacted AS TEXT) AS before_redacted,
 CAST(l.after_redacted AS TEXT) AS after_redacted,l.correlation_id,l.reason
 FROM audit_logs l WHERE TRUE`

type cursor struct{ At, ID, Scope string }

func (s service) logs(q query) (any, error) {
	limit, err := q.limit()
	if err != nil {
		return nil, err
	}
	id := q.PathValue("id")
	st := statement{text: listLogs}
	col := "started_at"
	if strings.HasSuffix(q.URL.Path, "/audit-logs") {
		col = "occurred_at"
		st.text = listAudit
		if term := strings.TrimSpace(q.Get("q")); term != "" {
			if utf8.RuneCountInString(term) > 200 {
				return nil, validation
			}
			term = strings.NewReplacer(`!`, `!!`, `%`, `!%`, `_`, `!_`).Replace(term)
			a := st.bind("%" + term + "%")
			st.text += " AND (lower(l.action) LIKE lower(" + a + ") ESCAPE '!' OR lower(l.object_type) LIKE lower(" + a + ") ESCAPE '!' OR lower(CAST(l.object_id AS TEXT)) LIKE lower(" + a + ") ESCAPE '!' OR lower(l.correlation_id) LIKE lower(" + a + ") ESCAPE '!')"
		}
	} else {

		if id != "" {
			if uuid.Validate(id) != nil {
				return nil, invalid
			}
			st.filter("l.id=", id)
		}
		for key, allowed := range map[string][]string{
			"api_format":    {"open_ai_chat_completions", "open_ai_responses", "open_ai_images", "anthropic_messages", "gemini_generate_content"},
			"api_operation": {"chat_completion", "responses", "responses-ws", "web_search", "images_generation", "images_edit", "anthropic_messages", "gemini_generate_content"},
			"outcome":       {"succeeded", "failed", "rejected", "cancelled"},
		} {
			if q.Has(key) && !slices.Contains(allowed, q.Get(key)) {
				return nil, validation
			}
		}
		if q.Has("model") && (len(q.Get("model")) > 300 || strings.TrimSpace(q.Get("model")) == "") {
			return nil, validation
		}
		for _, k := range []string{"user_id", "api_key_id", "model", "api_format", "api_operation", "outcome"} {
			if q.Has(k) {
				name := k
				if k == "model" {
					name = "client_model"
				}
				if k == "api_format" {
					st.filter("CAST(l.api_format AS TEXT)=", q.Get(k))
					continue
				}
				st.filter("l."+name+"=", q.Get(k))
			}
		}
		if q.Has("billed") {
			switch q.Get("billed") {
			case "true":
				st.text += " AND b.settled_at IS NOT NULL"
			case "false":
				st.text += " AND b.settled_at IS NULL"
			default:
				return nil, invalid
			}
		}
		after, e := q.date("started_after", time.Time{})
		if e != nil {
			return nil, e
		}
		before, e := q.date("started_before", time.Time{})
		if e != nil {
			return nil, e
		}
		if q.Has("started_after") && q.Has("started_before") && after.After(before) {
			return nil, validation
		}
		if q.Has("started_after") {
			st.filter("l.started_at>=", stamp(after))
		}
		if q.Has("started_before") {
			st.filter("l.started_at<=", stamp(before))
		}
	}
	raw := q.Get("cursor")
	has := q.Has("cursor")
	q.Del("cursor")
	q.Del("limit")
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(q.URL.Path+"/"+q.user+"?"+q.Encode())))
	if has {
		var c cursor
		if len(raw) > 512 {
			return nil, validation
		}
		b, e := base64.RawURLEncoding.DecodeString(raw)
		if e != nil || json.Unmarshal(b, &c) != nil || c.Scope != scope || uuid.Validate(c.ID) != nil {
			return nil, validation
		}
		at, e := time.Parse(time.RFC3339Nano, c.At)
		if e != nil {
			return nil, validation
		}
		st.text += " AND (l." + col + ",l.id)<(" + st.bind(stamp(at)) + "," + st.bind(c.ID) + ")"
	}
	st.text += " ORDER BY l." + col + " DESC,l.id DESC LIMIT " + st.bind(limit+1)
	rows, err := s.db.QueryContext(q.Context(), st.text, st.args...)
	if err != nil {
		return nil, err
	}
	items, err := read(rows)
	if err != nil {
		return nil, err
	}

	if id != "" {
		if len(items) == 0 {
			return nil, sql.ErrNoRows
		}
		return items[0], nil
	}
	var next any
	if len(items) > limit {
		items = items[:limit]
		r := items[limit-1]
		data, _ := json.Marshal(cursor{fmt.Sprint(r[col]), fmt.Sprint(r["id"]), scope})
		next = base64.RawURLEncoding.EncodeToString(data)
	}
	return object{"items": items, "next_cursor": next}, nil
}
