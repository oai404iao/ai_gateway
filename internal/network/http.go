package network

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

var (
	invalid         = errors.New("invalid input")
	conflict        = errors.New("conflict")
	credentialInUse = errors.New("credential_in_use")
	proxyInUse      = errors.New("proxy_in_use")
	denied          = errors.New("forbidden")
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
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			reject := func(code int, msg string) {
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
			}
			p, err := svc.Authenticate(r)
			if errors.Is(err, auth.ErrPasswordChangeRequired) {
				reject(403, "password_change_required")
				return
			}
			if err != nil {
				reject(401, "unauthorized")
				return
			}
			if p.Role != "admin" {
				reject(403, "forbidden")
				return
			}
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
				id, e := uuid.Parse(x.id)
				tag := r.Header.Get("If-Match")
				if e != nil || id.String() != x.id || len(r.Header.Values("If-Match")) != 1 || len(tag) < 3 || tag[0] != '"' || !strings.HasSuffix(tag, `Z"`) {
					reject(422, "invalid version")
					return
				}
				expected, err = time.Parse(time.RFC3339Nano, tag[1:len(tag)-1])
				if err != nil {
					reject(422, "invalid version")
					return
				}
			}
			var body []byte
			if x.action != "delete" {
				typ, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if e != nil || typ != "application/json" || len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Encoding") != "" {
					reject(415, "expected JSON")
					return
				}
				body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 262144))
				if err != nil {
					reject(413, "body too large")
					return
				}
			}
			if reload == nil {
				reject(503, "reload unavailable")
				return
			}
			tx, err := db.BeginTx(x.ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
			if err != nil {
				reject(503, "database unavailable")
				return
			}
			defer tx.Rollback()
			x.tx = tx
			correlation := uuid.NewString()
			if err = x.apply(body, p, expected, correlation); err != nil {
				switch {
				case errors.Is(err, sql.ErrNoRows):
					reject(404, "not found")
				case errors.Is(err, denied):
					reject(403, "forbidden")
				case errors.Is(err, proxyInUse), errors.Is(err, credentialInUse):
					reject(409, err.Error())
				case errors.Is(err, conflict), strings.Contains(err.Error(), "23505"), strings.Contains(err.Error(), "UNIQUE constraint"):
					reject(409, "conflict")
				case errors.Is(err, invalid):
					reject(422, "invalid configuration")
				default:
					reject(500, "operation failed")
				}
				return
			}
			if tx.Commit() != nil {
				reject(503, "commit failed")
				return
			}
			status := 200
			if x.action == "create" {
				status = 201
			}
			result := map[string]string{"id": x.id, "correlation_id": correlation}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(x.ctx), 15*time.Second)
			defer cancel()
			if reload(ctx) != nil {
				status = 503
				result["error"] = "committed_reload_failed"
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(result)
		}
		path := "/console/v1/" + route
		m.HandleFunc("POST "+path, serve)
		m.HandleFunc("PUT "+path+"/{id}", serve)
		if res.kind != "config_template" {
			m.HandleFunc("DELETE "+path+"/{id}", serve)
		}
	}
}

func parse(b []byte, v any) bool {
	if !utf8.Valid(b) || !json.Valid(b) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if t, e := d.Token(); e != nil || t != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok || key != strings.ToLower(key) || seen[key] || d.Decode(new(json.RawMessage)) != nil {
			return false
		}
		seen[key] = true
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil
}

func (x change) run(q string, args ...any) error {
	_, err := x.tx.ExecContext(x.ctx, q, args...)
	return err
}

func (x change) row(q string, args ...any) *sql.Row { return x.tx.QueryRowContext(x.ctx, q, args...) }

func (x change) summary() (string, time.Time, error) {
	q := "SELECT name,enabled,updated_at FROM " + x.table + " WHERE id=$1"
	if x.kind == "upstream_credential" {
		q += ` AND connector_kind='general' AND kind IN ('bearer','header') AND deleted_at IS NULL`
	}
	var name, stamp string
	var enabled bool
	if err := x.row(q+x.lock, x.id).Scan(&name, &enabled, &stamp); err != nil {
		return "", time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return "", time.Time{}, err
	}
	b, _ := json.Marshal(map[string]any{"id": x.id, "name": name, "enabled": enabled, "updated_at": t.UTC()})
	return string(b), t, nil
}

func (x change) apply(b []byte, p auth.Principal, expected time.Time, correlation string) error {
	if x.sqlite {
		if err := x.run(`SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return err
		}
	}
	var one int
	err := x.row(`SELECT 1 FROM users u JOIN user_sessions s ON s.user_id=u.id WHERE u.id=$1 AND s.id=$2 AND u.auth_version=$3
 AND u.role='admin' AND u.status='active' AND NOT u.is_system AND NOT u.password_change_required AND u.deleted_at IS NULL
 AND s.revoked_at IS NULL AND s.purpose='normal' AND s.expires_at>`+x.now+x.lock, p.UserID, p.SessionID, p.AuthVersion).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return denied
	}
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
		return invalid
	}
	return x.run(`INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id)
 VALUES($1,$2,'user','admin',$3,$4,$5,$6,$7,$8)`, uuid.NewString(), p.UserID, x.action, x.kind, x.id, before, after, correlation)
}
