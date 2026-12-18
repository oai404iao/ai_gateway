package adminwrite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

var invalid = errors.New("invalid request")
var conflict = errors.New("conflict")
var forbidden = errors.New("forbidden")

const stamp = "2006-01-02T15:04:05.000000Z"

type resource struct{ table, kind, fields string }

var resources = map[string]resource{
	"users":            {"users", "user", "role,status,balance_amount,user_group_id,default_api_key_policy_id,auth_version,deleted_at"},
	"user-groups":      {"user_groups", "user_group", "name,system_role,default_api_key_policy_id,deleted_at"},
	"api-key-policies": {"api_key_policies", "api_key_policy", "name,enabled,allowed_group_ids,allowed_channel_ids"},
	"api-keys":         {"api_keys", "api_key", "user_id,status,expires_at,permissions,allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests,quota_limit_amount,deleted_at"},
}

type mutation struct {
	ctx                     context.Context
	tx                      *sql.Tx
	sqlite                  bool
	now, actor, correlation string
	resource
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	for _, pattern := range []string{"PATCH /users/{id}", "DELETE /users/{id}", "POST /users/batch", "POST /user-groups", "PUT /user-groups/{id}", "DELETE /user-groups/{id}", "POST /api-key-policies", "PUT /api-key-policies/{id}", "PUT /api-keys/{id}", "DELETE /api-keys/{id}"} {
		method, path, _ := strings.Cut(pattern, " ")
		name, _, _ := strings.Cut(path[1:], "/")
		m.HandleFunc(method+" /console/v1"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			fail := func(code int) {
				w.WriteHeader(code)
				json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(code)})
			}
			actor, err := svc.Authenticate(r)
			if errors.Is(err, auth.ErrPasswordChangeRequired) {
				fail(403)
				return
			}
			if err != nil {
				fail(401)
				return
			}
			if actor.Role != "admin" {
				fail(403)
				return
			}
			if reload == nil {
				fail(503)
				return
			}
			var b []byte
			if method != "DELETE" {
				typ, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if e != nil || typ != "application/json" || len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Encoding") != "" {
					fail(422)
					return
				}
				b, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 262144))
				if err != nil || !utf8.Valid(b) || !json.Valid(b) || !checkKeys(json.NewDecoder(bytes.NewReader(b)), 0, "") {
					fail(422)
					return
				}
			}
			ctx := r.Context()
			tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
			if err != nil {
				fail(503)
				return
			}
			defer tx.Rollback()
			x := mutation{ctx, tx, sqlite, "now()", actor.UserID, uuid.NewString(), resources[name]}
			result := map[string]any{"correlation_id": x.correlation}
			err = x.apply(r, b, actor, result)
			if err != nil {
				switch {
				case errors.Is(err, sql.ErrNoRows):
					fail(404)
				case errors.Is(err, forbidden):
					fail(403)
				case errors.Is(err, conflict) || strings.Contains(err.Error(), "23505") || strings.Contains(err.Error(), "UNIQUE constraint") || strings.Contains(err.Error(), "40001"):
					fail(409)
				case errors.Is(err, invalid):
					fail(422)
				default:
					fail(500)
				}
				return
			}
			if tx.Commit() != nil {
				fail(503)
				return
			}
			publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if reload(publish) != nil {
				result["error"] = "committed_reload_failed"
				w.WriteHeader(503)
			} else if method == "POST" && path != "/users/batch" {
				w.WriteHeader(201)
			}
			json.NewEncoder(w).Encode(result)
		})
	}
}

func checkKeys(d *json.Decoder, depth int, field string) bool {
	if depth > 8 {
		return false
	}
	tok, e := d.Token()
	if e != nil {
		return false
	}
	if tok == nil {
		switch field {
		case "email", "description", "default_api_key_policy_id", "expires_at", "requests_per_minute", "max_concurrent_requests", "quota_limit_amount":
			return true
		}
		return false
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return depth > 0
	}
	seen := map[string]bool{}
	for d.More() {
		key := ""
		if tok == json.Delim('{') {
			k, e := d.Token()
			s, ok := k.(string)
			if e != nil || !ok || s != strings.ToLower(s) || seen[s] {
				return false
			}
			seen[s] = true
			key = s
		}
		if !checkKeys(d, depth+1, key) {
			return false
		}
	}
	_, e = d.Token()
	return e == nil
}

func decode(b []byte, v any) bool {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil
}

func validID(s string) bool { id, e := uuid.Parse(s); return e == nil && id.String() == s }

func (x *mutation) run(q string, args ...any) error {
	_, e := x.tx.ExecContext(x.ctx, q, args...)
	return e
}

func (x *mutation) exists(q string, args ...any) bool {
	var n int
	return x.tx.QueryRowContext(x.ctx, q, args...).Scan(&n) == nil
}

func (x *mutation) apply(r *http.Request, b []byte, actor auth.Principal, result map[string]any) error {
	lock := " FOR SHARE"
	if x.sqlite {
		lock = ""
		x.now = "ag_now()"
		if err := x.run(`SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return err
		}
	}
	if !x.exists(`SELECT 1 FROM users u JOIN user_sessions s ON s.user_id=u.id WHERE u.id=$1 AND u.auth_version=$2 AND s.id=$3 AND u.status='active' AND u.role='admin' AND NOT u.is_system AND u.deleted_at IS NULL AND NOT u.password_change_required AND s.purpose='normal' AND s.revoked_at IS NULL AND s.expires_at>`+x.now+lock, actor.UserID, actor.AuthVersion, actor.SessionID) {
		return forbidden
	}
	if x.kind == "user" && r.Method == "POST" {
		ids, e := x.batch(b)
		if e != nil {
			return e
		}
		result["updated_ids"] = ids
	} else {
		id := r.PathValue("id")
		action := "update"
		var expected time.Time
		if r.Method == "POST" {
			id = uuid.NewString()
			action = "create"
		} else {
			if r.Method == "DELETE" {
				action = "delete"
			}
			tag := r.Header.Get("If-Match")
			if !validID(id) || len(r.Header.Values("If-Match")) != 1 || len(tag) < 3 || tag[0] != '"' || !strings.HasSuffix(tag, `Z"`) {
				return invalid
			}
			var e error
			expected, e = time.Parse(time.RFC3339Nano, tag[1:len(tag)-1])
			if e != nil {
				return invalid
			}
		}
		if e := x.change(id, action, expected, b, nil); e != nil {
			return e
		}
		result["id"] = id
	}
	if err := routing.Validate(x.ctx, x.tx, x.sqlite); err != nil {
		return invalid
	}
	return nil
}

func (x *mutation) change(id, action string, expected time.Time, b []byte, batch *changes) error {
	before := "{}"
	if action != "create" {
		q := "SELECT updated_at FROM " + x.table + " WHERE id=$1"
		if x.kind != "api_key_policy" {
			q += " AND deleted_at IS NULL"
		}
		if x.kind == "api_key" || x.kind == "user" {
			q += " AND NOT is_system"
		}
		if !x.sqlite {
			q += " FOR UPDATE"
		}
		var raw any
		if e := x.tx.QueryRowContext(x.ctx, q, id).Scan(&raw); e != nil {
			return e
		}
		ts, _ := raw.(time.Time)
		if s, ok := raw.(string); ok {
			ts, _ = time.Parse(time.RFC3339Nano, s)
		}
		if !ts.Equal(expected) {
			return conflict
		}
		var err error
		before, err = x.snapshot(id)
		if err != nil {
			return err
		}
	}
	var err error
	switch x.kind {
	case "user":
		err = x.user(id, action, b, batch)
	case "api_key":
		err = x.key(id, action, b)
	case "api_key_policy":
		err = x.policy(id, action, b)
	case "user_group":
		err = x.group(id, action, b)
	}
	if err != nil {
		return err
	}
	after, err := x.snapshot(id)
	if err != nil {
		return err
	}
	return x.run(`INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id) VALUES($1,$2,'user','admin',$3,$4,$5,$6,$7,$8)`, uuid.NewString(), x.actor, action, x.kind, id, before, after, x.correlation)
}

func (x *mutation) snapshot(id string) (string, error) {
	fn := "json_build_object"
	if x.sqlite {
		fn = "json_object"
	}
	fields := []string{}
	for _, f := range strings.Split("id,"+x.fields, ",") {
		fields = append(fields, "'"+f+"',"+f)
	}
	if x.kind == "user_group" {
		visible := `(SELECT COALESCE(json_agg(channel_group_id ORDER BY channel_group_id),'[]'::json) FROM user_group_codex_quota_visibility WHERE user_group_id=user_groups.id)`
		if x.sqlite {
			visible = `json((SELECT json_group_array(channel_group_id ORDER BY channel_group_id) FROM user_group_codex_quota_visibility WHERE user_group_id=user_groups.id))`
		}
		fields = append(fields, "'visible_codex_quota_group_ids',"+visible)
	}
	var out string
	err := x.tx.QueryRowContext(x.ctx, "SELECT "+fn+"("+strings.Join(fields, ",")+") FROM "+x.table+" WHERE id=$1", id).Scan(&out)
	return out, err
}
