package provideradmin

import (
	"context"
	"database/sql"
	"net/http"
	"sync"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
)

const root = "/console/v1/providers"

type object = map[string]any

type handler struct {
	db     *sql.DB
	sqlite bool
	auth   *auth.Service
	reload func(context.Context) error

	grants      authorizations
	save        sync.RWMutex
	unpublished bool
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	h := &handler{db: db, sqlite: sqlite, auth: svc, reload: reload}
	h.register(m)
}

func (h *handler) register(m *http.ServeMux) {
	m.HandleFunc("GET "+root+"/{provider}/settings", h.serve)
	m.HandleFunc("PUT "+root+"/{provider}/settings", h.serve)
	m.HandleFunc("POST "+root+"/reauth", h.serve)
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request) {
	p, admitted := auth.RequireAdmin(w, r, h.auth.Authenticate)
	if !admitted {
		return
	}

	if r.Method == http.MethodPost {
		h.reauth(w, r, p)
		return
	}
	impl, _ := builtin.From(r.Context()).Lookup(r.PathValue("provider"))
	validator, ok := impl.Provider().(provider.SettingsValidator)
	if !ok {
		consolehttp.Error(w, 422, "unsupported_operation")
		return
	}
	panel := settingsPanel{validator, impl.Descriptor()}
	if r.Method == http.MethodPut {
		h.update(w, r, p, panel)
		return
	}
	h.save.RLock()
	defer h.save.RUnlock()
	v, err := h.current(r.Context(), panel)
	if err != nil {
		consolehttp.Error(w, 500, "Console operation failed")
		return
	}
	w.Header().Set("ETag", v.tag())
	consolehttp.Write(w, 200, v)
}
