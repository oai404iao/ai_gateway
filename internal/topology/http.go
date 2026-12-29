package topology

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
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

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, runtime *routing.Runtime) {
	for _, resource := range []string{groups, accesses, channels, capabilities, profiles, rules, credentials, proxies, templates, summary, workspace} {
		handler := func(w http.ResponseWriter, r *http.Request) {
			reject := func(status int, message string) {
				consolehttp.Error(w, status, message)
			}
			if _, ok := auth.RequireAdmin(w, r, svc.Authenticate); !ok {
				return
			}

			id := r.PathValue("id")
			if id != "" {
				u, err := uuid.Parse(id)
				if err != nil {
					reject(422, "request rejected")
					return
				}
				id = u.String()
			}
			body, tag, err := read(r.Context(), db, sqlite, runtime, resource, id)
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
			consolehttp.Write(w, 200, body)
		}
		route := "GET /console/v1/" + resource
		m.HandleFunc(route, handler)
		if resource != summary && resource != workspace {
			m.HandleFunc(route+"/{id}", handler)
		}
	}
}

func read(ctx context.Context, db *sql.DB, sqlite bool, runtime *routing.Runtime, resource, id string) (any, string, error) {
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
		if err == nil {
			addDecisions(body["channels"].([]object), runtime)
		}
		return body, "", err
	}
	isWorkspace := resource == workspace
	if isWorkspace {
		resource = channels
	}
	items, err := s.list(resource, id)
	if err != nil {
		return nil, "", err
	}
	if resource == channels {
		addDecisions(items, runtime)
	}
	if id == "" {
		return items, "", nil
	}
	if len(items) == 0 {
		return nil, "", sql.ErrNoRows
	}
	if isWorkspace {
		caps, err := s.capabilities("", id)
		return object{"channel": items[0], "channel_etag": etag(items[0]), "capabilities": caps}, "", err
	}
	return items[0], etag(items[0]), nil
}

func addDecisions(items []object, runtime *routing.Runtime) {
	for _, row := range items {
		decisions := []routing.ChannelDecision{}
		if runtime != nil {
			decisions = runtime.ChannelDecisions(row["id"].(string))
		}
		row["route_decisions"] = decisions
	}
}

func etag(row object) string { return strconv.Quote(row["updated_at"].(string)) }
