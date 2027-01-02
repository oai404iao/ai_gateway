package network

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

var (
	invalid         = errors.New("invalid input")
	conflict        = errors.New("conflict")
	credentialInUse = errors.New("credential_in_use")
	proxyInUse      = errors.New("proxy_in_use")
)

type resource struct{ table, kind string }

var resources = map[string]resource{
	"routing/upstream-credentials": {"upstream_credentials", "upstream_credential"},
	"network/proxies":              {"proxies", "proxy"},
	"transforms/templates":         {"config_templates", "config_template"},
}

type change struct {
	resource
	ctx                   context.Context
	tx                    *sql.Tx
	id, action, now, lock string
	sqlite                bool
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	for route, res := range resources {
		serve := func(w http.ResponseWriter, r *http.Request) {
			p, admitted := auth.RequireAdmin(w, r, svc.Authenticate)
			if !admitted {
				return
			}
			var err error
			x := change{resource: res, ctx: r.Context(), id: r.PathValue("id"), action: "create", now: "now()", lock: " FOR UPDATE", sqlite: sqlite}
			if sqlite {
				x.now = "ag_now()"
				x.lock = ""
			}
			var expected time.Time
			if r.Method == "POST" {
				x.id = uuid.NewString()
			} else {
				x.action = "update"
				if r.Method == "DELETE" {
					x.action = "delete"
				}
				var matched bool
				expected, matched = consolehttp.IfMatch(r)
				if !matched || !consolehttp.ValidID(x.id) {
					consolehttp.Error(w, 422, "invalid version")
					return
				}
			}
			var body []byte
			if x.action != "delete" {
				body, err = consolehttp.Body(r, consolehttp.BodyLimit)
				if consolehttp.RequestError(w, err) {
					return
				}
			}
			if reload == nil {
				consolehttp.Error(w, 503, "reload unavailable")
				return
			}
			routing.Writing(x.ctx)
			write, err := routing.BeginWrite(x.ctx, db, &sql.TxOptions{Isolation: sql.LevelSerializable})
			if err != nil {
				consolehttp.Error(w, 503, "database unavailable")
				return
			}
			defer write.Rollback()
			x.ctx, x.tx = write.SQL, write.Tx
			correlation := uuid.NewString()
			if err = x.apply(body, p, expected, correlation); err != nil {
				switch {
				case errors.Is(err, sql.ErrNoRows):
					consolehttp.Error(w, 404, "not found")
				case errors.Is(err, auth.ErrForbidden):
					consolehttp.Error(w, 403, "forbidden")
				case errors.Is(err, proxyInUse), errors.Is(err, credentialInUse):
					consolehttp.Error(w, 409, err.Error())
				case errors.Is(err, conflict), store.IsConflict(err):
					consolehttp.Error(w, 409, "conflict")
				case errors.Is(err, invalid), errors.Is(err, routing.ErrInvalidConfig):
					consolehttp.Error(w, 422, "invalid configuration")
				default:
					consolehttp.Error(w, 500, "operation failed")
				}
				return
			}
			if routing.Commit(x.ctx, write) != nil {
				consolehttp.Error(w, 503, "commit failed")
				return
			}
			status := 200
			if x.action == "create" {
				status = 201
			}
			result := map[string]string{"id": x.id, "correlation_id": correlation}
			ctx, cancel := routing.CompletionContext(x.ctx, 15*time.Second)
			defer cancel()
			if reload(ctx) != nil {
				status = 503
				result["error"] = "committed_reload_failed"
			}
			consolehttp.Write(w, status, result)
		}
		path := "/console/v1/" + route
		m.HandleFunc("POST "+path, serve)
		m.HandleFunc("PUT "+path+"/{id}", serve)
		if res.kind != "config_template" {
			m.HandleFunc("DELETE "+path+"/{id}", serve)
		}
	}
}

func (x change) run(q string, args ...any) error {
	_, err := x.tx.ExecContext(x.ctx, q, args...)
	return err
}

func (x change) row(q string, args ...any) *sql.Row { return x.tx.QueryRowContext(x.ctx, q, args...) }

func (x change) summary() (string, time.Time, error) {
	q := "SELECT name,enabled,updated_at FROM " + x.table + " WHERE id=$1"
	if x.kind == "upstream_credential" {
		q = "SELECT name,enabled,updated_at,quota_threshold_percent,session_identity_mapping_enabled,transport_kind FROM upstream_credentials WHERE id=$1"
		q += ` AND kind IN ('bearer','header') AND deleted_at IS NULL`
	}
	var name, stamp string
	var enabled, mappingEnabled bool
	var threshold int
	var transportKind *string
	fields := []any{&name, &enabled, &stamp}
	if x.kind == "upstream_credential" {
		fields = append(fields, &threshold, &mappingEnabled, &transportKind)
	}
	if err := x.row(q+x.lock, x.id).Scan(fields...); err != nil {
		return "", time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return "", time.Time{}, err
	}
	view := map[string]any{"id": x.id, "name": name, "enabled": enabled, "updated_at": t.UTC()}
	if x.kind == "upstream_credential" {
		view["quota_threshold_percent"] = threshold
		view["session_identity_mapping_enabled"] = mappingEnabled
		view["transport_kind"] = transportKind
	}
	b, _ := json.Marshal(view)
	return string(b), t, nil
}

func (x change) apply(b []byte, p auth.Principal, expected time.Time, correlation string) error {
	if x.sqlite {
		if err := x.run(`SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return err
		}
	}
	err := auth.CheckAdmin(x.ctx, x.tx, x.sqlite, p, auth.UpdateAdmin)
	if err != nil {
		return err
	}
	before, after := "{}", "{}"
	if x.action != "create" {
		var stamp time.Time
		before, stamp, err = x.summary()
		if err != nil {
			return err
		}
		if !expected.Equal(stamp) {
			return conflict
		}
	}
	switch x.kind {
	case "upstream_credential":
		err = x.credential(b)
	case "proxy":
		err = x.proxy(b)
	case "config_template":
		err = x.template(b)
	}
	if err != nil {
		return err
	}
	if x.action != "delete" {
		after, _, err = x.summary()
		if err != nil {
			return err
		}
	}
	if err = routing.Validate(x.ctx, x.tx, x.sqlite); err != nil {
		return err
	}
	return audit.Insert(x.ctx, x.tx, audit.Entry{
		Actor:  audit.User(p.UserID, p.Role),
		Action: x.action, ObjectType: x.kind, ObjectID: x.id,
		CorrelationID: correlation,
		Before:        before, After: after,
	})
}
