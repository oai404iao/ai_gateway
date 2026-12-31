package scripts

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

const (
	collection    = "/console/v1/transforms/scripts"
	detail        = collection + "/{id}"
	versions      = detail + "/versions"
	versionDetail = versions + "/{version}"
	active        = detail + "/active-version"
	bindings      = "/console/v1/routing/capabilities/{id}/scripts"
)

type object = map[string]any

type service struct {
	db     *sql.DB
	sqlite bool
	reload func(context.Context) error
}

var (
	invalid  = errors.New("invalid script request")
	conflict = errors.New("configuration changed")
)

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error, preview http.HandlerFunc) {
	s := service{db, sqlite, reload}
	m.HandleFunc("POST /console/v1/transforms/script-previews", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.RequireAdmin(w, r, svc.Authenticate); ok {
			preview(w, r)
		}
	})
	register := func(method, path string) {
		m.HandleFunc(method+" "+path, func(w http.ResponseWriter, r *http.Request) {
			user, ok := auth.RequireAdmin(w, r, svc.Authenticate)
			if !ok {
				return
			}
			id := r.PathValue("id")
			if path != collection && !consolehttp.ValidID(id) {
				reject(w, invalid)
				return
			}
			status := 200
			var result any
			var stamp string
			var err error
			if method == "GET" {
				result, stamp, err = s.read(r, path, id)
			} else {
				dryRun := false
				if path == versions && r.URL.RawQuery != "" {
					q, parseErr := url.ParseQuery(r.URL.RawQuery)
					if parseErr != nil || len(q) != 1 || len(q["dry_run"]) != 1 || (q.Get("dry_run") != "true" && q.Get("dry_run") != "false") {
						reject(w, invalid)
						return
					}
					dryRun = q.Get("dry_run") == "true"
				}
				if method == "POST" && !dryRun {
					status = 201
				}
				result, stamp, err = s.write(r, path, id, user, dryRun)
			}
			if stamp != "" {
				w.Header().Set("ETag", strconv.Quote(stamp))
			}
			if err != nil {
				reject(w, err)
				return
			}
			consolehttp.Write(w, status, result)
		})
	}
	for _, path := range []string{collection, detail, versions, versionDetail, bindings} {
		register("GET", path)
	}
	register("POST", collection)
	register("PUT", detail)
	register("POST", versions)
	register("PUT", active)
	register("PUT", bindings)
}

func reject(w http.ResponseWriter, err error) {
	var js *quickjs.Error
	switch {
	case consolehttp.RequestError(w, err):
	case errors.Is(err, sql.ErrNoRows):
		consolehttp.Error(w, 404, "not found")
	case errors.Is(err, auth.ErrForbidden):
		consolehttp.Error(w, 403, "forbidden")
	case errors.Is(err, conflict), store.IsConflict(err):
		consolehttp.Error(w, 409, "configuration changed")
	case errors.Is(err, routing.ErrPending):
		consolehttp.Error(w, 503, "committed; reload failed")
	case errors.Is(err, routing.ErrUnknown):
		consolehttp.Error(w, 503, "commit outcome unknown")
	case errors.Is(err, quickjs.ErrBusy):
		consolehttp.Error(w, 503, "script_busy")
	case errors.As(err, &js):
		consolehttp.Write(w, 422, object{"error": err.Error(), "stage": js.Stage, "path": js.Path, "line": js.Line, "column": js.Column})
	case errors.Is(err, invalid):
		consolehttp.Error(w, 422, err.Error())
	default:
		consolehttp.Error(w, 500, "Console operation failed")
	}
}
