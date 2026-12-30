package relay_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

type connectionID struct{}

type numberedUpstream struct {
	connections, calls atomic.Int32
	token              atomic.Value
	closed             chan struct{}
}

func (u *numberedUpstream) server(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, connectionID{}, u.connections.Add(1))
	}
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed && u.closed != nil {
			u.closed <- struct{}{}
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}
func (u *numberedUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.calls.Add(1)
	if r.Header.Get("Authorization") != "Bearer "+u.token.Load().(string) {
		w.WriteHeader(401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id":"resp_%d","usage":{"input_tokens":4,"output_tokens":1}}`, r.Context().Value(connectionID{}))
}
func poolService(t *testing.T, base string) *relay.Service {
	t.Helper()
	s := publicationService(t, base)
	check(t, s.Runtime.Reload(t.Context(), s.DB, s.SQLite))
	return s
}
func poolPost(t *testing.T, s *relay.Service, h http.Handler) string {
	t.Helper()
	w := postPermit(h)
	check(t, s.Drain(t.Context()))
	var out struct{ ID string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID == "" {
		t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
	}
	return out.ID
}
func TestHTTPPoolLifecycle(t *testing.T) {
	t.Parallel()
	u := numberedUpstream{closed: make(chan struct{}, 16)}
	u.token.Store("local-mock-only")
	a, b := u.server(t, &u), u.server(t, &u)
	s := poolService(t, a.URL)
	h := s.Handler()
	defer s.Close()
	if stats := s.HTTPPoolStats(); stats != (relay.HTTPPoolStats{Active: 1}) || len(s.Runtime.Current().Routes) != 2 {
		t.Fatalf("two routes should share one lazy resource: %+v", stats)
	}
	native := 1
	if s.TransportSocket != "" {
		native = 0
	}
	call := func(want int) {
		t.Helper()
		got := poolPost(t, s, h)
		if got != fmt.Sprintf("resp_%d", want) {
			t.Errorf("call %d got %s, want connection %d", u.calls.Load(), got, want)
		}
		expected := relay.HTTPPoolStats{Active: 1, GoTransports: native, GoIdle: native, Retired: uint64(want - 1)}
		if stats := s.HTTPPoolStats(); stats != expected {
			t.Fatalf("call %d got %+v, want %+v", u.calls.Load(), stats, expected)
		}
	}
	call(1)
	check(t, s.Reload(t.Context()))
	call(1)
	setPrice(t, s, "2")
	call(1)
	publishChange(t, s, `UPDATE api_keys SET status='disabled',updated_at=ag_now()`)
	if w := postPermit(h); w.Code != 401 {
		t.Fatal(w.Code)
	}
	publishChange(t, s, `UPDATE api_keys SET status='active',updated_at=ag_now(); UPDATE channel_capabilities SET enabled=false,updated_at=ag_now() WHERE operation='responses-ws'`)
	call(1)
	publishChange(t, s, `UPDATE upstream_credentials SET secret='replacement',updated_at=ag_now()`)
	u.token.Store("replacement")
	call(2)
	publishChange(t, s, `UPDATE upstream_credentials SET secret='local-mock-only',updated_at=ag_now()`)
	u.token.Store("local-mock-only")
	call(3)
	changeBase := func(base string) {
		t.Helper()
		publishChange(t, s, `UPDATE upstream_credentials SET allowed_base_urls='["`+base+`"]',updated_at=ag_now();UPDATE upstream_accesses SET base_url='`+base+`',updated_at=ag_now()`)
	}
	changeBase(a.URL + "/api")
	call(3)
	changeBase(b.URL)
	call(4)
	changeBase(a.URL)
	call(5)
	publishChange(t, s, `UPDATE upstream_accesses SET enabled=false,updated_at=ag_now()`)
	publishChange(t, s, `UPDATE upstream_accesses SET enabled=true,updated_at=ag_now()`)
	call(6)
	for i := range 5 {
		field := []string{"response_header_timeout_ms", "connect_timeout_ms"}[i%2]
		ms := []int{12000, 6000}[i%2] + i
		publishChange(t, s, fmt.Sprintf(`UPDATE upstream_accesses SET %s=%d,updated_at=ag_now()`, field, ms))
		call(6 + (i+1)*native)
	}
	publishChange(t, s, `UPDATE upstream_accesses SET enabled=false,updated_at=ag_now()`)
	if stats := s.HTTPPoolStats(); stats != (relay.HTTPPoolStats{Retired: uint64(6 + 5*native)}) || u.calls.Load() != 15 {
		t.Fatalf("calls=%d after last reference: %+v", u.calls.Load(), stats)
	}
	deadline := time.After(3 * time.Second)
	for i := 0; i < 11*native; i++ {
		select {
		case <-u.closed:
		case <-deadline:
			t.Fatalf("closed only %d retired Go connections", i)
		}
	}
}

func TestHTTPPoolDefaultTransport(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := poolService(t, u.server(t, &u).URL)
	s.TransportSocket = filepath.Join(t.TempDir(), "missing.sock")
	defer s.Close()
	testutil.SetDefaultTransport(t, s.DB, s.SQLite, "go")
	publishChange(t, s, `UPDATE upstream_credentials SET transport_kind='go',updated_at=ag_now()`)
	h := s.Handler()
	first := poolPost(t, s, h)
	testutil.SetDefaultTransport(t, s.DB, s.SQLite, "rust")
	check(t, s.Publish(t.Context()))
	if got := poolPost(t, s, h); got != first {
		t.Fatalf("default change retired explicit Go connection: %s -> %s", first, got)
	}
	publishChange(t, s, `UPDATE upstream_credentials SET transport_kind=NULL,updated_at=ag_now()`)
	if stats := s.HTTPPoolStats(); stats.GoTransports != 0 || stats.Retired != 1 {
		t.Fatalf("retained pool after inheriting Rust: %+v", stats)
	}
	for _, w := range []*httptest.ResponseRecorder{postPermit(h), inputPost(h, streamRequest(t.Context()))} {
		if w.Code != 502 || u.calls.Load() != 2 {
			t.Fatalf("missing Rust socket: status=%d calls=%d", w.Code, u.calls.Load())
		}
	}
	testutil.SetDefaultTransport(t, s.DB, s.SQLite, "go")
	check(t, s.Publish(t.Context()))
	if got := poolPost(t, s, h); got == first {
		t.Fatal("reused a retired connection after transport reset")
	}
}

func TestHTTPPoolLatePlan(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := poolService(t, u.server(t, &u).URL)
	barrier := &pauseOnce{admissionBarrier: admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	s.ProxyLog = slog.New(barrier)
	h := s.Handler()
	defer s.Close()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postPermit(h) }()
	select {
	case <-barrier.admitted:
	case w := <-done:
		t.Fatal(w.Code)
	}
	func() {
		defer close(barrier.resume)
		publishChange(t, s, `UPDATE upstream_accesses SET enabled=false,updated_at=ag_now()`)
		publishChange(t, s, `UPDATE upstream_accesses SET enabled=true,updated_at=ag_now()`)
	}()
	w := <-done
	check(t, s.Drain(t.Context()))
	if w.Code != 404 || u.calls.Load() != 0 || s.HTTPPoolStats().GoTransports != 0 {
		t.Errorf("stale plan status=%d calls=%d", w.Code, u.calls.Load())
	}
	if poolPost(t, s, h) != "resp_1" || poolPost(t, s, h) != "resp_1" || u.calls.Load() != 2 {
		t.Error("new plan lost reuse")
	}
}
func TestHTTPPoolOAuth(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("mock-access")
	a := u.server(t, &u)
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(a.URL))
	s := fixtureService(t, ctx, a.URL, providertest.Kind, `{"workspace_id":"abc"}`, false, nil)
	s.TransportSocket = os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")
	if s.TransportSocket != "" {
		_, err := s.DB.Exec(`UPDATE upstream_credentials SET transport_kind='rust',updated_at=ag_now()`)
		check(t, err)
	}
	check(t, s.Runtime.Reload(ctx, s.DB, true))
	h := s.Handler()
	defer s.Close()
	first := poolPost(t, s, h)
	_, err := s.DB.Exec(`UPDATE oauth_credentials SET provider_data='{"workspace_id":"abc","email":"other@example.test"}',updated_at=ag_now()`)
	check(t, err)
	check(t, s.Publish(ctx))
	if poolPost(t, s, h) != first {
		t.Error("ignored display metadata invalidated the pool")
	}
	for i, update := range []string{`access_token='rotated'`, `account_id='second'`, `user_id='new-user'`, `provider_data='{"workspace_id":"other"}'`} {
		_, err := s.DB.Exec(`UPDATE oauth_credentials SET ` + update + `,updated_at=ag_now()`)
		check(t, err)
		u.token.Store("rotated")
		saveQuota(t, s.DB, "relay", included())
		check(t, s.Publish(ctx))
		next := poolPost(t, s, h)
		if first == next || next != poolPost(t, s, h) {
			t.Errorf("step %d reused %s or lost continuous pool", i, first)
		}
		first = next
	}
}
func TestHTTPPoolProxy(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	a := u.server(t, &u)
	var pass atomic.Value
	pass.Store("first")
	var hits atomic.Int32
	proxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Host != a.Listener.Addr().String() || r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("local:"+pass.Load().(string))) {
			w.WriteHeader(407)
			return
		}
		if r.Method != "CONNECT" {
			u.ServeHTTP(w, r)
			return
		}
		upstream, err := net.Dial("tcp", a.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer upstream.Close()
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { io.Copy(upstream, client); upstream.Close() }()
		io.Copy(client, upstream)
	})
	p, q := u.server(t, proxy), u.server(t, proxy)
	s := poolService(t, a.URL)
	h := s.Handler()
	defer s.Close()
	direct := poolPost(t, s, h)
	publishChange(t, s, `INSERT INTO proxies(id,name,proxy_url,username,password) SELECT id,'local','`+p.URL+`','local','first' FROM upstream_credentials; UPDATE upstream_credentials SET proxy_id=id,updated_at=ag_now()`)
	first := poolPost(t, s, h)
	bypass := func(host string) {
		t.Helper()
		hosts := `'["` + host + `"]'`
		if !s.SQLite {
			hosts = `ARRAY['` + host + `']`
		}
		publishChange(t, s, `UPDATE proxies SET no_proxy_hosts=`+hosts+`,updated_at=ag_now()`)
	}
	bypass("unrelated.invalid")
	if got := poolPost(t, s, h); got != first || first == direct {
		t.Fatal("ineffective bypass changed route or proxy not used")
	}
	pass.Store("second")
	publishChange(t, s, `UPDATE proxies SET password='second',updated_at=ag_now()`)
	second := poolPost(t, s, h)
	publishChange(t, s, `UPDATE proxies SET proxy_url='`+q.URL+`',updated_at=ag_now()`)
	third := poolPost(t, s, h)
	publishChange(t, s, `UPDATE proxies SET proxy_url='`+p.URL+`',updated_at=ag_now()`)
	fourth := poolPost(t, s, h)
	if first == second || second == third || fourth == second || fourth == third || hits.Load() < 4 {
		t.Errorf("proxy reuse: %s %s %s %s, hits=%d", first, second, third, fourth, hits.Load())
	}
	before := hits.Load()
	bypass("127.0.0.1")
	last := poolPost(t, s, h)
	if last == direct || last == fourth || hits.Load() != before {
		t.Errorf("bypass returned to retired connection: %s %s", direct, last)
	}
}

func TestHTTPPoolPermittedDial(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := poolService(t, u.server(t, &u).URL)
	s.Runtime.State().SetAdmissionLimits(1, 1)
	h := s.Handler()
	defer s.Close()
	// A Rust request dials IPC even with a warm upstream. Pause it before sending the scope.
	var warm int32
	if s.TransportSocket != "" {
		if poolPost(t, s, h) != "resp_1" {
			t.Fatal("failed to warm Rust pool")
		}
		warm = 1
	}
	dialing, resume := make(chan struct{}), make(chan struct{})
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{ConnectStart: func(network, addr string) { close(dialing); <-resume }})
	req := httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi"}`))
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	select {
	case <-dialing:
	case <-done:
		t.Fatalf("did not pause dial: %d", w.Code)
	}
	func() {
		defer close(resume)
		publishChange(t, s, `UPDATE upstream_accesses SET enabled=false,updated_at=ag_now()`)
		publishChange(t, s, `UPDATE upstream_accesses SET enabled=true,updated_at=ag_now()`)
		expectBusy(t, postPermit(h))
		if l := s.Load(); l.Routing.InFlight != 1 || l.Routing.Requests != int(1+warm) || l.Routed != 1 || l.Routing.Cooling != 0 {
			t.Fatal(l)
		}
	}()
	<-done
	check(t, s.Drain(t.Context()))
	var receipts, intents int
	check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_settlements WHERE CAST(cost_amount AS REAL)>0),(SELECT count(*) FROM request_intents)`).Scan(&receipts, &intents))
	if w.Code != 200 || !strings.Contains(w.Body.String(), fmt.Sprintf("resp_%d", 1+warm)) || receipts != int(1+warm) || intents != 0 || u.calls.Load() != 1+warm {
		t.Fatalf("status=%d receipts=%d intents=%d calls=%d", w.Code, receipts, intents, u.calls.Load())
	}
	current := fmt.Sprintf("resp_%d", 2+warm)
	if poolPost(t, s, h) != current || poolPost(t, s, h) != current || u.calls.Load() != 3+warm {
		t.Error("retired dial repopulated pool or lost reuse")
	}
	if l := s.Load(); l.Routing.InFlight != 0 || l.Routing.Requests != int(3+warm) || l.Routing.RejectedFull != 1 {
		t.Fatal(l)
	}
}

func TestHTTPPoolUnpublished(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := poolService(t, u.server(t, &u).URL)
	h := s.Handler()
	defer s.Close()
	first := poolPost(t, s, h)
	edit := func(stmt string) {
		t.Helper()
		if !s.SQLite {
			stmt = strings.ReplaceAll(stmt, "ag_now()", "now()")
		}
		_, err := s.DB.Exec(stmt)
		check(t, err)
	}
	edit(`UPDATE upstream_credentials SET allowed_base_urls='["http://invalid.test"]',updated_at=ag_now()`)
	if err := s.Reload(t.Context()); err == nil || poolPost(t, s, h) != first {
		t.Fatal("invalid build replaced the pool")
	}
	edit(`UPDATE upstream_accesses SET enabled=false,updated_at=ag_now()`)
	old := s.Runtime.Current()
	var finish func(routing.ChangeOutcome)
	s.Runtime.SetReconciler(func(snap *routing.Snapshot) {
		if snap != old {
			finish = s.Runtime.BeginChange()
		}
	})
	if err := s.Reload(t.Context()); err != routing.ErrPending {
		t.Fatal(err)
	}
	finish(routing.NotCommitted)
	if poolPost(t, s, h) != first {
		t.Fatal("rollback retired the pool")
	}
	s.Runtime.SetReconciler(func(snap *routing.Snapshot) {
		if snap != old {
			s.Runtime.BeginChange()(routing.Committed)
			finish = s.Runtime.BeginChange()
		}
	})
	if err := s.Reload(t.Context()); err != routing.ErrPending {
		t.Fatal(err)
	}
	finish(routing.NotCommitted)
	if w := postPermit(h); w.Code != 503 {
		t.Fatal(w.Code)
	}
	edit(`UPDATE upstream_credentials SET allowed_base_urls='["` + old.Routes[[2]string{"responses", "client-model"}].Candidates[0].Base + `"]',updated_at=ag_now();UPDATE upstream_accesses SET enabled=true,updated_at=ag_now()`)
	s.Runtime.SetReconciler(s.State.Reconcile)
	check(t, s.Reload(t.Context()))
	if poolPost(t, s, h) != first || u.calls.Load() != 4 || s.HTTPPoolStats().Retired != 0 {
		t.Fatal("superseded snapshot retired the pool or dispatched")
	}
}

func TestHTTPPoolHeadersAndAnonymousAccess(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	var header atomic.Value
	header.Store("X-Fixture-A")
	srv := u.server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := header.Load().(string)
		if r.Header.Get("Authorization") != "" || name != "" && r.Header.Get(name) != "local-mock-only" || name == "" && r.Header.Get("X-Fixture-B") != "" {
			t.Error("wrong upstream credential")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"resp_%d","usage":{"input_tokens":4,"output_tokens":1}}`, r.Context().Value(connectionID{}))
	}))
	s := poolService(t, srv.URL)
	h := s.Handler()
	defer s.Close()
	publishChange(t, s, `INSERT INTO upstream_credentials(id,name,kind,header_name,secret,allowed_base_urls) SELECT '11111111-1111-4111-8111-111111111111','header','header','X-Fixture-A',secret,allowed_base_urls FROM upstream_credentials;UPDATE upstream_channels SET credential_id='11111111-1111-4111-8111-111111111111',updated_at=ag_now()`)
	first := poolPost(t, s, h)
	header.Store("X-Fixture-B")
	publishChange(t, s, `UPDATE upstream_credentials SET header_name='X-Fixture-B',updated_at=ag_now() WHERE kind='header'`)
	second := poolPost(t, s, h)
	header.Store("")
	publishChange(t, s, `UPDATE upstream_channels SET credential_id=NULL,updated_at=ag_now()`)
	third := poolPost(t, s, h)
	publishChange(t, s, `INSERT INTO upstream_accesses(id,name,provider_kind,base_url,enabled) SELECT '22222222-2222-4222-8222-222222222222','second','general',base_url,true FROM upstream_accesses;UPDATE upstream_channels SET access_id='22222222-2222-4222-8222-222222222222',updated_at=ag_now()`)
	fourth := poolPost(t, s, h)
	if first == second || second == third || third == fourth || poolPost(t, s, h) != fourth {
		t.Fatalf("header/anonymous reuse: %s %s %s %s", first, second, third, fourth)
	}
}
