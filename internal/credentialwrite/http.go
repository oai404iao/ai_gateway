package credentialwrite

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
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

const base = "/console/v1/routing/upstream-credentials/codex"

var (
	invalid     = errors.New("invalid credential request")
	conflict    = errors.New("conflict")
	forbidden   = errors.New("forbidden")
	unavailable = errors.New("connector_plugin_unavailable")
	upstream    = errors.New("codex_validation_failed")
)

type control interface {
	Control(context.Context, string, any, any) error
	ControlProxy(context.Context, string, any, any, any) error
}

type handler struct {
	db     *sql.DB
	sqlite bool
	svc    *auth.Service
	reload func(context.Context) error
	child  control
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error, client *connector.Client) {
	h := handler{db: db, sqlite: sqlite, svc: svc, reload: reload}
	if client != nil {
		h.child = client
	}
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
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			p, err := h.svc.Authenticate(r)
			if errors.Is(err, auth.ErrPasswordChangeRequired) {
				reject(w, 403, "password_change_required")
				return
			}
			if err != nil {
				reject(w, 401, "unauthorized")
				return
			}
			if p.Role != "admin" {
				reject(w, 403, "forbidden")
				return
			}
			var raw []byte
			if op != "delete" {
				typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if typ != "application/json" {
					reject(w, 415, "expected JSON")
					return
				}
				raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
				if err != nil {
					reject(w, 413, "body too large")
					return
				}
			}
			status, result, err := h.execute(r, p, op, raw)
			if err != nil {
				switch {
				case errors.Is(err, sql.ErrNoRows):
					reject(w, 404, "not found")
				case errors.Is(err, conflict) || strings.Contains(err.Error(), "codex_operation_pending") || strings.Contains(err.Error(), "SQLSTATE 40001"):
					reject(w, 409, "conflict")
				case errors.Is(err, invalid):
					reject(w, 422, invalid.Error())
				case errors.Is(err, forbidden):
					reject(w, 403, forbidden.Error())
				case errors.Is(err, unavailable):
					reject(w, 503, unavailable.Error())
				case errors.Is(err, upstream):
					reject(w, 502, upstream.Error())
				case errors.Is(err, context.DeadlineExceeded):
					reject(w, 504, "timeout")
				default:
					reject(w, 500, "codex_persistence_failed")
				}
				return
			}
			if op != "export" && h.reload != nil && h.reload(context.WithoutCancel(r.Context())) != nil {
				reject(w, 503, "committed; reload failed")
				return
			}
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(result)
		})
	}
}

func reject(w http.ResponseWriter, status int, msg string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func parse(raw []byte, v any) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	keys := json.NewDecoder(bytes.NewReader(raw))
	if _, err := keys.Token(); err != nil {
		return false
	}
	seen := map[string]bool{}
	for keys.More() {
		token, err := keys.Token()
		key, ok := token.(string)
		if err != nil || !ok || key != strings.ToLower(key) || seen[key] {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if keys.Decode(&value) != nil {
			return false
		}
		if bytes.Equal(value, []byte("null")) && key != "proxy_id" && key != "account_id" && key != "user_id" && key != "id_token" {
			return false
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v) == nil
}

func validID(s string) bool { id, e := uuid.Parse(s); return e == nil && id.String() == s }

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
	tx, err := h.db.BeginTx(ctx, &sql.TxOptions{Isolation: level})
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	x := mutation{ctx: ctx, tx: tx, actor: p.UserID, correlation: uuid.NewString(), now: "now()", sqlite: h.sqlite}
	lock := " FOR SHARE OF u,s"
	if h.sqlite {
		x.now = "ag_now()"
		lock = ""
		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return 0, nil, err
		}
	} else if op == "import" {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(5270932423974)`); err != nil {
			return 0, nil, err
		}
	}
	var live int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM users u JOIN user_sessions s ON s.user_id=u.id WHERE u.id=$1 AND s.id=$2 AND u.auth_version=$3 AND u.role='admin' AND u.status='active' AND u.deleted_at IS NULL AND NOT u.password_change_required AND s.purpose='normal' AND s.revoked_at IS NULL AND s.expires_at>`+x.now+lock, p.UserID, p.SessionID, p.AuthVersion).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, forbidden
	}
	if err != nil {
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
		return 0, nil, invalid
	}
	result := map[string]any{"correlation_id": x.correlation}
	if op == "batch" {
		result["updated_ids"] = ids
	} else {
		result["id"] = ids[0]
	}
	return status, result, tx.Commit()
}

func (x mutation) audit(id, action string, before, after any) error {
	b, _ := json.Marshal(before)
	a, _ := json.Marshal(after)
	_, err := x.tx.ExecContext(x.ctx, `INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id) VALUES($1,$2,'user','admin',$3,'codex_oauth_credential',$4,$5,$6,$7)`, uuid.NewString(), x.actor, action, id, string(b), string(a), x.correlation)
	return err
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
