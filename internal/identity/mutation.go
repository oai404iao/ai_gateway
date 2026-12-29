package identity

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type resource struct{ table, kind, fields string }

var resources = map[string]resource{
	"users":            {"users", "user", "role,status,balance_amount,user_group_id,default_api_key_policy_id,auth_version,deleted_at"},
	"user-groups":      {"user_groups", "user_group", "name,system_role,default_api_key_policy_id,deleted_at"},
	"api-key-policies": {"api_key_policies", "api_key_policy", "name,enabled,allowed_group_ids,allowed_channel_ids"},
	"api-keys":         {"api_keys", "api_key", "user_id,status,expires_at,allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests,quota_limit_amount,deleted_at"},
}

type mutation struct {
	ctx                     context.Context
	tx                      *sql.Tx
	sqlite                  bool
	now, actor, correlation string
	resource
}

func (s server) write(w http.ResponseWriter, r *http.Request, actor auth.Principal, res resource) error {
	if s.reload == nil {
		return unavailable
	}
	var b []byte
	if r.Method != "DELETE" {
		var err error
		b, err = consolehttp.Body(r, consolehttp.BodyLimit)
		if err != nil {
			return err
		}
		if !validNulls(json.NewDecoder(bytes.NewReader(b)), 0, "") {
			return invalid
		}
	}
	ctx := r.Context()
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return unavailable
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	x := mutation{ctx, tx, s.sqlite, "now()", actor.UserID, uuid.NewString(), res}
	result := map[string]any{"correlation_id": x.correlation}
	if err = x.apply(r, b, actor, result); err != nil {
		return err
	}
	if routing.Commit(ctx, write) != nil {
		return unavailable
	}
	publish, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	status := 200
	if s.reload(publish) != nil {
		result["error"] = "committed_reload_failed"
		status = 503
	} else if r.Method == "POST" && res.kind != "user" {
		status = 201
	}
	consolehttp.Write(w, status, result)
	return nil
}

func validNulls(d *json.Decoder, depth int, field string) bool {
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

	for d.More() {
		key := ""
		if tok == json.Delim('{') {
			k, e := d.Token()
			s, ok := k.(string)
			if e != nil || !ok {
				return false
			}

			key = s
		}
		if !validNulls(d, depth+1, key) {
			return false
		}
	}
	_, e = d.Token()
	return e == nil
}

func (x *mutation) run(q string, args ...any) error {
	_, e := x.tx.ExecContext(x.ctx, q, args...)
	return e
}

func (x *mutation) require(missing error, q string, args ...any) error {
	var n int
	err := x.tx.QueryRowContext(x.ctx, q, args...).Scan(&n)
	if err == sql.ErrNoRows {
		return missing
	}
	return err
}

func (x *mutation) apply(r *http.Request, b []byte, actor auth.Principal, result map[string]any) error {
	if x.sqlite {
		x.now = "ag_now()"
		if err := x.run(`SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return err
		}
	}
	if err := auth.CheckAdmin(x.ctx, x.tx, x.sqlite, actor, auth.ShareAdmin); err != nil {
		return err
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
			var matched bool
			expected, matched = consolehttp.IfMatch(r)
			if !matched || !consolehttp.ValidID(id) {
				return invalid
			}
		}
		if e := x.change(id, action, expected, b, nil); e != nil {
			return e
		}
		result["id"] = id
	}
	if err := routing.Validate(x.ctx, x.tx, x.sqlite); err != nil {
		return err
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
	return audit.Insert(x.ctx, x.tx, audit.Entry{
		Actor:  audit.User(x.actor, "admin"),
		Action: action, ObjectType: x.kind, ObjectID: id,
		CorrelationID: x.correlation,
		Before:        before, After: after,
	})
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
		visible := `(SELECT COALESCE(json_agg(channel_group_id ORDER BY channel_group_id),'[]'::json) FROM user_group_quota_visibility WHERE user_group_id=user_groups.id)`
		if x.sqlite {
			visible = `json((SELECT json_group_array(channel_group_id ORDER BY channel_group_id) FROM user_group_quota_visibility WHERE user_group_id=user_groups.id))`
		}
		fields = append(fields, "'visible_codex_quota_group_ids',"+visible)
	}
	var out string
	err := x.tx.QueryRowContext(x.ctx, "SELECT "+fn+"("+strings.Join(fields, ",")+") FROM "+x.table+" WHERE id=$1", id).Scan(&out)
	return out, err
}
