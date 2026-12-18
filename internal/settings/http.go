package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

const objectID = "6ed3d02b-bda1-4d85-85b9-3f9d73625001"
const getSettings = `SELECT value,updated_at FROM system_settings WHERE setting_key='forwarding_policy'`

func Ensure(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings(setting_key,value) VALUES('forwarding_policy',$1) ON CONFLICT(setting_key) DO NOTHING`, defaults)
	return err
}

type service struct {
	db           *sql.DB
	sqlite       bool
	authenticate func(*http.Request) (auth.Principal, error)
	reload       func(context.Context) error
	codex        bool
	relay        *relay.Service
	mu           sync.Mutex
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error, codexEnabled bool, runtime *relay.Service) {
	s := &service{db: db, sqlite: sqlite, authenticate: svc.Authenticate, reload: reload, codex: codexEnabled, relay: runtime}
	s.register(m)
}

func (s *service) register(m *http.ServeMux) {
	for _, pattern := range []string{"GET /console/v1/system/settings", "PATCH /console/v1/system/settings/{section}", "POST /console/v1/system/settings/{section}/reset", "POST /console/v1/system/reload", "GET /console/v1/system/load", "GET /console/v1/system/connectors"} {
		m.HandleFunc(pattern, s.handle)
	}
}

func (s *service) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	respond := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
	fail := func(status int) { respond(status, object{"error": http.StatusText(status)}) }
	p, err := s.authenticate(r)
	if errors.Is(err, auth.ErrPasswordChangeRequired) {
		fail(403)
		return
	}
	if err != nil || p.UserID == "" {
		fail(401)
		return
	}
	if p.Role != "admin" {
		fail(403)
		return
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		switch r.Pattern {
		case "GET /console/v1/system/connectors":
			respond(200, s.connectors())
		case "GET /console/v1/system/load":
			respond(200, s.load(r.Context()))
		default:
			v, tag, err := read(s.db.QueryRowContext(r.Context(), getSettings))
			if err != nil {
				fail(500)
				return
			}
			v["updated_at"] = tag
			w.Header().Set("ETag", `"`+tag+`"`)
			respond(200, v)
		}
		return
	}
	section := r.PathValue("section")
	if section != "" && sections[section] == nil {
		fail(404)
		return
	}
	var patch object
	if r.Method == "PATCH" {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 262144))
		if decoder.Decode(&patch) != nil || patch == nil || decoder.Decode(new(any)) != io.EOF {
			fail(422)
			return
		}
	}
	result, status := s.mutate(r.Context(), p, section, r.Header.Get("If-Match"), patch)
	if status != 200 {
		fail(status)
		return
	}
	respond(200, result)
}

func (s *service) connectors() []object {
	version := "devel"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		version = info.Main.Version
	}
	ops := []string{"chat_completion", "responses", "responses-ws", "web_search", "images_edit", "images_generation"}
	out := []object{{"id": "general", "built_in": true, "abi_version": 1, "version": version, "operations": ops}}
	if s.codex {
		out = append(out, object{"id": "codex", "built_in": false, "abi_version": 1, "version": "ipc-v1", "operations": ops[1:]})
	}
	return out
}

func read(row *sql.Row) (object, string, error) {
	var raw []byte
	var at any
	if err := row.Scan(&raw, &at); err != nil {
		return nil, "", err
	}
	var t time.Time
	switch v := at.(type) {
	case time.Time:
		t = v
	case string:
		var err error
		t, err = time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return nil, "", err
		}
	default:
		return nil, "", errors.New("invalid settings time")
	}
	var stored object
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, "", err
	}
	if d, ok := stored["diagnostics"].(object); ok {
		delete(d, "capture_upstream_response")
		delete(d, "max_response_body_bytes")
		delete(d, "stream_tail_bytes")
	}
	values := defaultValues()
	for k, old := range stored {
		if _, ok := values[k]; !ok {
			return nil, "", errors.New("unknown system setting")
		}
		m, isMap := values[k].(object)
		child, ok := old.(object)
		if isMap && ok {
			for name, v := range child {
				m[name] = v
			}
		} else {
			values[k] = old
		}
	}
	if !valid(values) {
		return nil, "", errors.New("invalid forwarding policy")
	}
	return values, t.UTC().Format("2006-01-02T15:04:05.000000Z"), nil
}

func change(v object, section string, patch object) bool {
	keys := sections[section]
	if patch == nil {
		d := defaultValues()
		for _, k := range keys {
			v[k] = d[k]
		}
	} else if section == "general" || section == "reliability" {
		if len(patch) != len(keys) {
			return false
		}
		for _, k := range keys {
			v[k] = patch[k]
		}
	} else {
		v[keys[0]] = patch
	}
	return valid(v)
}

func audit(v object) string {
	b, _ := json.Marshal(object{"setting_key": "forwarding_policy", "value": v})
	return string(b)
}

func (s *service) mutate(ctx context.Context, p auth.Principal, section, tag string, patch object) (object, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reload == nil {
		return nil, 503
	}
	opts := &sql.TxOptions{Isolation: sql.LevelRepeatableRead}
	if s.sqlite {
		opts = nil
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, 500
	}
	defer tx.Rollback()
	if s.sqlite {
		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return nil, 500
		}
	}
	check := `SELECT 1 FROM users WHERE id=$1 AND role='admin' AND status='active' AND deleted_at IS NULL AND auth_version=$2 AND NOT password_change_required`
	if !s.sqlite {
		check += " FOR SHARE"
	}
	var permitted int
	if err = tx.QueryRowContext(ctx, check, p.UserID, p.AuthVersion).Scan(&permitted); err == sql.ErrNoRows {
		return nil, 403
	} else if err != nil {
		return nil, 500
	}
	corr := uuid.NewString()
	resp := object{"correlation_id": corr}
	action, kind, id, before, after := "reload", "runtime_config", uuid.Nil.String(), "{}", "{}"
	if section != "" {
		if !strings.HasPrefix(tag, `"`) || !strings.HasSuffix(tag, `Z"`) {
			return nil, 422
		}
		expected, err := time.Parse(time.RFC3339Nano, tag[1:len(tag)-1])
		if err != nil {
			return nil, 422
		}
		query := getSettings
		if !s.sqlite {
			query += " FOR UPDATE"
		}
		v, actual, err := read(tx.QueryRowContext(ctx, query))
		if err != nil {
			return nil, 500
		}
		if expected.Nanosecond()%1000 != 0 || expected.Format("2006-01-02T15:04:05.000000Z") != actual {
			return nil, 409
		}
		action, kind, id, before = "update", "system_settings", objectID, audit(v)
		if !change(v, section, patch) {
			return nil, 422
		}
		after = audit(v)
		encoded, _ := json.Marshal(v)
		update := `UPDATE system_settings SET value=$1 WHERE setting_key='forwarding_policy' AND updated_at=$2`
		if s.sqlite {
			update = `UPDATE system_settings SET value=$1,updated_at=ag_now() WHERE setting_key='forwarding_policy' AND updated_at=$2`
		}
		res, err := tx.ExecContext(ctx, update, string(encoded), actual)
		if err != nil {
			return nil, 500
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return nil, 409
		}
		resp["id"] = id
	}
	if err = routing.Validate(ctx, tx, s.sqlite); err != nil {
		return nil, 422
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id) VALUES($1,$2,'user','admin',$3,$4,$5,$6,$7,$8)`, uuid.NewString(), p.UserID, action, kind, id, before, after, corr)
	if err != nil {
		return nil, 500
	}
	if err = tx.Commit(); err != nil {
		return nil, 500
	}
	publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if s.reload(publish) != nil {
		return nil, 503
	}
	return resp, 200
}
