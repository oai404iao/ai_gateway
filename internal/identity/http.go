package identity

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
)

type server struct {
	db     *sql.DB
	sqlite bool
	reload func(context.Context) error
}

const stamp = "2006-01-02T15:04:05.000000Z"

var (
	invalid   = errors.New("invalid request")
	conflict  = errors.New("conflict")
	forbidden = errors.New("forbidden")
)

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	s := server{db, sqlite, reload}
	for _, resource := range []string{"users", "user-groups", "api-key-policies", "api-keys"} {
		path := "/console/v1/" + resource
		serve := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			actor, err := svc.Authenticate(r)
			if errors.Is(err, auth.ErrPasswordChangeRequired) {
				reject(w, 403)
				return
			}
			if err != nil {
				reject(w, 401)
				return
			}
			if actor.Role != "admin" {
				reject(w, 403)
				return
			}
			if r.Method == http.MethodPost {
				err = s.mutate(w, r, actor)
			} else {
				err = s.read(w, r, resource)
			}
			if err != nil {
				switch {
				case errors.Is(err, invalid):
					reject(w, 422)
				case errors.Is(err, sql.ErrNoRows):
					reject(w, 404)
				case errors.Is(err, conflict):
					reject(w, 409)
				case errors.Is(err, forbidden):
					reject(w, 403)
				default:
					reject(w, 500)
				}
			}
		}
		m.HandleFunc("GET "+path, serve)
		m.HandleFunc("GET "+path+"/{id}", serve)
		if resource == "api-keys" {
			m.HandleFunc("POST "+path, serve)
			m.HandleFunc("POST "+path+"/{id}/revoke", serve)
		}
	}
}

func reject(w http.ResponseWriter, code int) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(code)})
}

func validID(id string) bool { u, err := uuid.Parse(id); return err == nil && u.String() == id }

func (s server) timestamp(t time.Time) any {
	if s.sqlite {
		return t.UTC().Format(stamp)
	}
	return t.UTC()
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" || len(r.Header.Values("Content-Type")) != 1 || strings.TrimSpace(r.Header.Get("Content-Encoding")) != "" {
		return invalid
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 262144))
	if err != nil || !utf8.Valid(raw) {
		return invalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return invalid
	}
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		if err != nil || !ok || name != strings.ToLower(name) || seen[name] || d.Decode(new(json.RawMessage)) != nil {
			return invalid
		}
		seen[name] = true
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return invalid
	}
	return nil
}
