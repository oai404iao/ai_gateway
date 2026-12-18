package pluginadmin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"sync"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/connector"
)

const root = "/console/v1/plugins"

type object = map[string]any

type control interface {
	Digest() string
	Control(context.Context, string, any, any) error
}

type handler struct {
	db          *sql.DB
	sqlite      bool
	auth        *auth.Service
	reload      func(context.Context) error
	child       control
	grants      authorizations
	save        sync.RWMutex
	unpublished bool
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error, client *connector.Client) {
	h := &handler{db: db, sqlite: sqlite, auth: svc, reload: reload}
	if client != nil {
		h.child = client
	}
	h.register(m)
}

func (h *handler) register(m *http.ServeMux) {
	for _, pattern := range []string{"GET " + root, "GET " + root + "/{id}", "GET " + root + "/{id}/settings", "GET " + root + "/{id}/workspace", "POST " + root + "/reauth", "PUT " + root + "/{id}/settings"} {
		m.HandleFunc(pattern, h.serve)
	}
}

func write(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func reject(w http.ResponseWriter, status int, msg string) { write(w, status, object{"error": msg}) }

func decode(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" {
		reject(w, 415, "request rejected")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		reject(w, 422, "request rejected")
		return false
	}
	return true
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	p, err := h.auth.Authenticate(r)
	switch {
	case errors.Is(err, auth.ErrPasswordChangeRequired):
		reject(w, 403, "password_change_required")
		return
	case err != nil:
		reject(w, 401, "unauthorized")
		return
	case p.Role != "admin":
		reject(w, 403, "forbidden")
		return
	}
	if r.Method == http.MethodPost {
		h.reauth(w, r, p)
		return
	}
	id := r.PathValue("id")
	if id != "" && id != "general" && (id != "codex" || h.child == nil) {
		reject(w, 404, "not found")
		return
	}
	if r.Method == http.MethodPut {
		if id != "codex" {
			reject(w, 404, "not found")
			return
		}
		h.update(w, r, p)
		return
	}
	general := plugin{ID: "general", BuiltIn: true, Enabled: true, Status: "active", Artifacts: []any{}}
	current := general
	var settings *view
	if h.child != nil && id != "general" {
		h.save.RLock()
		current, settings, err = h.current(r.Context())
		h.save.RUnlock()
		if err != nil {
			reject(w, 500, "Console operation failed")
			return
		}
	}
	if id == "" {
		list := []plugin{general}
		if h.child != nil {
			list = append(list, current)
		}
		write(w, 200, list)
		return
	}
	switch r.Pattern {
	case "GET " + root + "/{id}/workspace":
		var settingsTag any
		if settings != nil {
			settingsTag = settings.tag()
		}
		write(w, 200, object{"plugin": current, "plugin_etag": current.tag(), "settings": settings, "settings_etag": settingsTag})
	case "GET " + root + "/{id}/settings":
		if settings == nil {
			if current.Status == "unavailable" {
				reject(w, 503, "plugin_unavailable")
			} else {
				reject(w, 404, "not found")
			}
			return
		}
		w.Header().Set("ETag", settings.tag())
		write(w, 200, settings)
	default:
		w.Header().Set("ETag", current.tag())
		write(w, 200, current)
	}
}
