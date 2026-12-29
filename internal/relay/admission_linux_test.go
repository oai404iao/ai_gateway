package relay_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/relay"
)

func pauseUpload(t *testing.T, h http.Handler, path, key string) func() {
	t.Helper()
	ready, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	req := httptest.NewRequest("POST", path, &heldBody{strings.NewReader(`{}`), ready, resume})
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	w := httptest.NewRecorder()
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	finish := sync.OnceFunc(func() { close(resume); <-done })
	t.Cleanup(finish)
	select {
	case <-ready:
	case <-done:
		t.Fatalf("%s upload rejected: %d %s", path, w.Code, w.Body)
	case <-time.After(3 * time.Second):
		t.Fatal("upload did not start")
	}
	return finish
}

func expectBusy(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"code":"gateway_busy"`) {
		t.Fatalf("want gateway_busy: %d %s", w.Code, w.Body)
	}
}

func waitForDrain(t *testing.T, s *relay.Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for s.Load().Draining == 0 && ctx.Err() == nil {
		runtime.Gosched()
	}
	l := s.Load()
	t.Logf("draining=%d routing=%+v routed=%d committed=%d", l.Draining, l.Routing, l.Routed, l.Ledger.Committed)
	if l.Draining != 1 || l.Routing.InFlight != 1 || l.Routing.Requests != 1 || l.Routed != 1 || l.Ledger.Committed != 0 {
		t.Fatal(l)
	}
}

func TestRetrySSEDrainAdmission(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	arrived, resume := make(chan struct{}), make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n > 2 {
			t.Error("extra dispatch during drain")
			w.WriteHeader(500)
			return
		}
		select {
		case arrived <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		select {
		case <-resume:
		case <-r.Context().Done():
			return
		}
		if n == 1 {
			w.WriteHeader(503)
			io.WriteString(w, `{"error":{"code":"busy"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, createdSSE)
		w.(http.Flusher).Flush()
		select {
		case <-resume:
			io.WriteString(w, finalSSE)
		case <-r.Context().Done():
		}
	}))
	defer mock.Close()
	s := singleSlotService(t, mock.URL)
	h := s.Handler()
	defer s.Close()
	retryBackup(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	w := cancellingWriter{httptest.NewRecorder(), cancel, true}
	done := make(chan struct{})
	req := streamRequest(ctx)
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	defer func() { close(resume); <-done }()
	var ids [2]string
	for i := range ids {
		select {
		case <-arrived:
		case <-done:
			t.Fatalf("early response %d %s", w.Code, w.Body)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		check(t, s.DB.QueryRow(`SELECT id FROM request_intents WHERE (SELECT count(*) FROM request_intents)=1`).Scan(&ids[i]))
		l := s.Load()
		t.Logf("attempt=%d intent=%s routing=%+v", i+1, ids[i], l.Routing)
		if l.Routing.InputBytes != req.ContentLength || l.Routing.InFlight != 1 || l.Routing.Requests != 1 || l.Routed != 1 || l.Ledger.Committed != 0 {
			t.Fatal(l)
		}
		select {
		case resume <- struct{}{}:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	<-ctx.Done()
	waitForDrain(t, s)
	inputUsage(t, s, req.ContentLength, 1, 0)
	expectBusy(t, postPermit(h))
	select {
	case resume <- struct{}{}:
	case <-done:
		t.Fatal("released before terminal")
	}
	<-done
	check(t, s.Drain(t.Context()))
	var settled string
	check(t, s.DB.QueryRow(`SELECT m.id FROM request_metering_facts m JOIN request_settlements r ON r.request_id=m.id
 WHERE m.outcome='cancelled' AND m.upstream_outcome='completed' AND m.usage_state='final' AND m.input_tokens=4 AND m.output_tokens=1 AND CAST(r.cost_amount AS REAL)=0 AND NOT EXISTS (SELECT 1 FROM request_intents)`).Scan(&settled))
	l := s.Load()
	t.Logf("settled=%s stops=%v routing=%+v", settled, l.DrainStops, l.Routing)
	inputUsage(t, s, 0, 1, 0)
	if ids[0] != settled || ids[1] != settled || calls.Load() != 2 || w.Body.String() != createdSSE || l.Ledger.Committed != 1 || l.Draining != 0 || l.DrainStops["completed"] != 1 || l.Routing.InFlight != 0 || l.Routing.Requests != 1 || l.Routing.RejectedFull != 1 {
		t.Fatal(l)
	}
}

func TestInstanceAdmission(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := poolService(t, u.server(t, &u).URL)
	s.Runtime.State().SetAdmissionLimits(2, 2)
	_, err := s.DB.Exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status,allowed_group_ids) SELECT $1,user_id,'second','second-local','active',allowed_group_ids FROM api_keys`, uuid.NewString())
	check(t, err)
	h := s.Handler()
	t.Cleanup(s.Close)
	publishChange(t, s, `UPDATE api_keys SET requests_per_minute=2,updated_at=ag_now()`)
	first := pauseUpload(t, h, "/v1/responses", "local-parity-only")
	second := pauseUpload(t, h, "/v1/responses", "second-local")
	tooLarge := streamRequest(t.Context())
	tooLarge.ContentLength = s.Runtime.Current().Settings.Limits.Body + 1
	w := httptest.NewRecorder()
	h.ServeHTTP(w, tooLarge)
	if w.Code != 413 {
		t.Fatal(w.Code, w.Body)
	}
	expectBusy(t, postPermit(h))
	for path, status := range map[string]int{"/health": 204, "/v1/models": 200} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer local-parity-only")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	var intents int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_intents`).Scan(&intents))
	l := s.Load()
	t.Logf("saturated: %+v routed=%d upstream=%d intents=%d", l.Routing, l.Routed, u.calls.Load(), intents)
	if l.Routing.InFlight != 2 || l.Routing.Requests != 2 || l.Routing.RejectedFull != 1 || l.Routing.Cooling != 0 || l.Routing.HalfOpen != 0 || l.Routed != 0 || u.calls.Load() != 0 || intents != 0 || l.Ledger.Committed != 0 {
		t.Fatal(l)
	}
	first()
	poolPost(t, s, h)
	second()
	if l := s.Load(); l.Routing.InFlight != 0 || l.Routing.Requests != 3 || u.calls.Load() != 1 || l.Ledger.Committed != 1 {
		t.Fatal(l)
	}
}

func TestImageAdmission(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := poolService(t, u.server(t, &u).URL)
	h := s.Handler()
	t.Cleanup(s.Close)
	gen := pauseUpload(t, h, "/v1/images/generations", "local-parity-only")
	edit := pauseUpload(t, h, "/v1/images/edits", "local-parity-only")
	for _, path := range []string{"/v1/images/generations", "/v1/images/edits"} {
		req := streamRequest(t.Context())
		req.URL.Path = path
		req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		expectBusy(t, w)
	}
	poolPost(t, s, h)
	if l := s.Load(); l.Routing.InFlight != 2 || l.Routing.Images != 2 || l.Routing.RejectedImages != 2 || l.Routing.Requests != 3 || u.calls.Load() != 1 {
		t.Fatal(l)
	}
	gen()
	edit()
	if l := s.Load(); l.Routing.InFlight != 0 || l.Routing.Images != 0 {
		t.Fatal(s.Load())
	}
}

type pausedUpgrade struct {
	http.ResponseWriter
	entered, resume chan struct{}
}

func (p pausedUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	close(p.entered)
	<-p.resume
	return nil, nil, http.ErrNotSupported
}

func TestDownstreamAdmission(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := publicationService(t, "http://127.0.0.1:1")
	s.MaxDownstreamWS = 1
	h := s.Handler()
	defer s.Close()
	srv := httptest.NewServer(h)
	defer srv.Close()
	upgrade := func(key string) *http.Request {
		r := httptest.NewRequest("GET", "/v1/responses", nil)
		r.Header = http.Header{"Authorization": {"Bearer " + key}, "Connection": {"Upgrade"}, "Upgrade": {"websocket"}, "Sec-Websocket-Version": {"13"}, "Sec-Websocket-Key": {"dGhlIHNhbXBsZSBub25jZQ=="}}
		return r
	}
	blocked := func(key string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, upgrade(key))
		return w
	}
	entered, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume); <-done })
	defer unblock()
	go func() {
		defer close(done)
		h.ServeHTTP(pausedUpgrade{httptest.NewRecorder(), entered, resume}, upgrade("local-parity-only"))
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("upgrade did not reach hijack")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if w := blocked("invalid"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	expectBusy(t, blocked("local-parity-only"))
	if v := s.Load().WebSocket; v.Sessions != 1 || v.MaxSessions != 1 || v.RejectedSessions != 1 {
		t.Fatal(v)
	}
	unblock()
	dial := func() *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
		check(t, err)
		t.Cleanup(func() { c.CloseNow() })
		return c
	}
	c := dial()
	expectBusy(t, blocked("local-parity-only"))
	if l := s.Load(); l.WebSocket.Sessions != 1 || l.WebSocket.RejectedSessions != 2 || l.Routing.InFlight != 0 || l.Routing.Requests != 0 || l.WebSocket.Misses != 0 {
		t.Fatal(l)
	}
	check(t, c.CloseNow())
	for s.Load().WebSocket.Sessions != 0 && ctx.Err() == nil {
		runtime.Gosched()
	}
	check(t, ctx.Err())
	last := dial()
	last.CloseRead(ctx)
	check(t, last.Ping(ctx))
	s.Close()
	if s.Load().WebSocket.Sessions != 0 {
		t.Fatal(s.Load())
	}
}

func TestQuietSSEDrain(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, createdSSE)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
	}))
	t.Cleanup(mock.Close)
	s := singleSlotService(t, mock.URL)
	h := s.Handler()
	t.Cleanup(s.Close)
	bound, done := make(chan context.Context, 1), make(chan struct{})
	c, _ := uploadSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		bound <- r.Context()
		h.ServeHTTP(w, r)
	}))
	req := streamRequest(t.Context())
	req.RequestURI = ""
	req.Host = "localhost"
	check(t, req.Write(c))
	res, err := http.ReadResponse(bufio.NewReader(c), req)
	check(t, err)
	out := make([]byte, len(createdSSE))
	_, err = io.ReadFull(res.Body, out)
	check(t, err)
	if string(out) != createdSSE || res.StatusCode != 200 {
		t.Fatal(res.Status, string(out))
	}
	downstream := <-bound
	check(t, c.Close())
	select {
	case <-downstream.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("no disconnect")
	}
	waitForDrain(t, s)
	expectBusy(t, postPermit(h))
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("drain never ended")
	}
	check(t, s.Drain(t.Context()))
	l := s.Load()
	t.Logf("after timeout: draining=%d stops=%v inFlight=%d committed=%d RPM=%d", l.Draining, l.DrainStops, l.Routing.InFlight, l.Ledger.Committed, l.Routing.Requests)
	if l.Draining != 0 || l.DrainStops["timeout"] != 1 || l.Routing.InFlight != 0 || l.Routing.InputBytes != 0 || l.Ledger.Committed != 1 || l.Routing.Requests != 1 {
		t.Fatal(l)
	}
}

func TestEditSizeError(t *testing.T) {
	t.Parallel()
	const body = "--x\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nclient-model\r\n--x\r\nContent-Disposition: form-data; name=\"image\"; filename=\"x.png\"\r\nContent-Type: image/png\r\n\r\npng\r\n--x--\r\n"
	s := singleSlotService(t, "http://127.0.0.1:1")
	s.Runtime.Current().Settings.Limits.Edit = int64(len(body) - 1)
	h := s.Handler()
	t.Cleanup(s.Close)
	for rpm, length := range []int64{int64(len(body)), -1} {
		req := httptest.NewRequest("POST", "/v1/images/edits", strings.NewReader(body))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
		req.Header.Set("Authorization", "Bearer local-parity-only")
		req.ContentLength = length
		w := inputPost(h, req)
		t.Logf("length=%d status=%d RPM=%d response=%s", length, w.Code, s.Load().Routing.Requests, w.Body)
		if w.Code != 413 || !strings.Contains(w.Body.String(), `"code":"request_too_large"`) || !strings.Contains(w.Body.String(), `"param":"body"`) || !strings.Contains(w.Body.String(), "Images edit request body exceeds the configured size limit.") || s.Load().Routing.Requests != rpm {
			t.Error("incorrect edit size error or RPM")
		}
	}
}
