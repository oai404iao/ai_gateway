package identity

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

type query struct {
	columns, from, order, alias string
	args                        []any
}

func (q *query) bind(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

func (s server) resource(name string) query {
	array := func(c string) string {
		if s.sqlite {
			return c
		}
		return `CAST(to_json(` + c + `) AS text) AS ` + strings.TrimPrefix(c, "k.")
	}
	switch name {
	case "users":
		return query{alias: "u", columns: `u.id,u.email,u.display_name,u.role,u.status,
 (u.password_hash IS NULL AND u.email IS NOT NULL AND u.status IN ('invited','suspended','disabled')) AS can_reissue_invitation,
 u.password_change_required,u.temporary_password_expires_at,u.user_group_id,u.default_api_key_policy_id,
 COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) AS effective_api_key_policy_id,
 CAST(u.balance_amount AS text) AS balance_amount,u.created_at,u.updated_at`, from: ` FROM users u JOIN user_groups g ON u.user_group_id=g.id WHERE NOT u.is_system AND u.deleted_at IS NULL AND g.deleted_at IS NULL`}
	case "api-keys":
		return query{alias: "k", columns: `k.id,k.user_id,u.status AS user_status,k.name,k.secret_value AS secret,k.status,k.expires_at,
 ` + array("k.allowed_group_ids") + "," + array("k.allowed_channel_ids") + `,
 k.requests_per_minute,k.max_concurrent_requests,CAST(k.quota_limit_amount AS text) AS quota_limit_amount,
 CAST(k.quota_used_amount AS text) AS quota_used_amount,k.created_at,k.updated_at`, from: ` FROM api_keys k JOIN users u ON u.id=k.user_id WHERE NOT k.is_system AND NOT u.is_system AND k.deleted_at IS NULL AND u.deleted_at IS NULL`}
	case "user-groups":
		visible := `CAST(to_json(ARRAY(SELECT channel_group_id FROM user_group_quota_visibility WHERE user_group_id=g.id ORDER BY channel_group_id)) AS text)`
		if s.sqlite {
			visible = `(SELECT json_group_array(channel_group_id ORDER BY channel_group_id) FROM user_group_quota_visibility WHERE user_group_id=g.id)`
		}
		return query{alias: "g", columns: `g.id,g.name,g.description,g.default_api_key_policy_id,` + visible + ` AS visible_codex_quota_group_ids,g.system_role,
 (SELECT count(*) FROM users u WHERE u.user_group_id=g.id AND u.deleted_at IS NULL AND NOT u.is_system) AS member_count,g.created_at,g.updated_at`, from: ` FROM user_groups g WHERE g.deleted_at IS NULL`, order: "g.system_role NULLS LAST,g.name,g.id"}
	default:
		return query{alias: "p", columns: `id,name,` + array("allowed_group_ids") + `,` + array("allowed_channel_ids") + `,enabled,created_at,updated_at`, from: ` FROM api_key_policies p WHERE TRUE`, order: "p.id"}
	}
}

type position struct{ Filter, Time, ID string }

func (q *query) filter(v url.Values, sqlite bool) error {
	for key, values := range v {
		if len(values) != 1 {
			return invalid
		}
		x := values[0]
		var column string
		switch key {
		case "limit", "cursor":
			continue
		case "q":
			x = strings.TrimSpace(x)
			if utf8.RuneCountInString(x) > 200 || strings.ContainsRune(x, 0) || !utf8.ValidString(x) {
				return invalid
			}
			if x == "" {
				continue
			}
			lower := "lower"
			if sqlite {
				lower = "ag_lower"
			}
			p := q.bind("%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(x)) + "%")
			cols := []string{"u.display_name", "u.email"}
			if q.alias == "k" {
				cols = append(cols, "k.name")
			}
			var parts []string
			for _, c := range cols {
				parts = append(parts, lower+"(COALESCE("+c+",'')) LIKE "+p+" ESCAPE '!'")
			}
			q.from += " AND (" + strings.Join(parts, " OR ") + ")"
			continue
		case "user_group_id":
			if q.alias != "u" || !consolehttp.ValidID(x) {
				return invalid
			}
			column = "u.user_group_id"
		case "user_id":
			if q.alias != "k" || !consolehttp.ValidID(x) {
				return invalid
			}
			column = "k.user_id"
		case "role":
			if q.alias != "u" || x != "admin" && x != "user" {
				return invalid
			}
			column = "u.role"
		case "status":
			allowed := []string{"active", "disabled", "revoked"}
			if q.alias == "u" {
				allowed = []string{"invited", "active", "suspended", "disabled"}
			}
			if !slices.Contains(allowed, x) {
				return invalid
			}
			column = q.alias + ".status"
		default:
			return invalid
		}
		q.from += " AND " + column + "=" + q.bind(x)
	}
	return nil
}

func (s server) read(w http.ResponseWriter, r *http.Request, name string) error {
	q := s.resource(name)
	id := r.PathValue("id")
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return invalid
	}
	paged := q.order == "" && id == ""
	limit := 50
	var total int64
	var digest string
	if id != "" {
		if !consolehttp.ValidID(id) {
			return invalid
		}
		q.from += " AND " + q.alias + ".id=" + q.bind(id)
	}
	if paged {
		if err = q.filter(v, s.sqlite); err != nil {
			return err
		}
		if v.Has("limit") {
			limit, err = strconv.Atoi(v.Get("limit"))
			if err != nil || limit < 1 || limit > 100 {
				return invalid
			}
		}
		if err = s.db.QueryRowContext(r.Context(), "SELECT count(*)"+q.from, q.args...).Scan(&total); err != nil {
			return err
		}
		token := v.Get("cursor")
		cursor := v.Has("cursor")
		v.Del("cursor")
		v.Del("limit")
		digest = fmt.Sprintf("%x", sha256.Sum256([]byte(name+"?"+v.Encode())))
		if cursor {
			if len(token) > 512 {
				return invalid
			}
			var pos position
			raw, err := base64.RawURLEncoding.DecodeString(token)
			if err != nil || json.Unmarshal(raw, &pos) != nil || pos.Filter != digest || !consolehttp.ValidID(pos.ID) {
				return invalid
			}
			t, err := time.Parse(time.RFC3339Nano, pos.Time)
			if err != nil {
				return invalid
			}
			q.from += " AND (" + q.alias + ".created_at," + q.alias + ".id)<(" + q.bind(s.timestamp(t)) + "," + q.bind(pos.ID) + ")"
		}
		q.order = q.alias + ".created_at DESC," + q.alias + ".id DESC LIMIT " + q.bind(limit+1)
	}
	stmt := "SELECT " + q.columns + q.from
	if q.order != "" {
		stmt += " ORDER BY " + q.order
	}
	rows, err := s.db.QueryContext(r.Context(), stmt, q.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	items := make([]map[string]any, 0)
	for rows.Next() {
		item, err := scan(rows, cols)
		if err != nil {
			return err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var result any = items
	if id != "" {
		if len(items) == 0 {
			return sql.ErrNoRows
		}
		result = items[0]
		w.Header().Set("ETag", strconv.Quote(items[0]["updated_at"].(string)))
	} else if paged {
		var next any
		if len(items) > limit {
			items = items[:limit]
			last := items[limit-1]
			b, _ := json.Marshal(position{digest, last["created_at"].(string), last["id"].(string)})
			next = base64.RawURLEncoding.EncodeToString(b)
		}
		result = map[string]any{"items": items, "total": total, "next_cursor": next}
	}
	consolehttp.Write(w, 200, result)
	return nil
}

func scan(rows *sql.Rows, cols []string) (map[string]any, error) {
	values := make([]any, len(cols))
	args := make([]any, len(cols))
	for i := range args {
		args[i] = &values[i]
	}
	if err := rows.Scan(args...); err != nil {
		return nil, err
	}
	obj := make(map[string]any, len(cols))
	for i, k := range cols {
		v := values[i]
		if b, ok := v.([]byte); ok {
			v = string(b)
		}
		if v != nil {
			switch k {
			case "quota_used_amount", "quota_limit_amount", "balance_amount":
				whole, fraction, _ := strings.Cut(fmt.Sprint(v), ".")
				if whole == "0" && strings.Trim(fraction, "0") == "" {
					v = "0"
				} else if len(fraction) <= 8 {
					v = whole + "." + fraction + strings.Repeat("0", 8-len(fraction))
				}
			case "allowed_group_ids", "allowed_channel_ids", "visible_codex_quota_group_ids":
				var list []string
				if err := json.Unmarshal([]byte(fmt.Sprint(v)), &list); err != nil {
					return nil, err
				}
				v = list
			case "can_reissue_invitation", "password_change_required", "enabled":
				if x, ok := v.(int64); ok {
					v = x != 0
				}
			case "created_at", "updated_at", "expires_at", "temporary_password_expires_at":
				t, ok := v.(time.Time)
				if !ok {
					var err error
					t, err = time.Parse(time.RFC3339Nano, fmt.Sprint(v))
					if err != nil {
						return nil, err
					}
				}
				v = t.UTC().Format(consolehttp.Micros)
			}
		}
		obj[k] = v
	}
	return obj, nil
}
