package console

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/account"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/catalog"
	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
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
	"github.com/oai404iao/ai_gateway/internal/provideradmin"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/report"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/scriptpreview"
	"github.com/oai404iao/ai_gateway/internal/scripts"
	"github.com/oai404iao/ai_gateway/internal/selfservice"
	"github.com/oai404iao/ai_gateway/internal/settings"
	"github.com/oai404iao/ai_gateway/internal/topology"
	"github.com/oai404iao/ai_gateway/internal/topologywrite"
	ui "github.com/oai404iao/ai_gateway/web/console"
)

type Console struct {
	config   config.Config
	origins  map[string]bool
	assets   fs.FS
	bindAuth func(*sql.DB, bool) *auth.Service
	mu       sync.Mutex
	stopping bool
	active   sync.WaitGroup
}

func (ui *Console) Stop() {
	ui.mu.Lock()
	ui.stopping = true
	ui.mu.Unlock()
}

func (ui *Console) Wait() { ui.active.Wait() }

func Prepare(c config.Config) (*Console, error) {
	origins := make(map[string]bool, len(c.Console.Origins))
	for _, raw := range c.Console.Origins {
		origin := strings.TrimSuffix(raw, "/")
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || origin != u.Scheme+"://"+u.Host || origins[origin] {
			return nil, errors.New("console allowed_origins must be distinct HTTP(S) origins without credentials or paths")
		}
		origins[origin] = true
	}
	bind, err := auth.Prepare(c.Auth)
	if err != nil {
		return nil, err
	}
	var assets fs.FS
	if c.Console.UI {
		assets = ui.Assets()
		if assets == nil {
			return nil, errors.New("console assets not built")
		}
		if _, err := fs.Stat(assets, "index.html"); err != nil {
			return nil, err
		}
	}
	return &Console{config: c, origins: origins, assets: assets, bindAuth: bind}, nil
}

func (ui *Console) Handler(db *sql.DB, sqlite bool, reload func(context.Context) error, service *relay.Service) http.Handler {
	c, origins := ui.config, ui.origins
	csrf := http.NewCrossOriginProtection()
	svc := ui.bindAuth(db, sqlite)
	m := http.NewServeMux()
	svc.Register(m)
	if reload != nil {
		publish := reload
		reload = func(ctx context.Context) error {
			ctx, cancel := routing.CompletionContext(ctx, 15*time.Second)
			defer cancel()
			err := publish(ctx)
			if err == nil {
				routing.Applied(ctx)
			}
			return err
		}
	}
	consoletools.Register(m, db, sqlite, svc)
	var diag *diagnostics.Store
	var runtime *routing.Runtime
	if service != nil {
		diag = service.Diagnostics
		runtime = service.Runtime
	}
	diag.Register(m, svc)
	onboarding.Register(m, db, sqlite, svc, reload)
	discovery.Register(m, db, sqlite, svc, reload, c.Transport.Socket)
	network.Register(m, db, sqlite, svc, reload)
	credentialwrite.Register(m, db, sqlite, svc, reload, c.Transport.Socket)
	invitations.Register(m, db, sqlite, svc, reload)
	provideradmin.Register(m, db, sqlite, svc, reload)
	for _, method := range []string{"GET", "DELETE"} {
		m.HandleFunc(method+" /console/v1/system/session-affinity/cache", func(w http.ResponseWriter, r *http.Request) {
			if _, ok := auth.RequireAdmin(w, r, svc.Authenticate); !ok {
				return
			}

			if r.URL.Query().Has("rule_name") && r.URL.Query().Get("rule_name") == "" {
				http.Error(w, "invalid rule name", 422)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			consolehttp.Write(w, 200, service.Affinity(method == "DELETE", r.URL.Query().Get("rule_name")))
		})
	}
	credentials.Register(m, db, sqlite, svc)
	account.Register(m, db, sqlite, svc)
	report.Register(m, db, sqlite, svc)
	topology.Register(m, db, sqlite, svc, runtime)
	scripts.Register(m, db, sqlite, svc, reload, scriptpreview.Handler(db, sqlite))
	identity.Register(m, db, sqlite, svc, reload)
	catalog.Register(m, db, sqlite, svc, reload)
	settings.Register(m, db, sqlite, svc, reload, service)
	topologywrite.Register(m, db, sqlite, svc, reload)
	selfservice.Register(m, db, sqlite, svc, reload)
	oauth.Register(m, db, sqlite, svc, c.Transport.Socket, reload)
	m.HandleFunc("/console/v1/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":"not_found"}`))
	})
	if assets := ui.assets; assets != nil {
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
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match, X-Provider-Authorization")
			} else {
				w.Header().Set("Access-Control-Expose-Headers", "ETag, Retry-After, X-Configuration-Outcome")
			}
		} else if csrf.Check(r) != nil {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ui.mu.Lock()
		if ui.stopping {
			ui.mu.Unlock()
			http.Error(w, "server_shutting_down", http.StatusServiceUnavailable)
			return
		}
		ui.active.Add(1)
		ui.mu.Unlock()
		defer ui.active.Done()
		r.Body = http.MaxBytesReader(w, r.Body, c.Limits.Console)
		if service != nil && service.Runtime != nil {
			r = r.WithContext(routing.WithOutcome(routing.WithRuntime(r.Context(), service.Runtime), w.Header()))
		}
		m.ServeHTTP(w, r)
	})
}
