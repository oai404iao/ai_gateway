package topologywrite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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

var invalid = errors.New("invalid routing configuration")
var conflict = errors.New("conflict")

type resource struct{ table, kind string }

var resources = map[string]resource{
	"groups":           {"routing_groups", "routing_group"},
	"accesses":         {"upstream_accesses", "upstream_access"},
	"logical-channels": {"upstream_channels", "logical_channel"},
	"capabilities":     {"channel_capabilities", "channel_capability"},
	"profiles":         {"model_routing_profiles", "model_routing_profile"},
	"operation-rules":  {"model_operation_rules", "operation_rule"},
}

type mutation struct {
	ctx    context.Context
	tx     *sql.Tx
	sqlite bool
	now    string
	resource
	id, action string
	updated    []string
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	register := func(path, method, suffix, action string) {
		m.HandleFunc(method+" /console/v1/routing/"+path+suffix, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			fail := func(status int, msg string) {
				w.WriteHeader(status)
				json.NewEncoder(w).Encode(map[string]string{"error": msg})
			}
			user, err := svc.Authenticate(r)
			if err != nil {
				fail(401, "unauthorized")
				return
			}
			if user.Role != "admin" {
				fail(403, "forbidden")
				return
			}
			id := r.PathValue("id")
			var expected time.Time
			if action == "create" || action == "batch" {
				id = uuid.NewString()
			} else {
				tag := r.Header.Get("If-Match")
				if !validID(id) || len(r.Header.Values("If-Match")) != 1 || len(tag) < 3 || tag[0] != '"' || !strings.HasSuffix(tag, `Z"`) {
					fail(422, "invalid version")
					return
				}
				expected, err = time.Parse(time.RFC3339Nano, tag[1:len(tag)-1])
				if err != nil {
					fail(422, "invalid version")
					return
				}
			}
			var b []byte
			if action == "create" || action == "update" || action == "batch" {
				typ, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if e != nil || typ != "application/json" {
					fail(415, "expected JSON")
					return
				}
				b, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 262144))
				if err != nil {
					fail(413, "body too large")
					return
				}
			}
			ctx := r.Context()
			tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
			if err != nil {
				fail(503, "database unavailable")
				return
			}
			defer tx.Rollback()
			x := mutation{ctx: ctx, tx: tx, sqlite: sqlite, now: "now()", resource: resources[path], id: id, action: action}
			correlation := uuid.NewString()
			if err = x.apply(b, user, expected, correlation); err != nil {
				switch {
				case errors.Is(err, sql.ErrNoRows):
					fail(404, "not found")
				case errors.Is(err, conflict) || strings.Contains(err.Error(), "23505") || strings.Contains(err.Error(), "UNIQUE constraint"):
					fail(409, "conflict")
				default:
					fail(422, "invalid routing configuration")
				}
				return
			}
			if tx.Commit() != nil {
				fail(503, "commit failed")
				return
			}
			if reload != nil && reload(context.WithoutCancel(ctx)) != nil {
				fail(503, "committed; reload failed")
				return
			}
			if action == "create" {
				w.WriteHeader(201)
			}
			if action == "batch" {
				json.NewEncoder(w).Encode(map[string]any{"updated_ids": x.updated, "correlation_id": correlation})
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"id": id, "correlation_id": correlation})
		})
	}
	for path := range resources {
		register(path, "POST", "", "create")
		if path != "profiles" {
			register(path, "PUT", "/{id}", "update")
		}
		if path == "groups" || path == "logical-channels" || path == "capabilities" {
			register(path, "DELETE", "/{id}", "delete")
		}
	}
	register("capabilities", "POST", "/{id}/recover", "recover")
	register("capabilities", "POST", "/batch", "batch")
}

func validID(s string) bool { v, err := uuid.Parse(s); return err == nil && v.String() == s }

func parse(b []byte, dst any) bool {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return utf8.Valid(b) && json.Valid(b) && d.Decode(dst) == nil
}

func (x *mutation) run(q string, args ...any) error {
	_, err := x.tx.ExecContext(x.ctx, q, args...)
	return err
}

func (x *mutation) exists(q string, args ...any) bool {
	var ok bool
	return x.tx.QueryRowContext(x.ctx, "SELECT EXISTS("+q+")", args...).Scan(&ok) == nil && ok
}

func (x *mutation) apply(b []byte, user auth.Principal, expected time.Time, correlation string) error {
	if x.sqlite {
		x.now = "ag_now()"
		if err := x.run(`SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return err
		}
	}
	if !x.exists(`SELECT 1 FROM users u JOIN user_sessions s ON s.user_id=u.id WHERE u.id=$1 AND s.id=$2 AND u.auth_version=$3 AND u.role='admin' AND u.status='active' AND u.deleted_at IS NULL AND s.revoked_at IS NULL AND s.expires_at>`+x.now, user.UserID, user.SessionID, user.AuthVersion) {
		return invalid
	}
	if x.action == "batch" {
		if err := x.batch(b, user, correlation); err != nil {
			return err
		}
		return routing.Validate(x.ctx, x.tx, x.sqlite)
	}
	if x.action != "create" {
		q := "SELECT updated_at FROM " + x.table + " WHERE id=$1"
		if x.table != "model_operation_rules" {
			q += " AND deleted_at IS NULL"
		}
		if !x.sqlite {
			q += " FOR UPDATE"
		}
		var stored any
		if err := x.tx.QueryRowContext(x.ctx, q, x.id).Scan(&stored); err != nil {
			return err
		}
		ts, _ := stored.(time.Time)
		if raw, ok := stored.(string); ok {
			ts, _ = time.Parse(time.RFC3339Nano, raw)
		}
		if !expected.Equal(ts) {
			return conflict
		}
	}
	var err error
	switch x.action {
	case "delete":
		err = x.remove()
	case "recover":
		err = x.run(`UPDATE channel_capabilities SET auto_disabled=false,auto_disable_at=NULL,auto_disable_reason=NULL,revision=$1,updated_at=`+x.now+` WHERE id=$2`, uuid.NewString(), x.id)
	default:
		err = x.write(b)
	}
	if err != nil {
		return err
	}
	if err = routing.Validate(x.ctx, x.tx, x.sqlite); err != nil {
		return err
	}
	return x.audit(user, correlation)
}

func (x *mutation) audit(user auth.Principal, correlation string) error {
	return x.run(`INSERT INTO audit_logs(id,actor_type,actor_user_id,actor_role,action,object_type,object_id,correlation_id,before_redacted,after_redacted) VALUES($1,'user',$2,'admin',$3,$4,$5,$6,$7,$8)`, uuid.NewString(), user.UserID, x.action, x.kind, x.id, correlation, `{}`, fmt.Sprintf(`{"id":"%s","action":"%s"}`, x.id, x.action))
}

// Columns and table names come only from the fixed resource definitions below.
func (x *mutation) save(columns string, args ...any) error {
	names := strings.Split(columns, ",")
	values := make([]string, len(names))
	for i, k := range names {
		expr := fmt.Sprintf("$%d", i+1)
		if k == "available_models" && !x.sqlite {
			expr = "ARRAY(SELECT jsonb_array_elements_text(" + expr + "::jsonb))"
		}
		if x.action == "update" {
			expr = k + "=" + expr
		}
		values[i] = expr
	}
	mark := fmt.Sprintf("$%d", len(names)+1)
	args = append(args, x.id)
	if x.action == "update" {
		return x.run("UPDATE "+x.table+" SET "+strings.Join(values, ",")+",updated_at="+x.now+" WHERE id="+mark, args...)
	}
	if err := x.run("INSERT INTO "+x.table+" ("+columns+",id) VALUES ("+strings.Join(values, ",")+","+mark+")", args...); err != nil {
		return err
	}
	switch x.table {
	case "routing_groups":
		return x.run(`INSERT INTO group_identity_registry(id,label,created_at,canonical_group_id) SELECT id,name,created_at,id FROM routing_groups WHERE id=$1`, x.id)
	case "upstream_channels":
		return x.run(`INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id) SELECT id,name,created_at,id FROM upstream_channels WHERE id=$1`, x.id)
	case "channel_capabilities":
		return x.run(`INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT c.id,ch.name,c.created_at,ch.id,c.id FROM channel_capabilities c JOIN upstream_channels ch ON ch.id=c.channel_id WHERE c.id=$1`, x.id)
	case "model_operation_rules":
		return x.run(`INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id) SELECT r.id,m.source_model_id,r.created_at,r.id FROM model_operation_rules r JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id JOIN models m ON m.id=p.model_id WHERE r.id=$1`, x.id)
	}
	return nil
}
