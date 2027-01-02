package credentials

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

const base = "/console/v1/routing/upstream-credentials"
const adminPath = base + "/oauth"
const quotaPath = base + "/{id}/{resource}"
const historyPath = base + "/{id}/quota/history"
const ownPath = "/console/v1/me/quotas"

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service) {
	for _, route := range []struct {
		path         string
		own, history bool
	}{
		// A literal /{id}/quota conflicts with /oauth/{id} in ServeMux.
		{quotaPath, false, false}, {historyPath, false, true},
		{adminPath, false, false}, {adminPath + "/{id}", false, false},
		{ownPath, true, false}, {ownPath + "/{id}/history", true, true},
	} {
		generic := route.path == quotaPath || route.path == historyPath
		require := auth.RequireSession
		if !route.own {
			require = auth.RequireAdmin
		}
		m.HandleFunc("GET "+route.path, func(w http.ResponseWriter, r *http.Request) {
			if route.path == quotaPath && r.PathValue("resource") != "quota" {
				consolehttp.Error(w, 404, "not found")
				return
			}
			principal, admitted := require(w, r, svc.Authenticate)
			if !admitted {
				return
			}
			var err error
			id := r.PathValue("id")
			if id != "" {
				u, err := uuid.Parse(id)
				if err != nil {
					if generic {
						consolehttp.Error(w, 422, "invalid_id")
					} else {
						consolehttp.Error(w, 422, "request rejected")
					}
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
						consolehttp.Error(w, 422, "request rejected")
						return
					}
				}
			}
			var userID string
			if route.own {
				userID = principal.UserID
			}
			var result any
			var tag string
			if generic {
				result, err = readQuota(r.Context(), db, sqlite, id, limit)
			} else {
				result, tag, err = read(r.Context(), db, sqlite, userID, id, limit)
			}
			switch {
			case errors.Is(err, errUnsupported):
				consolehttp.Error(w, 422, "unsupported_operation")
				return
			case errors.Is(err, sql.ErrNoRows):
				consolehttp.Error(w, 404, "not found")
				return
			case err != nil:
				consolehttp.Error(w, 500, "Console operation failed")
				return
			}
			if tag != "" {
				w.Header().Set("ETag", strconv.Quote(tag))
			}
			consolehttp.Write(w, 200, result)
		})
	}
}
