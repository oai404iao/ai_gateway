package credentialwrite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

const base = "/console/v1/routing/upstream-credentials/oauth"

var (
	invalid  = errors.New("invalid credential request")
	conflict = errors.New("conflict")

	unavailable = errors.New("provider_unavailable")
	upstream    = errors.New("credential_validation_failed")
)

type handler struct {
	db      *sql.DB
	sqlite  bool
	svc     *auth.Service
	reload  func(context.Context) error
	network maintenance.Network
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error, socket string) {
	h := handler{db: db, sqlite: sqlite, svc: svc, reload: reload}
	h.network.Socket = socket
	h.register(m)
}

func (h handler) register(m *http.ServeMux) {
	for path, op := range map[string]string{
		"POST " + base:             "import",
		"POST " + base + "/export": "export",
		"POST " + base + "/batch":  "batch",
		"PUT " + base + "/{id}":    "update",
		"DELETE " + base + "/{id}": "delete",
	} {
		m.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			p, admitted := auth.RequireAdmin(w, r, h.svc.Authenticate)
			if !admitted {
				return
			}
			var err error
			var raw []byte
			if op != "delete" {
				raw, err = consolehttp.Body(r, consolehttp.BodyLimit)
				if consolehttp.RequestError(w, err) {
					return
				}
			}
			status, result, err := h.execute(r, p, op, raw)
			if err != nil {
				switch {
				case errors.Is(err, sql.ErrNoRows):
					consolehttp.Error(w, 404, "not found")
				case errors.Is(err, conflict) || strings.Contains(err.Error(), "codex_operation_pending") || store.IsConflict(err):
					consolehttp.Error(w, 409, "conflict")
				case errors.Is(err, invalid), errors.Is(err, routing.ErrInvalidConfig):
					consolehttp.Error(w, 422, invalid.Error())
				case errors.Is(err, auth.ErrForbidden):
					consolehttp.Error(w, 403, auth.ErrForbidden.Error())
				case errors.Is(err, unavailable):
					consolehttp.Error(w, 503, unavailable.Error())
				case errors.Is(err, upstream):
					consolehttp.Error(w, 502, upstream.Error())
				case errors.Is(err, context.DeadlineExceeded):
					consolehttp.Error(w, 504, "timeout")
				default:
					consolehttp.Error(w, 500, "credential_persistence_failed")
				}
				return
			}
			if op != "export" && h.reload != nil {
				publish, cancel := routing.CompletionContext(r.Context(), 15*time.Second)
				defer cancel()
				if h.reload(publish) != nil {
					consolehttp.Error(w, 503, "committed; reload failed")
					return
				}
			}
			consolehttp.Write(w, status, result)
		})
	}
}

func parse(raw []byte, v any) bool {
	if !consolehttp.Decode(raw, v) {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for key, value := range fields {
		if bytes.Equal(value, []byte("null")) && key != "proxy_id" && key != "transport_kind" && key != "account_id" && key != "user_id" && key != "id_token" {
			return false
		}
	}
	return true
}

type mutation struct {
	ctx                     context.Context
	tx                      *sql.Tx
	actor, correlation, now string
	sqlite                  bool
}

func (h handler) execute(r *http.Request, p auth.Principal, op string, raw []byte) (int, any, error) {
	ctx := r.Context()
	var prepared *importData
	var err error
	if op == "import" {
		prepared, err = h.prepare(ctx, raw)
		if err != nil {
			return 0, nil, err
		}
	}
	level := sql.LevelSerializable
	if op == "import" && !h.sqlite {
		// Read the identity snapshot after acquiring the shared OAuth advisory lock.
		level = sql.LevelReadCommitted
	}
	if op != "export" {
		routing.Writing(ctx)
	}
	write, err := routing.BeginConditionalWrite(ctx, h.db, &sql.TxOptions{Isolation: level}, op != "export")
	if err != nil {
		return 0, nil, err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	x := mutation{ctx: ctx, tx: tx, actor: p.UserID, correlation: uuid.NewString(), now: "now()", sqlite: h.sqlite}

	if h.sqlite {
		x.now = "ag_now()"

		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return 0, nil, err
		}
	} else if op == "import" {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(5270932423974)`); err != nil {
			return 0, nil, err
		}
	}
	if err := auth.CheckAdmin(ctx, tx, h.sqlite, p, auth.ShareAdmin); err != nil {
		return 0, nil, err
	}
	if op == "export" {
		v, e := x.export(raw)
		if e != nil {
			return 0, nil, e
		}
		return 200, v, tx.Commit()
	}
	status := 200
	var ids []string
	if op == "import" {
		id, created, e := x.save(prepared)
		if e != nil {
			return 0, nil, e
		}
		ids = []string{id}
		if created {
			status = 201
		}
	} else {
		ids, err = x.change(r, op, raw)
		if err != nil {
			return 0, nil, err
		}
	}
	if err = routing.Validate(ctx, tx, h.sqlite); err != nil {
		return 0, nil, err
	}
	result := map[string]any{"correlation_id": x.correlation}
	if op == "batch" {
		result["updated_ids"] = ids
	} else {
		result["id"] = ids[0]
	}
	return status, result, routing.Commit(ctx, write)
}

func (x mutation) audit(id, action string, before, after any) error {
	b, _ := json.Marshal(before)
	a, _ := json.Marshal(after)
	return audit.Insert(x.ctx, x.tx, audit.Entry{
		Actor:  audit.User(x.actor, "admin"),
		Action: action, ObjectType: "oauth_credential", ObjectID: id,
		CorrelationID: x.correlation,
		Before:        string(b), After: string(a),
	})
}

func (x mutation) one(query string, args ...any) error {
	res, err := x.tx.ExecContext(x.ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return conflict
	}
	return nil
}
