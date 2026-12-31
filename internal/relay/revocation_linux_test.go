package relay_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/relay"
)

type heldBody struct {
	io.Reader
	ready, release chan struct{}
}

func (b *heldBody) Read(p []byte) (int, error) {
	if b.ready != nil {
		close(b.ready)
		b.ready = nil
		<-b.release
	}
	return b.Reader.Read(p)
}
func TestSlowUploadRevocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, update string
		status       int
	}{
		{"disable", `UPDATE api_keys SET status='disabled'`, 401},
		{"rotate", `UPDATE api_keys SET secret_value='replacement'`, 401},
		{"user", `UPDATE users SET status='disabled'`, 401},
		{"group", `UPDATE api_keys SET allowed_group_ids='[]'`, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
			}))
			defer mock.Close()
			s := publicationService(t, mock.URL)
			defer s.Close()
			h := s.Handler()
			ready, release := make(chan struct{}), make(chan struct{})
			req := httptest.NewRequest("POST", "/v1/responses", &heldBody{strings.NewReader(`{"model":"client-model","input":"hi"}`), ready, release})
			req.Header.Set("Authorization", "Bearer local-parity-only")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); h.ServeHTTP(w, req) }()
			select {
			case <-ready:
			case <-done:
				t.Fatalf("early response %d", w.Code)
			}
			func() {
				defer close(release)
				publishChange(t, s, tc.update+`,updated_at=ag_now()`)
			}()
			<-done
			check(t, s.Drain(t.Context()))
			var receipts, intents int
			check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_settlements),(SELECT count(*) FROM request_intents)`).Scan(&receipts, &intents))
			load := s.Load().Routing
			if w.Code != tc.status || calls.Load() != 0 || receipts != 0 || intents != 0 || load.InFlight != 0 {
				t.Errorf("status=%d calls=%d receipts=%d intents=%d inFlight=%d", w.Code, calls.Load(), receipts, intents, load.InFlight)
			}
			if tc.name == "rotate" {
				replacement := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi"}`))
				replacement.Header.Set("Authorization", "Bearer replacement")
				replacement.Header.Set("Content-Type", "application/json")
				next := httptest.NewRecorder()
				h.ServeHTTP(next, replacement)
				check(t, s.Drain(t.Context()))
				if next.Code != 200 || calls.Load() != 1 {
					t.Fatalf("new credential: %d calls=%d", next.Code, calls.Load())
				}
			}
		})
	}
}

type admissionBarrier struct {
	slog.Handler
	admitted, resume chan struct{}
}

func (b admissionBarrier) Enabled(context.Context, slog.Level) bool { return true }
func (b admissionBarrier) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "proxy_request_admitted" {
		close(b.admitted)
		<-b.resume
	}
	return nil
}
func TestRevokeAfterIntent(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer mock.Close()
	s := publicationService(t, mock.URL)
	defer s.Close()
	b := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
	s.ProxyLog = slog.New(b)
	d, err := diagnostics.New(t.TempDir(), 1<<20, 7)
	check(t, err)
	defer d.Close()
	s.Diagnostics = d
	h := s.Handler()
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"private_marker","previous_response_id":"resp_old"}`))
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	select {
	case <-done:
		t.Fatalf("early response %d", w.Code)
	case <-b.admitted:
	}
	func() {
		defer close(b.resume)
		publishChange(t, s, `UPDATE api_keys SET status='disabled',updated_at=ag_now()`)
	}()
	<-done
	check(t, s.Drain(t.Context()))
	if s.SQLite {
		var id string
		check(t, s.DB.QueryRow(`SELECT id FROM request_metering_facts`).Scan(&id))
		v := diagnosticReader(t, s)(id)
		if v["trigger_kind"] != "lifecycle" || v["request_body"] == "private_marker" {
			t.Errorf("local rejection captured body: %v", v["trigger_kind"])
		}
	}
	var result string
	check(t, s.DB.QueryRow(`SELECT CASE WHEN CAST(quota_used_amount AS REAL)=0 THEN '0' ELSE 'charged' END||'/'||(SELECT CASE WHEN CAST(balance_amount AS REAL)=10 THEN '10' ELSE 'charged' END FROM users WHERE email='parity@example.test')||'/'||(SELECT count(*) FROM request_settlements)||'/'||(SELECT count(*) FROM request_intents)||'/'||(SELECT count(*) FROM request_metering_facts WHERE upstream_outcome='not_started' AND delivery_outcome='delivered') FROM api_keys`).Scan(&result))
	l := s.Load()
	if w.Code != 401 || calls.Load() != 0 || result != "0/10/1/0/1" || l.Routing.InFlight != 0 || l.Routing.HalfOpen != 0 || l.Routed != 0 {
		t.Fatalf("status=%d calls=%d result=%s load=%+v", w.Code, calls.Load(), result, l)
	}
}
func TestRevokeDuringHandshake(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entered, resume := make(chan struct{}), make(chan struct{})
	creates := make(chan int, 1)
	var handshakes atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handshakes.Add(1)
		close(entered)
		select {
		case <-resume:
		case <-ctx.Done():
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		_, _, err = c.Read(ctx)
		if err == nil {
			creates <- 1
			return
		}
		creates <- 0
	}))
	defer mock.Close()
	s := publicationService(t, mock.URL)
	defer s.Close()
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	endpoint := server.URL + "/v1/responses"
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}, "Session-Id": {"revoked"}}})
	check(t, err)
	defer c.CloseNow()
	check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var bindings int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM session_channel_bindings`).Scan(&bindings))
	if bindings != 0 {
		t.Fatal("dial installed a binding")
	}
	publishChange(t, s, `UPDATE api_keys SET status='disabled',updated_at=ag_now()`)
	close(resume)
	_, data, err := c.Read(ctx)
	check(t, err)
	select {
	case n := <-creates:
		if n != 0 || handshakes.Load() != 1 || !strings.Contains(string(data), "invalid_api_key") {
			t.Fatalf("handshakes=%d creates=%d frame=%s", handshakes.Load(), n, data)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	c.CloseNow()
	drainInterruptSession(t, ctx, s)
	check(t, s.DB.QueryRow(`SELECT count(*) FROM session_channel_bindings`).Scan(&bindings))
	if bindings != 0 {
		t.Fatal("revoked create installed a binding")
	}
	assertActive(t, s, 0, 0)
}

func TestFreezeSSEAfterPermit(t *testing.T) {
	t.Parallel()
	const first = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp\"}}\n\n"
	const last = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp\",\"usage\":{\"input_tokens\":4,\"output_tokens\":1}}}\n\n"
	var calls atomic.Int32
	resume := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	mock := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-resume:
		case <-ctx.Done():
			return
		}
		io.WriteString(w, last)
	}))
	closed := make(chan struct{}, 1)
	mock.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	mock.Start()
	defer mock.Close()
	s := poolService(t, mock.URL)
	defer s.Close()
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	post := func() *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/responses", strings.NewReader(`{"model":"client-model","stream":true,"input":"hello"}`))
		check(t, err)
		req.Header.Set("Authorization", "Bearer local-parity-only")
		req.Header.Set("Session-Id", "permitted")
		req.Header.Set("Content-Type", "application/json")
		res, err := server.Client().Do(req)
		check(t, err)
		return res
	}
	res := post()
	defer res.Body.Close()
	buf := make([]byte, len(first))
	_, err := io.ReadFull(res.Body, buf)
	check(t, err)
	if stats := s.HTTPPoolStats(); stats.Active != 1 || s.TransportSocket == "" && stats.GoLeased != 1 {
		t.Fatalf("stream not leased: %+v", stats)
	}
	publishChange(t, s, `UPDATE api_keys SET status='disabled',updated_at=ag_now();UPDATE models SET input_unit_price='9',updated_at=ag_now();UPDATE upstream_accesses SET enabled=false,updated_at=ag_now()`)
	if stats := s.HTTPPoolStats(); stats.Active != 0 || stats.Retired != 1 {
		t.Fatalf("stream pool not retired: %+v", stats)
	}
	close(resume)
	tail, err := io.ReadAll(res.Body)
	check(t, err)
	if s.TransportSocket == "" {
		select {
		case <-closed:
		case <-ctx.Done():
			t.Fatal("retired stream returned to idle")
		}
	}
	blocked := post()
	blocked.Body.Close()
	check(t, s.Drain(ctx))
	checkChannelRow(t, s, "parity", 1, false)
	assertActive(t, s, 0, 0)
	var receipts, intents, facts int
	var cost, used, balance float64
	check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_settlements),(SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_metering_facts),(SELECT cost_amount FROM request_settlements),quota_used_amount,(SELECT balance_amount FROM users LIMIT 1) FROM api_keys`).Scan(&receipts, &intents, &facts, &cost, &used, &balance))
	if res.StatusCode != 200 || string(buf) != first || string(tail) != last || blocked.StatusCode != 401 || calls.Load() != 1 || receipts != 1 || intents != 0 || facts != 1 || cost != .006 || used != .006 || balance != 9.994 {
		t.Fatalf("status=%d/%d frames=%q/%q calls=%d receipts=%d intents=%d facts=%d cost=%g used=%g balance=%g", res.StatusCode, blocked.StatusCode, buf, tail, calls.Load(), receipts, intents, facts, cost, used, balance)
	}
}

func TestRevokeIdleWS(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var handshakes, creates atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handshakes.Add(1)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		for {
			_, _, err = c.Read(ctx)
			if err != nil {
				return
			}
			creates.Add(1)
			if c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}}`)) != nil {
				return
			}
		}
	}))
	defer mock.Close()
	s := publicationService(t, mock.URL)
	defer s.Close()
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	defer c.CloseNow()
	create := func() string {
		t.Helper()
		check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
		_, frame, err := c.Read(ctx)
		check(t, err)
		return string(frame)
	}
	if frame := create(); !strings.Contains(frame, "response.completed") {
		t.Fatal(frame)
	}
	for s.Load().WebSocket.Idle != 1 && ctx.Err() == nil {
		runtime.Gosched()
	}
	check(t, ctx.Err())
	publishChange(t, s, `UPDATE api_keys SET status='disabled',updated_at=ag_now()`)
	if frame := create(); !strings.Contains(frame, "invalid_api_key") || creates.Load() != 1 || handshakes.Load() != 1 {
		t.Fatalf("frame=%s handshakes=%d creates=%d", frame, handshakes.Load(), creates.Load())
	}
	check(t, s.Drain(ctx))
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_settlements WHERE CAST(cost_amount AS REAL)>0`).Scan(&n))
	if n != 1 {
		t.Fatalf("receipts=%d", n)
	}
}
func TestRevokeRetryCandidate(t *testing.T) {
	t.Parallel()
	const response = `{"error":{"code":"busy","message":"original"},"usage":{"input_tokens":4,"output_tokens":1}}`
	var calls atomic.Int32
	ready, resume := make(chan struct{}), make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(ready)
			<-resume
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(503)
		io.WriteString(w, response)
	}))
	defer mock.Close()
	s := publicationService(t, mock.URL)
	defer s.Close()
	h := s.Handler()
	add := retryBackup(t, s)
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hello"}`))
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	select {
	case <-ready:
	case <-done:
		t.Fatalf("early response %d", w.Code)
	}
	func() {
		defer close(resume)
		publishChange(t, s, `UPDATE upstream_channels SET enabled=FALSE,updated_at=ag_now() WHERE name='1';`+add("2"))
	}()
	<-done
	check(t, s.Drain(t.Context()))
	var facts, intents, receipts int
	check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_metering_facts),(SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_settlements)`).Scan(&facts, &intents, &receipts))
	if w.Code != 503 || w.Body.String() != response || calls.Load() != 1 || facts != 1 || intents != 0 || receipts != 1 {
		t.Fatalf("status=%d body=%s calls=%d facts=%d intents=%d receipts=%d", w.Code, w.Body.String(), calls.Load(), facts, intents, receipts)
	}
}
func TestFreezePriceAtBodyReady(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	defer mock.Close()
	s := publicationService(t, mock.URL)
	defer s.Close()
	barrier := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
	s.ProxyLog = slog.New(barrier)
	h := s.Handler()
	ready, resume := make(chan struct{}), make(chan struct{})
	req := httptest.NewRequest("POST", "/v1/responses", &heldBody{strings.NewReader(`{"model":"client-model","input":"hi"}`), ready, resume})
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	select {
	case <-ready:
	case <-done:
		t.Fatal(w.Code)
	}
	setPrice(t, s, "8")
	close(resume)
	select {
	case <-barrier.admitted:
	case <-done:
		t.Fatal(w.Code)
	}
	setPrice(t, s, "9")
	close(barrier.resume)
	<-done
	check(t, s.Drain(t.Context()))
	var cost float64
	check(t, s.DB.QueryRow(`SELECT cost_amount FROM request_settlements`).Scan(&cost))
	if w.Code != 200 || cost != .034 || calls.Load() != 1 || s.Load().Routing.Requests != 1 {
		t.Fatalf("status=%d cost=%g calls=%d", w.Code, cost, calls.Load())
	}
}

func TestPermitNaturalExpiry(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer mock.Close()
	s := publicationService(t, mock.URL)
	defer s.Close()
	h := s.Handler()
	deadline := time.Now().UTC().Add(time.Second).Truncate(time.Microsecond)
	publishChange(t, s, `UPDATE api_keys SET expires_at='`+deadline.Format("2006-01-02T15:04:05.000000Z")+`',updated_at=ag_now()`)
	ready, resume := make(chan struct{}), make(chan struct{})
	req := httptest.NewRequest("POST", "/v1/responses", &heldBody{strings.NewReader(`{"model":"client-model","input":"hi"}`), ready, resume})
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	select {
	case <-ready:
	case <-done:
		t.Fatalf("expired before first read: %d", w.Code)
	}
	generation := s.Runtime.Status().Generation
	<-time.After(time.Until(deadline))
	close(resume)
	<-done
	if w.Code != 401 || generation != s.Runtime.Status().Generation || calls.Load() != 0 || s.Load().Routing.InFlight != 0 {
		t.Fatalf("status=%d calls=%d", w.Code, calls.Load())
	}
}

func retryBackup(t *testing.T, s *relay.Service) func(string) string {
	t.Helper()
	add := func(name string) string {
		id := uuid.NewString()
		tier := uuid.NewString()
		models := `ARRAY['upstream-alias']`
		if s.SQLite {
			models = `' ["upstream-alias"]'`
		}
		return strings.NewReplacer("@name", name, "@id", id, "@tier", tier, "@models", models).Replace(`INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) SELECT '@id',group_id,access_id,credential_id,'@name',TRUE FROM upstream_channels WHERE name='parity';
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models) VALUES('@id','@id','responses',TRUE,@models);
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) VALUES('@id','@name',ag_now(),'@id','@id');
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) SELECT '@tier',id,operation,@name,'weighted_random' FROM model_operation_rules WHERE operation='responses';
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) VALUES('@tier','responses','responses','@id','upstream-alias',1)`)
	}
	retry := `'{"enabled":true,"max_retries":2,"retryable_status_codes":[503]}'`
	expr := map[bool]string{true: `json_set(value,'$.request_retry',json(` + retry + `))`, false: `jsonb_set(value,'{request_retry}',` + retry + `)`}[s.SQLite]
	publishChange(t, s, add("1")+`;UPDATE system_settings SET value=`+expr+`,updated_at=ag_now() WHERE setting_key='forwarding_policy'`)
	return add
}

type retryPause struct{ admissionBarrier }

func (b retryPause) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "proxy_request_retry" {
		close(b.admitted)
		<-b.resume
	}
	return nil
}
func postPermit(h http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi"}`))
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
func TestRevokeRetryAfterLargeResponse(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(503)
		io.WriteString(w, `{"error":{"code":"busy"},"usage":{"input_tokens":4,"output_tokens":1}}`+strings.Repeat(" ", 65536))
	}))
	defer mock.Close()
	s := publicationService(t, mock.URL)
	defer s.Close()
	b := retryPause{admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	s.ProxyLog = slog.New(b)
	h := s.Handler()
	retryBackup(t, s)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postPermit(h) }()
	select {
	case <-b.admitted:
	case w := <-done:
		t.Fatal(w.Code)
	}
	publishChange(t, s, `UPDATE api_keys SET status='disabled',updated_at=ag_now()`)
	close(b.resume)
	w := <-done
	check(t, s.Drain(t.Context()))
	var count int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_metering_facts WHERE upstream_outcome='failed' AND delivery_outcome='delivered' AND usage_state='missing' AND channel_id=(SELECT id FROM channel_capabilities WHERE operation='responses' AND channel_id=(SELECT id FROM upstream_channels WHERE name='parity'))`).Scan(&count))
	if count != 1 || w.Code != 401 || calls.Load() != 1 {
		t.Fatalf("original facts=%d status=%d calls=%d", count, w.Code, calls.Load())
	}
}

type pauseOnce struct {
	admissionBarrier
	first atomic.Bool
}

func (b *pauseOnce) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "proxy_request_admitted" && b.first.CompareAndSwap(false, true) {
		return b.admissionBarrier.Handle(ctx, r)
	}
	return nil
}
func TestPermitConcurrentSettlement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, setup, clear, code string
		status                   int
	}{
		{"quota", `UPDATE api_keys SET quota_limit_amount='0.005',updated_at=ag_now()`, "", "insufficient_quota", 429},
		{"pending", "", `DROP TRIGGER fail_receipt`, "accounting_unavailable", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const response = `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`
			var calls atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, response)
			}))
			defer mock.Close()
			s := publicationService(t, mock.URL)
			defer s.Close()
			b := &pauseOnce{admissionBarrier: admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
			s.ProxyLog = slog.New(b)
			h := s.Handler()
			if tc.setup != "" {
				publishChange(t, s, tc.setup)
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- postPermit(h) }()
			select {
			case <-b.admitted:
			case w := <-done:
				t.Fatal(w.Code)
			}
			if tc.clear != "" {
				stmt := `CREATE TRIGGER fail_receipt BEFORE INSERT ON request_settlements BEGIN SELECT RAISE(ABORT,'temporarily down'); END`
				if !s.SQLite {
					stmt = `CREATE FUNCTION reject_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'temporarily down'; END $$; CREATE TRIGGER fail_receipt BEFORE INSERT ON request_settlements FOR EACH ROW EXECUTE FUNCTION reject_receipt()`
					tc.clear += " ON request_settlements"
				}
				_, err := s.DB.Exec(stmt)
				check(t, err)
			}
			held := s.Load().Routing.InputBytes
			second := postPermit(h)
			if tc.clear != "" {
				blocked := postPermit(h)
				l := s.Load()
				t.Logf("new request=%d pending=%d in-flight=%d input=%d", blocked.Code, l.Ledger.Pending, l.Routing.InFlight, l.Routing.InputBytes)
				if blocked.Code != 503 || !strings.Contains(blocked.Body.String(), "accounting_unavailable") || l.Ledger.Available || l.Ledger.Pending != 1 ||
					l.Routing.InFlight != 1 || l.Routing.InputBytes != held || l.Routed != 0 {
					t.Errorf("blocked=%s load=%+v", blocked.Body, l)
				}
				_, err := s.DB.Exec(tc.clear)
				check(t, err)
			}
			close(b.resume)
			first := <-done
			check(t, s.Drain(t.Context()))
			if l := s.Load(); l.Routing.InFlight != 0 || l.Routing.InputBytes != 0 || !l.Ledger.Available || second.Body.String() != response {
				t.Fatalf("paid response=%s load=%+v", second.Body, l)
			}
			var amount float64
			var intents, receipts int
			check(t, s.DB.QueryRow(`SELECT quota_used_amount,(SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_settlements) FROM api_keys`).Scan(&amount, &intents, &receipts))
			t.Logf("resume=%d paid=%d calls=%d amount=%g intents=%d receipts=%d", first.Code, second.Code, calls.Load(), amount, intents, receipts)
			if second.Code != 200 || first.Code != tc.status || !strings.Contains(first.Body.String(), tc.code) || calls.Load() != 1 || amount != .006 || intents != 0 || receipts != 2 {
				t.Fatalf("first=%d second=%d calls=%d amount=%g intents=%d receipts=%d", first.Code, second.Code, calls.Load(), amount, intents, receipts)
			}
		})
	}
}

func TestRevokeDuringWSPrepare(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var handshakes atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { handshakes.Add(1); w.WriteHeader(500) }))
	defer mock.Close()
	s := fixtureService(t, ctx, mock.URL+"/api", "codex", `{"account_id":"mock-account"}`, true, nil)
	defer s.Close()
	b := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
	s.ProxyLog = slog.New(b)
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	expiry := time.Now().UTC().Add(1500 * time.Millisecond).Truncate(time.Microsecond)
	publishChange(t, s, `UPDATE oauth_credentials SET access_token_expires_at='`+expiry.Format("2006-01-02T15:04:05.000000Z")+`',updated_at=ag_now()`)
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	defer c.CloseNow()
	check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	select {
	case <-b.admitted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	func() {
		defer close(b.resume)
		publishChange(t, s, `UPDATE api_keys SET status='disabled',updated_at=ag_now()`)
		<-time.After(time.Until(expiry))
	}()
	_, frame, err := c.Read(ctx)
	check(t, err)
	drainInterruptSession(t, ctx, s)
	var outcome, delivery string
	var intents, receipts int
	check(t, s.DB.QueryRow(`SELECT upstream_outcome,delivery_outcome,(SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_settlements WHERE cost_amount='0') FROM request_metering_facts`).Scan(&outcome, &delivery, &intents, &receipts))
	load := s.Load()
	if !strings.Contains(string(frame), `"status":401`) || !strings.Contains(string(frame), `"invalid_api_key"`) || handshakes.Load() != 0 || outcome != "not_started" || delivery != "delivered" || intents != 0 || receipts != 1 || load.Routing.InFlight != 0 || load.Routed != 0 {
		t.Fatalf("frame=%s handshakes=%d outcome=%s delivery=%s intents=%d zero receipts=%d load=%+v", frame, handshakes.Load(), outcome, delivery, intents, receipts, load)
	}
}
