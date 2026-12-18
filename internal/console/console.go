package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/account"
	"github.com/oai404iao/ai_gateway/internal/adminwrite"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/catalog"
	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/consoletools"
	"github.com/oai404iao/ai_gateway/internal/credentials"
	"github.com/oai404iao/ai_gateway/internal/credentialwrite"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/discovery"
	"github.com/oai404iao/ai_gateway/internal/identity"
	"github.com/oai404iao/ai_gateway/internal/invitations"
	"github.com/oai404iao/ai_gateway/internal/network"
	"github.com/oai404iao/ai_gateway/internal/oauth"
	"github.com/oai404iao/ai_gateway/internal/onboarding"
	"github.com/oai404iao/ai_gateway/internal/pluginadmin"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/report"
	"github.com/oai404iao/ai_gateway/internal/selfservice"
	"github.com/oai404iao/ai_gateway/internal/settings"
	"github.com/oai404iao/ai_gateway/internal/topology"
	"github.com/oai404iao/ai_gateway/internal/topologywrite"
	ui "github.com/oai404iao/ai_gateway/web/console"
)

func Handler(db *sql.DB, sqlite bool, c config.Config, client *connector.Client, reload func(context.Context) error, service *relay.Service) (http.Handler, error) {
	origins := make(map[string]bool, len(c.Console.Origins))
	for _, raw := range c.Console.Origins {
		origin := strings.TrimSuffix(raw, "/")
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || origin != u.Scheme+"://"+u.Host || origins[origin] {
			return nil, errors.New("console allowed_origins must be distinct HTTP(S) origins without credentials or paths")
		}
		origins[origin] = true
	}
	csrf := http.NewCrossOriginProtection()
	svc, e := auth.New(db, sqlite, c.Auth)
	if e != nil {
		return nil, e
	}
	m := http.NewServeMux()
	svc.Register(m)
	consoletools.Register(m, db, sqlite, svc)
	var diag *diagnostics.Store
	if service != nil {
		diag = service.Diagnostics
	}
	diag.Register(m, svc)
	onboarding.Register(m, db, sqlite, svc, reload)
	discovery.Register(m, db, sqlite, svc, reload, client)
	network.Register(m, db, sqlite, svc, reload)
	credentialwrite.Register(m, db, sqlite, svc, reload, client)
	adminwrite.Register(m, db, sqlite, svc, reload)
	invitations.Register(m, db, sqlite, svc, reload)
	pluginadmin.Register(m, db, sqlite, svc, reload, client)
	for _, method := range []string{"GET", "DELETE"} {
		m.HandleFunc(method+" /console/v1/system/session-affinity/cache", func(w http.ResponseWriter, r *http.Request) {
			p, err := svc.Authenticate(r)
			if err != nil {
				http.Error(w, "unauthorized", 401)
				return
			}
			if p.Role != "admin" {
				http.Error(w, "forbidden", 403)
				return
			}
			if r.URL.Query().Has("rule_name") && r.URL.Query().Get("rule_name") == "" {
				http.Error(w, "invalid rule name", 422)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(service.Affinity(method == "DELETE", r.URL.Query().Get("rule_name")))
		})
	}
	credentials.Register(m, db, sqlite, svc)
	account.Register(m, db, sqlite, svc)
	report.Register(m, db, sqlite, svc)
	topology.Register(m, db, sqlite, svc)
	identity.Register(m, db, sqlite, svc, reload)
	catalog.Register(m, db, sqlite, svc, reload)
	settings.Register(m, db, sqlite, svc, reload, c.Plugin.Path != "", service)
	topologywrite.Register(m, db, sqlite, svc, reload)
	selfservice.Register(m, db, sqlite, svc, reload)
	oauth.Register(m, db, sqlite, svc, client, reload)
	m.HandleFunc("/console/v1/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":"not_found"}`))
	})
	if c.Console.UI {
		assets := ui.Assets()
		if assets == nil {
			return nil, errors.New("console assets not built")
		}
		if _, e := fs.Stat(assets, "index.html"); e != nil {
			return nil, e
		}
		files := http.FileServerFS(assets)
		m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/console/v1") || r.Method != "GET" && r.Method != "HEAD" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			p := strings.TrimPrefix(r.URL.Path, "/")
			if st, e := fs.Stat(assets, p); e != nil || st.IsDir() {
				r.URL.Path = "/"
			} else if strings.HasPrefix(p, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/console/v1/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:")
		w.Header().Add("Vary", "Origin, Access-Control-Request-Method, Access-Control-Request-Headers")
		origin := r.Header.Get("Origin")
		if len(r.Header.Values("Origin")) > 1 {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		if origins[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			if r.Method == "OPTIONS" {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match, X-Plugin-Authorization")
			} else {
				w.Header().Set("Access-Control-Expose-Headers", "ETag, Retry-After")
			}
		} else if csrf.Check(r) != nil {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, c.Limits.Console)
		m.ServeHTTP(w, r)
	}), nil
}
