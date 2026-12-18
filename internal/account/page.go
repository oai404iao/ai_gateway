package account

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
)

type cursor struct {
	Timestamp time.Time `json:"ts"`
	ID        string    `json:"id"`
	Filter    uint64    `json:"f"`
}

type page struct {
	where  string
	args   []any
	limit  int
	token  string
	filter uint64
}

func newPage(r *http.Request, owner string, fields ...string) (*page, url.Values, error) {
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, nil, badQuery
	}
	for k, values := range params {
		if len(values) != 1 || !utf8.ValidString(values[0]) || strings.ContainsRune(values[0], 0) || k != "limit" && k != "cursor" && !slices.Contains(fields, k) {
			return nil, nil, badQuery
		}
	}
	limit := int64(50)
	if params.Has("limit") {
		limit, err = strconv.ParseInt(params.Get("limit"), 10, 64)
		if err != nil {
			return nil, nil, badQuery
		}
	}
	token := params.Get("cursor")
	if params.Has("cursor") && token == "" {
		return nil, nil, invalid
	}
	params.Del("cursor")
	params.Del("limit")
	h := sha256.Sum256([]byte(r.URL.Path + "\x00" + owner + "\x00" + params.Encode()))
	return &page{args: []any{owner}, limit: int(max(1, min(limit, 100))), token: token, filter: binary.BigEndian.Uint64(h[:8])}, params, nil
}

func (p *page) bind(value any) string {
	p.args = append(p.args, value)
	return "$" + strconv.Itoa(len(p.args))
}

func (a account) list(r *http.Request, p *page, columns, ts string, total bool) (any, error) {
	result := object{"next_cursor": nil}
	if total {
		var n int64
		if err := a.db.QueryRowContext(r.Context(), `SELECT count(*) `+p.where, p.args...).Scan(&n); err != nil {
			return nil, err
		}
		result["total"] = n
	}
	if p.token != "" {
		if len(p.token) > 512 || !strings.HasPrefix(p.token, "v1.") {
			return nil, invalid
		}
		buf, err := base64.RawURLEncoding.DecodeString(p.token[3:])
		var c cursor
		if err != nil || json.Unmarshal(buf, &c) != nil || c.Filter != p.filter || c.Timestamp.IsZero() || len(c.ID) != 36 || uuid.Validate(c.ID) != nil || c.Timestamp.Nanosecond()%1000 != 0 {
			return nil, invalid
		}
		p.where += ` AND (x.` + ts + `,x.id)<(` + p.bind(a.stamp(c.Timestamp)) + `,` + p.bind(c.ID) + `)`
	}
	query := `SELECT ` + columns + ` ` + p.where + ` ORDER BY x.` + ts + ` DESC,x.id DESC LIMIT ` + p.bind(p.limit+1)
	rows, err := a.selectRows(r.Context(), query, p.args...)
	if err != nil {
		return nil, err
	}
	if len(rows) > p.limit {
		rows = rows[:p.limit]
		last := rows[len(rows)-1]
		raw, ok := last[ts].(string)
		id, validID := last["id"].(string)
		if !ok || !validID {
			return nil, errors.New("invalid page position")
		}
		stamp, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return nil, err
		}
		buf, err := json.Marshal(cursor{stamp, id, p.filter})
		if err != nil {
			return nil, err
		}
		result["next_cursor"] = "v1." + base64.RawURLEncoding.EncodeToString(buf)
	}
	result["items"] = rows
	return result, nil
}

func (a account) keys(r *http.Request, user auth.Principal) (any, error) {
	arrays := `array_to_json(permissions)::text AS permissions,array_to_json(allowed_group_ids)::text AS allowed_group_ids,array_to_json(allowed_channel_ids)::text AS allowed_channel_ids`
	if a.sqlite {
		arrays = `permissions,allowed_group_ids,allowed_channel_ids`
	}
	columns := `id,name,secret_value AS secret,status,expires_at,` + arrays + `,requests_per_minute,max_concurrent_requests,CAST(quota_limit_amount AS TEXT) AS quota_limit_amount,CAST(quota_used_amount AS TEXT) AS quota_used_amount,created_at,updated_at`
	const where = `FROM api_keys x WHERE x.user_id=$1 AND NOT x.is_system AND x.deleted_at IS NULL`
	if id := r.PathValue("id"); id != "" {
		return a.detail(r.Context(), `SELECT `+columns+` `+where+` AND x.id=$2`, user.UserID, id)
	}
	p, q, err := newPage(r, user.UserID, "q", "status")
	if err != nil {
		return nil, err
	}
	p.where = where
	if q.Has("status") {
		v := q.Get("status")
		if v != "active" && v != "revoked" && v != "disabled" {
			return nil, invalid
		}
		p.where += " AND x.status=" + p.bind(v)
	}
	if utf8.RuneCountInString(q.Get("q")) > 200 {
		return nil, invalid
	}
	if term := strings.TrimSpace(q.Get("q")); term != "" {
		if a.sqlite {
			p.where += ` AND instr(ag_lower(name),ag_lower(` + p.bind(term) + `))>0`
		} else {
			p.where += ` AND strpos(lower(name),lower(` + p.bind(term) + `))>0`
		}
	}
	return a.list(r, p, columns, "created_at", true)
}

func (a account) logs(r *http.Request, user auth.Principal) (any, error) {
	const columns = `x.id,x.started_at,x.completed_at,x.user_id,NULL AS user_name,x.api_key_id,
        x.request_source,CAST(x.api_format AS TEXT) AS api_format,x.api_operation,x.request_protocol,
        x.client_model,x.reasoning_effort,x.requested_service_tier,x.service_tier,x.upstream_model,
        x.response_model,x.model_rule_id,x.channel_group_id,g.label AS channel_group_name,
        NULL AS channel_id,NULL AS channel_name,x.outcome,x.response_status_code,x.ttft_ms,x.total_duration_ms,
        CAST(x.output_tokens_per_second AS TEXT) AS output_tokens_per_second,
        x.input_tokens,x.cached_input_tokens,x.cache_write_tokens,x.output_tokens,x.reasoning_tokens,
        CAST(x.cost_amount AS TEXT) AS cost_amount,x.peak_pricing,x.error_code,x.error_summary,
        receipt.settled_at AS billed_at`
	const where = `FROM request_logs x
        LEFT JOIN group_identity_registry g ON g.id=x.channel_group_id
        LEFT JOIN request_settlements receipt ON receipt.request_id=x.id WHERE x.user_id=$1`
	if id := r.PathValue("id"); id != "" {
		return a.detail(r.Context(), `SELECT `+columns+` `+where+` AND x.id=$2`, user.UserID, id)
	}
	p, q, err := newPage(r, user.UserID, "api_key_id", "model", "api_format", "api_operation", "outcome", "started_after", "started_before", "billed")
	if err != nil {
		return nil, err
	}
	p.where = where
	if q.Has("api_key_id") {
		id, err := uuid.Parse(q.Get("api_key_id"))
		if err != nil {
			return nil, badQuery
		}
		p.where += ` AND x.api_key_id=` + p.bind(id.String())
	}
	if q.Has("model") {
		m := q.Get("model")
		if strings.TrimSpace(m) == "" || len(m) > 300 {
			return nil, invalid
		}
		p.where += ` AND x.client_model=` + p.bind(m)
	}
	for name, valid := range map[string][]string{
		"api_format":    {"open_ai_chat_completions", "open_ai_responses", "open_ai_images"},
		"api_operation": {"chat_completion", "responses", "responses-ws", "web_search", "images_generation", "images_edit"},
		"outcome":       {"succeeded", "failed", "rejected", "cancelled"},
	} {
		if q.Has(name) {
			v := q.Get(name)
			if !slices.Contains(valid, v) {
				return nil, invalid
			}
			p.where += ` AND x.` + name + `=` + p.bind(v)
		}
	}
	var after time.Time
	for _, key := range []string{"started_after", "started_before"} {
		if q.Has(key) {
			t, err := time.Parse(time.RFC3339Nano, q.Get(key))
			if err != nil {
				return nil, badQuery
			}
			if key == "started_after" {
				after = t
				p.where += ` AND x.started_at>=` + p.bind(a.stamp(t))
			} else {
				if q.Has("started_after") && after.After(t) {
					return nil, invalid
				}
				p.where += ` AND x.started_at<=` + p.bind(a.stamp(t))
			}
		}
	}
	if q.Has("billed") {
		switch q.Get("billed") {
		case "true":
			p.where += ` AND receipt.settled_at IS NOT NULL`
		case "false":
			p.where += ` AND receipt.settled_at IS NULL`
		default:
			return nil, badQuery
		}
	}
	return a.list(r, p, columns, "started_at", false)
}
