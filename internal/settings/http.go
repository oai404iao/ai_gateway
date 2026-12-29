package settings

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

const objectID = "6ed3d02b-bda1-4d85-85b9-3f9d73625001"
const getSettings = `SELECT value,updated_at FROM system_settings WHERE setting_key='forwarding_policy'`

type object = map[string]any

type service struct {
	db           *sql.DB
	sqlite       bool
	authenticate func(*http.Request) (auth.Principal, error)
	reload       func(context.Context) error

	relay *relay.Service
	mu    sync.Mutex
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error, runtime *relay.Service) {
	s := &service{db: db, sqlite: sqlite, authenticate: svc.Authenticate, reload: reload, relay: runtime}
	s.register(m)
}

func (s *service) register(m *http.ServeMux) {
	for _, pattern := range []string{"GET /console/v1/system/settings", "PATCH /console/v1/system/settings/{section}", "POST /console/v1/system/settings/{section}/reset", "POST /console/v1/system/reload", "GET /console/v1/system/load", "GET /console/v1/system/providers"} {
		m.HandleFunc(pattern, s.handle)
	}
}

func (s *service) handle(w http.ResponseWriter, r *http.Request) {
	fail := func(status int) { consolehttp.Error(w, status, http.StatusText(status)) }
	p, admitted := auth.RequireAdmin(w, r, s.authenticate)
	if !admitted {
		return
	}

	if r.Method == "GET" || r.Method == "HEAD" {
		switch r.Pattern {
		case "GET /console/v1/system/providers":
			consolehttp.Write(w, 200, providers(builtin.From(r.Context())))
		case "GET /console/v1/system/load":
			consolehttp.Write(w, 200, s.load(r.Context()))
		default:
			v, tag, err := read(s.db.QueryRowContext(r.Context(), getSettings))
			if err != nil {
				fail(500)
				return
			}
			v["updated_at"] = tag
			w.Header().Set("ETag", `"`+tag+`"`)
			consolehttp.Write(w, 200, v)
		}
		return
	}
	section := r.PathValue("section")
	if section != "" && !forwarding.KnownSection(section) {
		fail(404)
		return
	}
	var expected time.Time
	if section != "" {
		var ok bool
		expected, ok = consolehttp.IfMatch(r)
		if !ok {
			fail(422)
			return
		}
	}
	var patch object
	if r.Method == "PATCH" {
		raw, err := consolehttp.Body(r, consolehttp.BodyLimit)
		if consolehttp.RequestError(w, err) {
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if !jsontext.Value(raw).IsValid() || decoder.Decode(&patch) != nil || patch == nil {
			fail(422)
			return
		}
	}
	result, status := s.mutate(r.Context(), p, section, expected, patch)
	if status != 200 {
		fail(status)
		return
	}
	consolehttp.Write(w, 200, result)
}

func providers(reg *provider.Registry) []object {
	views := []object{}
	for _, d := range reg.List() {
		p, _ := reg.Lookup(d.ID)
		_, oauth := p.Provider().(provider.OAuth)
		_, read := p.Provider().(provider.QuotaReader)
		_, reset := p.Provider().(provider.QuotaResetter)
		_, discovery := p.Provider().(provider.ModelDiscovery)
		_, importer := p.Provider().(provider.CredentialImporter)
		_, settings := p.Provider().(provider.SettingsValidator)
		specs := object{}
		ops, kinds := []string{}, []string{}
		anonymous := false
		for op, spec := range d.Operations {
			ops = append(ops, op)
			kinds = append(kinds, spec.Credentials...)
			anonymous = anonymous || spec.Anonymous
			specs[op] = object{"credential_kinds": append([]string{}, spec.Credentials...), "allow_anonymous": spec.Anonymous, "stream": spec.Stream}
		}
		slices.Sort(ops)
		slices.Sort(kinds)
		views = append(views, object{
			"id": d.ID, "display_name": d.DisplayName, "built_in": true, "default_base": d.DefaultBase,
			"operations": ops, "operation_specs": specs, "credential_kinds": slices.Compact(kinds), "allow_anonymous": anonymous,
			"capabilities": object{"oauth": oauth, "quota_read": read, "quota_reset": reset, "model_discovery": discovery, "credential_import": importer, "settings": settings},
		})
	}
	return views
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
	_, values, err := forwarding.Parse(raw)
	return values, t.UTC().Format(consolehttp.Micros), err
}

func auditSettings(v object) string {
	b, _ := json.Marshal(object{"setting_key": "forwarding_policy", "value": v})
	return string(b)
}

func (s *service) mutate(ctx context.Context, p auth.Principal, section string, expected time.Time, patch object) (object, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reload == nil {
		return nil, 503
	}
	opts := &sql.TxOptions{Isolation: sql.LevelRepeatableRead}
	if s.sqlite {
		opts = nil
	}
	if section != "" {
		routing.Writing(ctx)
	}
	write, err := routing.BeginConditionalWrite(ctx, s.db, opts, section != "")
	if err != nil {
		return nil, 500
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	if s.sqlite {
		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return nil, 500
		}
	}
	if err := auth.CheckAdmin(ctx, tx, s.sqlite, p, auth.ShareAdmin); errors.Is(err, auth.ErrForbidden) {
		return nil, 403
	} else if err != nil {
		return nil, 500
	}
	corr := uuid.NewString()
	resp := object{"correlation_id": corr}
	action, kind, id, before, after := "reload", "runtime_config", uuid.Nil.String(), "{}", "{}"
	if section != "" {
		query := getSettings
		if !s.sqlite {
			query += " FOR UPDATE"
		}
		v, actual, err := read(tx.QueryRowContext(ctx, query))
		if err != nil {
			return nil, 500
		}
		if expected.Nanosecond()%1000 != 0 || expected.Format(consolehttp.Micros) != actual {
			return nil, 409
		}
		action, kind, id, before = "update", "system_settings", objectID, auditSettings(v)
		if !forwarding.Replace(v, section, patch) {
			return nil, 422
		}
		after = auditSettings(v)
		encoded, _ := json.Marshal(v)
		update := `UPDATE system_settings SET value=$1 WHERE setting_key='forwarding_policy' AND updated_at=$2`
		if s.sqlite {
			update = `UPDATE system_settings SET value=$1,updated_at=ag_now() WHERE setting_key='forwarding_policy' AND updated_at=$2`
		}
		res, err := tx.ExecContext(ctx, update, string(encoded), actual)
		if err != nil {
			return nil, 500
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, 500
		}
		if n != 1 {
			return nil, 409
		}
		resp["id"] = id
	}
	if err = routing.Validate(ctx, tx, s.sqlite); err != nil {
		if !errors.Is(err, routing.ErrInvalidConfig) {
			return nil, 500
		}
		return nil, 422
	}
	err = audit.Insert(ctx, tx, audit.Entry{
		Actor:  audit.User(p.UserID, p.Role),
		Action: action, ObjectType: kind, ObjectID: id,
		CorrelationID: corr,
		Before:        before, After: after,
	})
	if err != nil {
		return nil, 500
	}
	commit := tx.Commit
	if section != "" {
		commit = func() error { return routing.Commit(ctx, write) }
	}
	if err = commit(); err != nil {
		return nil, 500
	}
	publish, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	if s.reload(publish) != nil {
		return nil, 503
	}
	return resp, 200
}
