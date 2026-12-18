package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
)

const (
	groups       = "routing/groups"
	accesses     = "routing/accesses"
	channels     = "routing/logical-channels"
	capabilities = "routing/capabilities"
	profiles     = "routing/profiles"
	rules        = "routing/operation-rules"
	credentials  = "routing/upstream-credentials"
	proxies      = "network/proxies"
	templates    = "transforms/templates"
	summary      = "routing/topology-summary"
	workspace    = channels + "/{id}/workspace"
)

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service) {
	for _, resource := range []string{groups, accesses, channels, capabilities, profiles, rules, credentials, proxies, templates, summary, workspace} {
		handler := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			reject := func(status int, message string) {
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
			}
			p, err := svc.Authenticate(r)
			switch {
			case errors.Is(err, auth.ErrPasswordChangeRequired):
				reject(403, "password_change_required")
				return
			case err != nil:
				reject(401, "unauthorized")
				return
			case p.Role != "admin":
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
			body, tag, err := read(r.Context(), db, sqlite, resource, id)
			if errors.Is(err, sql.ErrNoRows) {
				reject(404, "not found")
				return
			}
			if err != nil {
				reject(500, "Console operation failed")
				return
			}
			if tag != "" {
				w.Header().Set("ETag", tag)
			}
			_ = json.NewEncoder(w).Encode(body)
		}
		route := "GET /console/v1/" + resource
		m.HandleFunc(route, handler)
		if resource != summary && resource != workspace {
			m.HandleFunc(route+"/{id}", handler)
		}
	}
}

func read(ctx context.Context, db *sql.DB, sqlite bool, resource, id string) (any, string, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if !sqlite {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	s := snapshot{ctx, tx, sqlite}
	if resource == summary {
		body, err := s.summary()
		return body, "", err
	}
	if resource == workspace {
		items, err := s.list(channels, id)
		if err != nil {
			return nil, "", err
		}
		if len(items) == 0 {
			return nil, "", sql.ErrNoRows
		}
		caps, err := s.capabilities("", id)
		return object{"channel": items[0], "channel_etag": etag(items[0]), "capabilities": caps}, "", err
	}
	items, err := s.list(resource, id)
	if err != nil {
		return nil, "", err
	}
	if id == "" {
		return items, "", nil
	}
	if len(items) == 0 {
		return nil, "", sql.ErrNoRows
	}
	return items[0], etag(items[0]), nil
}

func etag(row object) string { return strconv.Quote(row["updated_at"].(string)) }
