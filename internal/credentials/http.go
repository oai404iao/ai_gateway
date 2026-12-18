package credentials

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
)

const adminPath = "/console/v1/routing/upstream-credentials/codex"
const ownPath = "/console/v1/me/codex-quotas"

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service) {
	for _, route := range []struct {
		path         string
		own, history bool
	}{
		{adminPath, false, false}, {adminPath + "/{id}", false, false}, {adminPath + "/{id}/quota/windows", false, true},
		{ownPath, true, false}, {ownPath + "/{id}/windows", true, true},
	} {
		m.HandleFunc("GET "+route.path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			reject := func(code int, msg string) {
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
			}
			principal, err := svc.Authenticate(r)
			switch {
			case errors.Is(err, auth.ErrPasswordChangeRequired):
				reject(403, "password_change_required")
				return
			case err != nil:
				reject(401, "unauthorized")
				return
			case !route.own && principal.Role != "admin":
				reject(403, "forbidden")
				return
			}
			id := r.PathValue("id")
			if id != "" {
				u, err := uuid.Parse(id)
				if err != nil {
					reject(400, "request rejected")
					return
				}
				id = u.String()
			}
			limit := 0
			if route.history {
				limit = 100
				if values, provided := r.URL.Query()["limit"]; provided {
					limit, err = strconv.Atoi(values[0])
					if err != nil || len(values) != 1 || limit < 1 || limit > 500 {
						reject(422, "request rejected")
						return
					}
				}
			}
			var userID string
			if route.own {
				userID = principal.UserID
			}
			result, tag, err := read(r.Context(), db, sqlite, userID, id, limit)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				reject(404, "not found")
				return
			case err != nil:
				reject(500, "Console operation failed")
				return
			}
			if tag != "" {
				w.Header().Set("ETag", strconv.Quote(tag))
			}
			_ = json.NewEncoder(w).Encode(result)
		})
	}
}
