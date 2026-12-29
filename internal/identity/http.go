package identity

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

type server struct {
	db     *sql.DB
	sqlite bool
	reload func(context.Context) error
}

var (
	unavailable = errors.New("write unavailable")
	invalid     = errors.New("invalid request")
	conflict    = errors.New("conflict")
)

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	s := server{db, sqlite, reload}
	for name, res := range resources {
		path := "/console/v1/" + name
		serve := func(w http.ResponseWriter, r *http.Request) {
			actor, admitted := auth.RequireAdmin(w, r, svc.Authenticate)
			if !admitted {
				return
			}
			var err error
			switch {
			case r.Method == http.MethodGet || r.Method == http.MethodHead:
				err = s.read(w, r, name)
			case name == "api-keys" && r.Method == http.MethodPost:
				err = s.createOrRevoke(w, r, actor)
			default:
				err = s.write(w, r, actor, res)
			}
			if err != nil {
				if consolehttp.RequestError(w, err) {
					return
				}
				switch {
				case errors.Is(err, unavailable):
					reject(w, 503)
				case errors.Is(err, invalid), errors.Is(err, routing.ErrInvalidConfig):
					reject(w, 422)
				case errors.Is(err, sql.ErrNoRows):
					reject(w, 404)
				case errors.Is(err, conflict), store.IsConflict(err):
					reject(w, 409)
				case errors.Is(err, auth.ErrForbidden):
					reject(w, 403)
				default:
					reject(w, 500)
				}
			}
		}
		m.HandleFunc("GET "+path, serve)
		m.HandleFunc("GET "+path+"/{id}", serve)
		if name == "users" {
			m.HandleFunc("POST "+path+"/batch", serve)
			m.HandleFunc("PATCH "+path+"/{id}", serve)
		} else {
			m.HandleFunc("POST "+path, serve)
			m.HandleFunc("PUT "+path+"/{id}", serve)
		}
		if name != "api-key-policies" {
			m.HandleFunc("DELETE "+path+"/{id}", serve)
		}
		if name == "api-keys" {
			m.HandleFunc("POST "+path+"/{id}/revoke", serve)
		}
	}
}

func reject(w http.ResponseWriter, code int) {
	consolehttp.Error(w, code, http.StatusText(code))
}

func (s server) timestamp(t time.Time) any {
	if s.sqlite {
		return t.UTC().Format(consolehttp.Micros)
	}
	return t.UTC()
}
