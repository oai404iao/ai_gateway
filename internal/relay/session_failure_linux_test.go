package relay_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func failSessionInsert(t *testing.T, s *relay.Service, table string) string {
	t.Helper()
	trigger := `CREATE TRIGGER reject_insert BEFORE INSERT ON ` + table + ` BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`
	undo := "DROP TRIGGER reject_insert"
	if !s.SQLite {
		trigger = `CREATE FUNCTION reject_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic failure'; END $$; CREATE TRIGGER reject_insert BEFORE INSERT ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION reject_insert()`
		undo += " ON " + table
	}
	_, err := s.DB.Exec(trigger)
	check(t, err)
	return undo
}

func failSessionCommit(t *testing.T, s *relay.Service) {
	t.Helper()
	trigger := `CREATE TRIGGER late_error AFTER INSERT ON session_channel_bindings BEGIN INSERT INTO orphan VALUES(1); END`
	if !s.SQLite {
		trigger = `CREATE FUNCTION late_error() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO orphan VALUES(1); RETURN NEW; END $$; CREATE TRIGGER late_error AFTER INSERT ON session_channel_bindings FOR EACH ROW EXECUTE FUNCTION late_error()`
	}
	_, err := s.DB.Exec(`CREATE TABLE unused_parent(id INTEGER PRIMARY KEY); CREATE TABLE orphan(id INTEGER REFERENCES unused_parent(id) DEFERRABLE INITIALLY DEFERRED);` + trigger)
	check(t, err)
}

func sessionReceipts(t *testing.T, s *relay.Service, want int, cost float64) {
	t.Helper()
	check(t, s.Drain(t.Context()))
	var receipts, intents, facts int
	var paid, used float64
	check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_metering_facts),
 (SELECT count(*) FROM request_settlements),(SELECT coalesce(sum(CAST(cost_amount AS DOUBLE PRECISION)),0) FROM request_settlements),quota_used_amount FROM api_keys`).Scan(&intents, &facts, &receipts, &paid, &used))
	t.Logf("pending=%d receipts=%d facts=%d paid=%g used=%g", intents, receipts, facts, paid, used)
	if intents != 0 || receipts != want || facts != want || paid != cost || used != cost || s.Load().Ledger.Committed != uint64(want) {
		t.Fatal(s.Load())
	}
	assertActive(t, s, 0, 0)
}

func TestSessionStoreFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		fail       func(*testing.T, *relay.Service)
		receipts   int
	}{
		{"intent", "accounting_unavailable", func(t *testing.T, s *relay.Service) { failSessionInsert(t, s, "request_intents") }, 0},
		{"write", "session_routing_unavailable", func(t *testing.T, s *relay.Service) { failSessionInsert(t, s, "session_channel_bindings") }, 1},
		{"commit", "session_routing_unavailable", failSessionCommit, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, disables atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
			defer up.Close()
			s := publicationService(t, up.URL)
			defer s.Close()
			h := s.Handler()
			s.ReportFailure = func(*routing.DisableBinding, int, string) { disables.Add(1) }
			publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now()`)
			tc.fail(t, s)
			checkSessionReply(t, inputPost(h, sessionCall("fault", "omp/1")), 503, tc.code)
			sessionReceipts(t, s, tc.receipts, 0)
			var bindings, notStarted int
			check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM session_channel_bindings),count(*) FROM request_metering_facts WHERE upstream_outcome='not_started'`).Scan(&bindings, &notStarted))
			if calls.Load() != 0 || disables.Load() != 0 || s.Load().Routing.Cooling != 0 || bindings != 0 || notStarted != tc.receipts {
				t.Fatal(calls.Load(), disables.Load(), bindings, notStarted, s.Load())
			}
		})
	}
}

func TestSessionReadFailure(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	s := publicationService(t, up.server(t, &up).URL)
	defer s.Close()
	h := s.Handler()
	_, err := s.DB.Exec(`ALTER TABLE session_channel_bindings RENAME TO inaccessible`)
	check(t, err)
	checkSessionReply(t, inputPost(h, sessionCall("read", "omp/1")), 503, "session_routing_unavailable")
	if up.calls.Load() != 0 {
		t.Fatal("read error treated as an unbound session")
	}
	checkSessionReply(t, postPermit(h), 200, "resp_1")
	sessionReceipts(t, s, 2, .006)
}

const resumeFirst = `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`

func TestSessionResumeAfterStoreFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fail func(*testing.T, *relay.Service) string
	}{
		{"read", func(t *testing.T, s *relay.Service) string {
			_, err := s.DB.Exec("ALTER TABLE session_channel_bindings RENAME TO unavailable")
			check(t, err)
			return "ALTER TABLE unavailable RENAME TO session_channel_bindings"
		}},
		{"confirm", func(t *testing.T, s *relay.Service) string {
			return failSessionInsert(t, s, "session_channel_bindings")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSessionFlow(t)
			h := http.Header{"Session-Id": {"store-failure"}}
			f.dial(t, h)
			f.completed(t, retireCreate, "B", "", 1)
			undo := tc.fail(t, f.s)
			f.rejected(t, resumeFirst, 503, "session_routing_unavailable")
			f.client.CloseNow()
			f.drain(t)
			_, err := f.s.DB.Exec(undo)
			check(t, err)
			f.dial(t, h)
			f.completed(t, resumeFirst, "B", "resp1", 1)
			f.rows(t, "parity:B:false:2")
		})
	}
}

const disableBResponsesHTTP = `UPDATE channel_capabilities SET enabled=FALSE,updated_at=ag_now()
 WHERE operation='responses' AND channel_id=(SELECT id FROM upstream_channels WHERE name='B')`

func TestSessionResumeAfterPendingPublication(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	b := &pauseOnce{admissionBarrier: admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	b.first.Store(true)
	f.s.ProxyLog = slog.New(b)
	h := http.Header{"Session-Id": {"publishing"}}
	f.dial(t, h)
	f.completed(t, retireCreate, "B", "", 1)

	b.first.Store(false)
	release := sync.OnceFunc(func() { close(b.resume) })
	defer release()
	check(t, f.client.Write(f.ctx, websocket.MessageText, []byte(resumeFirst)))
	select {
	case <-b.admitted:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	ctx := routing.WithRuntime(f.ctx, f.s.Runtime)
	commitChange(t, ctx, f.s, disableBResponsesHTTP)
	release()
	var reply wsReply
	check(t, wsjson.Read(f.ctx, f.client, &reply))
	if reply.Status != 503 || reply.Error.Code != "configuration_unavailable" {
		t.Fatal(reply)
	}
	f.client.CloseNow()
	f.rows(t, "parity:B:false:1")
	check(t, f.s.Reload(ctx))
	f.dial(t, h)
	f.completed(t, resumeFirst, "B", "resp1", 1)
	f.rows(t, "parity:B:false:2")
}

func TestSessionResumeAfterBusy(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	h := http.Header{"Session-Id": {"moving"}}
	f.dial(t, h)
	f.completed(t, retireCreate, "B", "", 1)
	publishChange(t, f.s, disableBResponsesHTTP)
	b := &pauseOnce{admissionBarrier: admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	release := sync.OnceFunc(func() { close(b.resume) })
	defer release()
	f.s.ProxyLog = slog.New(b)
	r := inputRequest(strings.NewReader(flowAlt))
	r.Header.Set("Session-Id", "moving")
	done := sessionAsync(f.h, r)
	select {
	case <-b.admitted:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	f.rejected(t, resumeFirst, 409, "session_route_busy")
	release()
	checkSessionReply(t, <-done, 200, "resp")
	f.settle(t, "C", .006)
	f.client.CloseNow()
	f.dial(t, h)
	f.completed(t, resumeFirst, "B", "resp1", 1)
	f.rows(t, "parity:B:false:3")
}

type sessionConfirmationBarrier struct{ admissionBarrier }

func (b sessionConfirmationBarrier) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "proxy_session_confirmed" {
		close(b.admitted)
		<-b.resume
	}
	return nil
}

func TestSessionRevokeAfterCommit(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	b := sessionConfirmationBarrier{admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	release := sync.OnceFunc(func() { close(b.resume) })
	defer release()
	s.ProxyLog = slog.New(b)
	h := s.Handler()
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now()`)
	done := sessionAsync(h, sessionCall("revoke", "omp/1"))
	select {
	case <-b.admitted:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	}
	checkChannelRow(t, s, "parity", 1, true)
	publishChange(t, s, `UPDATE api_keys SET allowed_group_ids='[]',updated_at=ag_now()`)
	release()
	checkSessionReply(t, <-done, 409, "session_channel_unavailable")
	sessionReceipts(t, s, 1, 0)
	checkChannelRow(t, s, "parity", 1, true)
	var outcome string
	check(t, s.DB.QueryRow(`SELECT upstream_outcome FROM request_metering_facts`).Scan(&outcome))
	if calls.Load() != 0 || s.Load().Routing.Cooling != 0 || outcome != "not_started" {
		t.Fatal(outcome, calls.Load(), s.Load())
	}
}

func TestSessionRetryFrozenPrice(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	type observation struct {
		id, model string
		revision  int
	}
	seen := make(chan observation, 2)
	next := make(chan struct{})
	resume := sync.OnceFunc(func() { close(next) })
	var s *relay.Service
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		o := observation{model: readSessionModel(t, r)}
		if err := s.DB.QueryRow(`SELECT i.id,b.revision FROM request_intents i CROSS JOIN session_channel_bindings b`).Scan(&o.id, &o.revision); err != nil {
			t.Error(err)
		}
		seen <- o
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			<-next
			w.WriteHeader(503)
			io.WriteString(w, sessionRejection)
			return
		}
		io.WriteString(w, sessionSuccess)
	}))
	defer up.Close()
	s = publicationService(t, "http://"+up.Listener.Addr().String())
	up.Start()
	defer s.Close()
	defer resume()
	h := s.Handler()
	sessionPaths(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now() WHERE name='1'`)
	failSessionInsert(t, s, "request_logs")
	done := sessionAsync(h, sessionCall("retry", "codex_cli_rs/1"))
	var first observation
	select {
	case first = <-seen:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	}
	setPrice(t, s, "8")
	resume()
	checkSessionReply(t, <-done, 200, sessionSuccess)
	sessionReceipts(t, s, 1, .006)
	checkChannelRow(t, s, "1", 2, true)
	if len(seen) != 1 || calls.Load() != 2 || s.Logs.Stats().Failures != 1 {
		t.Fatal(calls.Load(), s.Logs.Stats())
	}
	second := <-seen
	var settled string
	check(t, s.DB.QueryRow(`SELECT request_id FROM request_settlements`).Scan(&settled))
	if first != (observation{settled, "upstream-alias", 1}) || second != (observation{settled, "alternative", 2}) {
		t.Fatal(first, second, settled)
	}
	t.Logf("wire=%+v -> %+v settled=%s log failures=%d", first, second, settled, s.Logs.Stats().Failures)
}

func TestSessionStaleRetry(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	body := sessionRejection + strings.Repeat(" ", (64<<10)-len(sessionRejection))
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m := readSessionModel(t, r); m != "upstream-alias" {
			t.Error("stale retry reached", m)
		}
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "65536")
			w.WriteHeader(503)
			io.WriteString(w, body)
			return
		}
		io.WriteString(w, sessionSuccess)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	sessionPaths(t, s)
	b := retryPause{admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	release := sync.OnceFunc(func() { close(b.resume) })
	defer release()
	s.ProxyLog = slog.New(b)
	h := s.Handler()
	first := sessionAsync(h, sessionCall("stale", "codex_cli_rs/1"))
	select {
	case <-b.admitted:
	case w := <-first:
		t.Fatal(w.Code, w.Body)
	}
	checkSessionReply(t, inputPost(h, sessionCall("stale", "codex_cli_rs/1")), 200, sessionSuccess)
	release()
	if w := <-first; w.Code != 503 || w.Body.String() != body {
		t.Fatalf("stale retry returned %d, %d bytes", w.Code, w.Body.Len())
	}
	checkChannelRow(t, s, "parity", 2, false)
	sessionReceipts(t, s, 2, .006)
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}

func TestSessionStaleDial(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	b := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
	s.ProxyLog = slog.New(b)
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	release := sync.OnceFunc(func() { close(b.resume) })
	defer release()
	retryBackup(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+server.Listener.Addr().String()+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}, "Session-Id": {"stale"}}})
	check(t, err)
	defer c.CloseNow()
	check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	select {
	case <-b.admitted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	func() {
		defer release()
		key := s.Runtime.Current().Authenticate("local-parity-only")
		digest := relay.SessionDigestForTest(key.ID, "stale")
		_, err := s.DB.Exec(`INSERT INTO session_channel_bindings(api_key_id,session_digest,channel_id,locked) SELECT $1,$2,id,FALSE FROM upstream_channels WHERE name='1'`, key.ID, digest[:])
		check(t, err)
	}()
	var reply wsReply
	check(t, wsjson.Read(ctx, c, &reply))
	c.CloseNow()
	drainInterruptSession(t, ctx, s)
	if reply.Status != 409 || reply.Error.Code != "session_route_busy" || calls.Load() != 0 {
		t.Fatal(reply, calls.Load())
	}
	checkChannelRow(t, s, "1", 1, false)
	sessionReceipts(t, s, 1, 0)
}

func TestSessionLockedConnectionFailure(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	alternative := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer alternative.Close()
	unavailable := httptest.NewServer(http.NotFoundHandler())
	unavailable.Close()
	s := publicationService(t, unavailable.URL)
	defer s.Close()
	retryBackup(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now() WHERE name='parity'`)
	route := s.Runtime.Current().Routes[[2]string{"responses", "client-model"}]
	route.Candidates[1].Base = alternative.URL
	w := inputPost(s.Handler(), sessionCall("offline", "omp/1"))
	checkChannelRow(t, s, "parity", 1, true)
	sessionReceipts(t, s, 1, 0)
	if calls.Load() != 0 {
		t.Fatal("retried across a committed lock")
	}
	checkSessionReply(t, w, 409, "session_channel_unavailable")
}

func TestSessionQuotaBeforeLockedRoute(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	s := publicationService(t, up.server(t, &up).URL)
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now()`)
	checkSessionReply(t, inputPost(h, sessionCall("held", "omp/1")), 200, "resp_1")
	ready, release := make(chan struct{}), make(chan struct{})
	r := inputRequest(&heldBody{strings.NewReader(`{"model":"client-model"}`), ready, release})
	r.Header.Set("Session-Id", "held")
	done := sessionAsync(h, r)
	select {
	case <-ready:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	}
	func() {
		defer close(release)
		publishChange(t, s, `UPDATE api_keys SET quota_limit_amount='0.005',updated_at=ag_now(); UPDATE upstream_channels SET enabled=FALSE,updated_at=ag_now()`)
	}()
	checkSessionReply(t, <-done, 429, "insufficient_quota")
	checkChannelRow(t, s, "parity", 1, true)
	sessionReceipts(t, s, 1, .006)
	if up.calls.Load() != 1 {
		t.Fatal(up.calls.Load())
	}
}

func TestSessionQuotaBeforeRevokedTarget(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	s := publicationService(t, up.server(t, &up).URL)
	defer s.Close()
	retryBackup(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now() WHERE name='parity';
 UPDATE api_keys SET quota_limit_amount='0.005',updated_at=ag_now()`)
	b := sessionConfirmationBarrier{admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	release := sync.OnceFunc(func() { close(b.resume) })
	defer release()
	s.ProxyLog = slog.New(b)
	h := s.Handler()
	done := sessionAsync(h, sessionCall("locking", "omp/1"))
	select {
	case <-b.admitted:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	}
	publishChange(t, s, `UPDATE upstream_channels SET enabled=FALSE,updated_at=ag_now() WHERE name='parity'`)
	checkSessionReply(t, postPermit(h), 200, "resp_1")
	release()
	checkSessionReply(t, <-done, 429, "insufficient_quota")
	checkChannelRow(t, s, "parity", 1, true)
	sessionReceipts(t, s, 2, .006)
	if up.calls.Load() != 1 {
		t.Fatal(up.calls.Load())
	}
}

func TestSessionListedTierBeforeLock(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	s := publicationService(t, up.server(t, &up).URL)
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now()`)
	checkSessionReply(t, inputPost(h, sessionCall("tier", "omp/1")), 200, "resp_1")
	publishChange(t, s, `UPDATE upstream_channels SET enabled=FALSE,updated_at=ag_now()`)
	r := inputRequest(strings.NewReader(`{"model":"client-model","service_tier":"unsupported"}`))
	r.Header.Set("Session-Id", "tier")
	checkSessionReply(t, inputPost(h, r), 400, "unsupported_service_tier")
	checkChannelRow(t, s, "parity", 1, true)
	sessionReceipts(t, s, 1, .006)
	if up.calls.Load() != 1 {
		t.Fatal(up.calls.Load())
	}
}
