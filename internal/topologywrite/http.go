package topologywrite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ncruces/go-sqlite3"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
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
			user, admitted := auth.RequireAdmin(w, r, svc.Authenticate)
			if !admitted {
				return
			}
			var err error
			id := r.PathValue("id")
			var expected time.Time
			if action == "create" || action == "batch" {
				id = uuid.NewString()
			} else {
				var matched bool
				expected, matched = consolehttp.IfMatch(r)
				if !matched || !consolehttp.ValidID(id) {
					consolehttp.Error(w, 422, "invalid version")
					return
				}
			}
			var b []byte
			if action == "create" || action == "update" || action == "batch" {
				b, err = consolehttp.Body(r, consolehttp.BodyLimit)
				if consolehttp.RequestError(w, err) {
					return
				}
			}
			ctx := r.Context()
			routing.Writing(ctx)
			write, err := routing.BeginWrite(ctx, db, &sql.TxOptions{Isolation: sql.LevelSerializable})
			if err != nil {
				consolehttp.Error(w, 503, "database unavailable")
				return
			}
			defer write.Rollback()
			ctx, tx := write.SQL, write.Tx
			x := mutation{ctx: ctx, tx: tx, sqlite: sqlite, now: "now()", resource: resources[path], id: id, action: action}
			correlation := uuid.NewString()
			if err = x.apply(b, user, expected, correlation); err != nil {
				switch {
				case errors.Is(err, sql.ErrNoRows):
					consolehttp.Error(w, 404, "not found")
				case errors.Is(err, conflict) || store.IsConflict(err):
					consolehttp.Error(w, 409, "conflict")
				case errors.Is(err, auth.ErrForbidden):
					consolehttp.Error(w, 403, "forbidden")
				case errors.Is(err, invalid), errors.Is(err, routing.ErrInvalidConfig):
					consolehttp.Error(w, 422, "invalid routing configuration")
				default:
					consolehttp.Error(w, 500, "operation failed")
				}
				return
			}
			if routing.Commit(ctx, write) != nil {
				consolehttp.Error(w, 503, "commit failed")
				return
			}
			if reload != nil {
				publish, cancel := routing.CompletionContext(ctx, 15*time.Second)
				defer cancel()
				if reload(publish) != nil {
					consolehttp.Error(w, 503, "committed; reload failed")
					return
				}
			}
			status := 200
			if action == "create" {
				status = 201
			}
			if action == "batch" {
				consolehttp.Write(w, 200, map[string]any{"updated_ids": x.updated, "correlation_id": correlation})
				return
			}
			consolehttp.Write(w, status, map[string]string{"id": id, "correlation_id": correlation})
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

func (x *mutation) run(q string, args ...any) error {
	_, err := x.tx.ExecContext(x.ctx, q, args...)
	var pg *pgconn.PgError
	if errors.Is(err, sqlite3.CONSTRAINT_CHECK) || errors.Is(err, sqlite3.CONSTRAINT_FOREIGNKEY) || errors.As(err, &pg) && (pg.Code == "23514" || pg.Code == "23503" || pg.Code == "22001" || pg.Code == "22003") {
		return invalid
	}
	return err
}

func reference(err error) error {
	if err == sql.ErrNoRows {
		return invalid
	}
	return err
}

func (x *mutation) require(q string, args ...any) error {
	var n int
	return reference(x.tx.QueryRowContext(x.ctx, q, args...).Scan(&n))
}

func (x *mutation) apply(b []byte, user auth.Principal, expected time.Time, correlation string) error {
	if x.sqlite {
		x.now = "ag_now()"
		if err := x.run(`SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return err
		}
	}
	if err := auth.CheckAdmin(x.ctx, x.tx, x.sqlite, user, auth.ShareAdmin); err != nil {
		return err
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
	return audit.Insert(x.ctx, x.tx, audit.Entry{
		Actor:  audit.User(user.UserID, user.Role),
		Action: x.action, ObjectType: x.kind, ObjectID: x.id,
		CorrelationID: correlation,
		Before:        `{}`, After: fmt.Sprintf(`{"id":"%s","action":"%s"}`, x.id, x.action),
	})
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
