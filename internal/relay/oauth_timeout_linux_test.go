package relay_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/oauth"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/settings"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/topologywrite"
)

type timeoutProvider struct {
	providertest.Provider
	op string
}

func (p timeoutProvider) Descriptor() provider.Descriptor {
	d := p.Provider.Descriptor()
	d.Operations[p.op] = d.Operations["responses"]
	return d
}

func TestOAuthRefreshTimeouts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		op     string
		headMS int
	}{{"chat_completion", 6000}, {"images_generation", 7000}, {"web_search", 8000}} {
		t.Run(tc.op, func(t *testing.T) { checkRefreshTimeouts(t, tc.op, tc.headMS) })
	}
}

func checkRefreshTimeouts(t *testing.T, op string, headMS int) {
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		io.WriteString(w, `{"access_token":"rotated","refresh_token":"next","workspace_id":"A","expires_in":3600}`)
	}))
	defer up.Close()
	ctx := provider.WithRegistry(t.Context(), builtin.New(timeoutProvider{providertest.Provider{Base: up.URL}, op}))
	db, raw := testutil.ParityDB(t, up.URL, op)
	s := &relay.Service{DB: db, SQLite: strings.HasPrefix(raw, "sqlite:"), Runtime: new(routing.Runtime)}
	ctx = routing.WithRuntime(ctx, s.Runtime)
	gateway := s.Handler()
	defer s.Close()
	a, token := loginAdmin(t, s)
	m := http.NewServeMux()
	settings.Register(m, db, s.SQLite, a, s.Reload, s)
	oauth.Register(m, db, s.SQLite, a, "", s.Reload)
	topologywrite.Register(m, db, s.SQLite, a, s.Reload)
	call := func(method, path, tag, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("If-Match", tag)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		return w
	}
	const policy = "system/settings"
	get := func() *httptest.ResponseRecorder { return call("GET", policy, "", "") }
	patch := func(tag string, seconds int) int {
		body := fmt.Sprintf(`{"maintenance_transport":"go","connect_timeout_seconds":%d,"response_header_timeout_seconds":6,"images_response_header_timeout_seconds":7,"standalone_web_search_response_header_timeout_seconds":8,"stream_idle_timeout_seconds":90}`, seconds)
		return call("PATCH", policy+"/upstream", tag, body).Code
	}
	if code := patch(get().Header().Get("ETag"), 3); code != 200 {
		t.Fatal("initial policy", code)
	}

	id := addTimeoutBinding(t, s, up.URL)
	check(t, s.Reload(ctx))
	route := [2]string{op, "client-model"}
	before := get()
	tag := before.Header().Get("ETag")
	rejectZero := func() {
		t.Helper()
		update := patch(tag, 0)
		after := get()
		unchanged := after.Code == 200 && tag != "" && after.Header().Get("ETag") == tag && after.Body.String() == before.Body.String()
		if update != 422 || !unchanged {
			t.Fatal("invalid policy was not rejected atomically", update)
		}
	}
	rejectZero()

	done := make(chan int, 1)
	go func() {
		defer close(done)
		done <- call("POST", "routing/upstream-credentials/"+providertest.Kind+"/"+id+"/refresh", "", "").Code
	}()
	defer func() { resume(); <-done }()
	select {
	case <-entered:
	case code := <-done:
		t.Fatalf("refresh did not reach upstream: %d", code)
	}
	var state string
	check(t, db.QueryRow(`SELECT refresh_state FROM oauth_credentials`).Scan(&state))
	if view := s.Runtime.View(); state != "uncertain" || view == nil || view.Routes[route] != nil {
		t.Fatal("expected publication without the refreshing route")
	}
	rejectZero()
	if code := patch(tag, 5); code != 200 {
		t.Fatal("valid policy", code)
	}
	access := func(ms int) int {
		body := fmt.Sprintf(`{"name":"subscription","enabled":true,"provider_kind":%q,"base_url":%q,"connect_timeout_ms":%d}`, providertest.Kind, up.URL, ms)
		return call("PUT", "routing/accesses/"+id, `"`+accessVersion+`"`, body).Code
	}
	if code := access(0); code != 422 {
		t.Fatal("zero connect timeout", code)
	}
	if code := access(10000); code != 200 {
		t.Fatal("valid override", code)
	}
	updated := get()
	if next := updated.Header().Get("ETag"); updated.Code != 200 || next == "" || next == tag {
		t.Fatal("expected a new policy version")
	}
	if view := s.Runtime.View(); view == nil || view.Routes[route] != nil || view.Settings.Upstream.Connect != 5 {
		t.Fatal("expected new policy without the refreshing route")
	}

	resume()
	code := <-done
	var rotated bool
	check(t, db.QueryRow(`SELECT refresh_state,access_token='rotated' AND refresh_token='next' AND refresh_generation=1 FROM oauth_credentials`).Scan(&state, &rotated))
	p := s.Runtime.Status()
	r := httptest.NewRequestWithContext(ctx, "GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer local-parity-only")
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, r)
	t.Logf("refresh=%d state=%s rotated=%t revision=%d applied=%d available=%t models=%d", code, state, rotated, p.Revision, p.Applied, p.Available, w.Code)
	if code != 204 || state != "idle" || !rotated || !p.Available || p.Applied != p.Revision || w.Code != 200 || !strings.Contains(w.Body.String(), "client-model") {
		t.Fatal("refresh or publication failed")
	}
	active := s.Runtime.View()
	if active.Settings.Upstream.Connect != 5 || active.Routes[route] == nil {
		t.Fatal("missing policy or restored route")
	}
	c := active.Routes[route].Candidates[0]
	if c.Head != time.Duration(headMS)*time.Millisecond || c.Connect != 10*time.Second {
		t.Fatal("incorrect effective timeouts", c.Connect, c.Head)
	}
	check(t, s.Reload(ctx))
	check(t, db.Close())
	cold, err := store.Open(ctx, raw)
	check(t, err)
	defer cold.Close()
	check(t, new(routing.Runtime).Reload(ctx, cold, s.SQLite))
}

const accessVersion = "2026-01-01T00:00:00.000000Z"

// Leave responses on the original group, the only one granted to the fixture key.
func addTimeoutBinding(t *testing.T, s *relay.Service, base string) string {
	t.Helper()
	id := uuid.NewString()
	now := map[bool]string{true: "ag_now()", false: "now()"}[s.SQLite]
	_, err := s.DB.Exec(strings.NewReplacer("@id", id, "@now", now, "@base", base, "@provider", providertest.Kind, "@version", accessVersion).Replace(`
 INSERT INTO routing_groups(id,name,enabled) VALUES('@id','isolated',true);
 INSERT INTO upstream_credentials(id,name,provider_kind,kind,allowed_base_urls) VALUES('@id','subscription','@provider','oauth','["@base"]');
 INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,access_token,refresh_token,last_refreshed_at) VALUES('@provider','{"workspace_id":"A"}','@id','test','A','initial','refresh',@now);
 INSERT INTO upstream_accesses(id,name,provider_kind,base_url,enabled,response_header_timeout_ms,updated_at) VALUES('@id','subscription','@provider','@base',true,5000,'@version');
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) VALUES('@id','@id','@id','@id','subscription',true);
 UPDATE channel_capabilities SET channel_id='@id',updated_at=@now WHERE operation!='responses'`))
	check(t, err)
	return id
}
