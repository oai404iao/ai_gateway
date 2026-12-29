package relay_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/settings"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/topologywrite"
)

func TestConcurrentTimeoutWrites(t *testing.T) {
	t.Parallel()
	if os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES") == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	for _, headMS := range []int{4000, 4500} {
		t.Run(fmt.Sprintf("head_%dms", headMS), func(t *testing.T) {
			const base = "http://127.0.0.1:1"
			db, raw := testutil.ParityDB(t, base, "chat_completion")
			s := &relay.Service{DB: db, Runtime: new(routing.Runtime)}
			ctx := routing.WithRuntime(t.Context(), s.Runtime)
			gateway := s.Handler()
			defer s.Close()
			a, token := loginAdmin(t, s)
			m := http.NewServeMux()
			settings.Register(m, db, false, a, s.Reload, s)
			topologywrite.Register(m, db, false, a, s.Reload)
			call := func(method, path, tag, body string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				r := httptest.NewRequestWithContext(routing.WithOutcome(ctx, w.Header()), method, "/console/v1/"+path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("If-Match", tag)
				r.Header.Set("Content-Type", "application/json")
				m.ServeHTTP(w, r)
				return w
			}
			patch := func(seconds int) *httptest.ResponseRecorder {
				tag := call("GET", "system/settings", "", "").Header().Get("ETag")
				body := fmt.Sprintf(`{"maintenance_transport":"go","connect_timeout_seconds":%d,"response_header_timeout_seconds":30,"images_response_header_timeout_seconds":300,"standalone_web_search_response_header_timeout_seconds":300,"stream_idle_timeout_seconds":90}`, seconds)
				return call("PATCH", "system/settings/upstream", tag, body)
			}
			if code := patch(3).Code; code != 200 {
				t.Fatal("initial settings", code)
			}

			// Only the original group with the responses route is granted to the fixture key.
			id := uuid.NewString()
			_, err := db.Exec(strings.NewReplacer("@id", id, "@base", base, "@version", accessVersion).Replace(`
 INSERT INTO routing_groups(id,name,enabled) VALUES('@id','isolated',true);
 INSERT INTO upstream_accesses(id,name,provider_kind,base_url,enabled,response_header_timeout_ms,updated_at) VALUES('@id','isolated','general','@base',true,5000,'@version');
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) SELECT '@id','@id','@id',id,'isolated',true FROM upstream_credentials;
 UPDATE channel_capabilities SET channel_id='@id',updated_at=now() WHERE operation='chat_completion'`))
			check(t, err)
			check(t, s.Reload(ctx))
			before := s.Runtime.Status().Revision
			body := fmt.Sprintf(`{"name":"isolated","enabled":true,"provider_kind":"general","base_url":%q,"response_header_timeout_ms":%d}`, base, headMS)

			// Hold PATCH on its own policy row while PUT updates the inherited route.
			block, err := db.Begin()
			check(t, err)
			defer block.Rollback()
			var pid int
			check(t, block.QueryRow(`SELECT pg_backend_pid() FROM system_settings WHERE setting_key='forwarding_policy' FOR UPDATE`).Scan(&pid))
			patched := make(chan *httptest.ResponseRecorder, 1)
			go func() { patched <- patch(4) }()
			awaitBackground(t, func() bool {
				var waiting bool
				check(t, db.QueryRow(`SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting))
				return waiting
			})
			put := call("PUT", "routing/accesses/"+id, `"`+accessVersion+`"`, body)
			check(t, block.Rollback())
			updated := <-patched
			committed := func(w *httptest.ResponseRecorder) bool {
				return w.Code == 200 || w.Code == 503 && w.Header().Get("X-Configuration-Outcome") == "pending"
			}

			var connect, head int
			check(t, db.QueryRow(`SELECT value->'upstream'->>'connect_timeout_seconds',response_header_timeout_ms
 FROM system_settings CROSS JOIN upstream_accesses WHERE setting_key='forwarding_policy' AND id=$1 AND connect_timeout_ms IS NULL`, id).Scan(&connect, &head))
			published := s.Runtime.Status()
			reload := s.Reload(ctx)
			p := s.Runtime.Status()
			r := httptest.NewRequestWithContext(ctx, "GET", "/v1/models", nil)
			r.Header.Set("Authorization", "Bearer local-parity-only")
			w := httptest.NewRecorder()
			gateway.ServeHTTP(w, r)
			check(t, db.Close())
			cold, err := store.Open(t.Context(), raw)
			check(t, err)
			defer cold.Close()
			startup := new(routing.Runtime).Reload(t.Context(), cold, false)
			t.Logf("PATCH=%d PUT=%d connect=%ds head=%dms revision=%d applied=%d reload=%v available=%t models=%d cold=%v", updated.Code, put.Code, connect, head, published.Revision, published.Applied, reload, p.Available, w.Code, startup)
			if !committed(updated) || !committed(put) || connect != 4 || head != headMS || p.Revision != before+2 {
				t.Fatal("expected both timeout changes to commit")
			}
			if updated.Code == 200 && put.Code == 200 && !published.Available {
				t.Fatal("successful writes left the configuration unavailable")
			}
			if reload != nil || !p.Available || p.Revision != p.Applied || w.Code != 200 || !strings.Contains(w.Body.String(), "client-model") || startup != nil {
				t.Fatal("independent timeouts must be publishable and survive restart")
			}
		})
	}
}
