package relay_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestExecutionHealth(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch calls.Add(1) {
		case 1, 2, 3:
			io.WriteString(w, createdSSE)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case 4, 5, 6:
			io.WriteString(w, finalSSE)
		default:
			io.WriteString(w, createdSSE)
		}
	}))
	defer up.Close()
	s := fixtureService(t, t.Context(), up.URL, "codex", `{"account_id":"mock-account"}`, true, generalHTTP)
	s.CancelDrainTimeout = 0
	h := s.Handler()
	defer s.Close()
	for range 3 {
		ctx, cancel := context.WithCancel(t.Context())
		h.ServeHTTP(cancellingWriter{httptest.NewRecorder(), cancel, true}, streamRequest(ctx))
		cancel()
	}
	for range 3 {
		h.ServeHTTP(failedWriter{httptest.NewRecorder(), os.ErrDeadlineExceeded}, streamRequest(t.Context()))
	}
	for range 3 {
		h.ServeHTTP(httptest.NewRecorder(), streamRequest(t.Context()))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, streamRequest(t.Context()))
	snap := s.Runtime.Current()
	key := snap.Authenticate("local-parity-only")
	if calls.Load() != 9 || w.Code != 503 || s.Load().Routing.Cooling != 1 || !s.State.Available(snap.Routes[[2]string{"responses-ws", "client-model"}], key, clientinfo.Client{Kind: clientinfo.Other}) {
		t.Fatalf("calls=%d status=%d health=%+v", calls.Load(), w.Code, s.Load().Routing)
	}
	check(t, s.Drain(t.Context()))
	var cancelled, failed, incomplete int
	check(t, s.DB.QueryRow(`SELECT sum(outcome='cancelled'),sum(delivery_outcome='write_failed' AND upstream_outcome='completed'),sum(delivery_outcome='delivered' AND upstream_outcome='incomplete') FROM request_logs`).Scan(&cancelled, &failed, &incomplete))
	if cancelled != 3 || failed != 3 || incomplete != 3 {
		t.Fatal(cancelled, failed, incomplete)
	}
}

func TestWSNetworkEvidence(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var connections atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sock, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer sock.CloseNow()
		connections.Add(1)
		for {
			if _, _, err = sock.Read(ctx); err != nil {
				return
			}
			if sock.Write(ctx, websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp"}}`)) != nil {
				return
			}
		}
	}))
	defer up.Close()
	s, url := codexRelay(t, ctx, up.URL)
	snap := s.Runtime.Current()
	key := snap.Authenticate("local-parity-only")
	route := snap.Routes[[2]string{"responses-ws", "client-model"}]
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	defer client.CloseNow()
	turn := func() {
		t.Helper()
		check(t, client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
		_, b, err := client.Read(ctx)
		check(t, err)
		if !strings.Contains(string(b), "response.completed") {
			t.Fatal(string(b))
		}
		for s.Load().WebSocket.Leased != 0 {
			check(t, ctx.Err())
			time.Sleep(time.Millisecond)
		}
	}
	cfg := snap.Settings
	cfg.Health.Threshold, cfg.Health.Cooldown = 2, 0
	fail := func() {
		l := s.State.Pick(route, key, nil, routing.Preference{})
		l.ConnectionFailed(&cfg)
		l.Release()
	}
	turn()
	fail()
	turn()
	fail()
	if connections.Load() != 1 {
		t.Fatalf("no reuse: %d", connections.Load())
	}
	turn()
	turn()
	if connections.Load() != 2 || s.Load().Routing.HalfOpen != 0 {
		t.Fatalf("network probe not fresh or not recovered: %d", connections.Load())
	}
}

func TestDrainResourceRejection(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Retry-After", "99")
		io.WriteString(w, createdSSE)
		w.(http.Flusher).Flush()
		select {
		case <-ctx.Done():
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, `data: {"type":"error","error":{"code":"usage_limit_reached"}}`+"\n\n")
	}))
	defer up.Close()
	s := fixtureService(t, t.Context(), up.URL, "codex", `{"account_id":"mock-account"}`, true, nil)
	h := s.Handler()
	defer s.Close()
	minRetry := time.Now().Add(99 * time.Second)
	h.ServeHTTP(cancellingWriter{httptest.NewRecorder(), cancel, true}, streamRequest(ctx))
	snap := s.Runtime.Current()
	c := snap.Routes[[2]string{"responses", "client-model"}].Candidates[0]
	decisions := s.Runtime.ChannelDecisions(c.Channel)
	checkSubscriptionCooldown(t, decisions, minRetry)
	check(t, s.Drain(t.Context()))
	var count int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_settlements WHERE cost_amount='0'`).Scan(&count))
	if count != 1 || s.Load().Routing.Cooling != 0 || s.Load().Ledger.Committed != 1 {
		t.Fatal(count, s.Load())
	}
}

func checkSubscriptionCooldown(t *testing.T, decisions []routing.ChannelDecision, minRetry time.Time) {
	t.Helper()
	if len(decisions) != 2 {
		t.Fatal(decisions)
	}
	for _, d := range decisions {
		if d.Reason != "subscription" || d.RetryAt == nil || d.RetryAt.Before(minRetry) {
			t.Fatal(d)
		}
	}
}

func TestHTTPFeedbackOrder(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	statuses := []int{503, 503, 200, 500, 400, 502, 504}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		if n > len(statuses) {
			t.Error("open execution target dispatched")
			return
		}
		status := statuses[n-1]
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == 200 {
			io.WriteString(w, `{"id":"ok"}`)
			return
		}
		io.WriteString(w, `{"error":{"code":"busy"}}`)
	}))
	defer mock.Close()
	svc, url := relayFixture(t, t.Context(), mock.URL, generalHTTP)
	for i, status := range statuses {
		if got := subscriptionPost(t, url, ""); got != status || int(calls.Load()) != i+1 {
			t.Fatalf("request %d: status %d, calls %d", i+1, got, calls.Load())
		}
	}
	if got := subscriptionPost(t, url, ""); got != 503 || svc.Load().Routing.Cooling != 1 || int(calls.Load()) != len(statuses) {
		t.Fatal(got, calls.Load(), svc.Load().Routing)
	}
}

func TestWSRejectionScope(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			w.Header().Set("Retry-After", "99")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"`+strings.Repeat("x", 1100)+`","code":"usage_limit_reached"}}`)
			return
		}
		sock, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer sock.CloseNow()
		if _, _, err = sock.Read(ctx); err != nil {
			t.Error(err)
			return
		}
		if err = sock.Write(ctx, websocket.MessageText, []byte(`{"type":"error","status":429,"error":{"code":"websocket_connection_limit_reached"}}`)); err != nil {
			t.Error(err)
		}
	}))
	defer up.Close()
	svc, url := codexRelay(t, ctx, up.URL)
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	defer client.CloseNow()
	minRetry := time.Now().Add(99 * time.Second)
	for _, code := range []string{"websocket_connection_limit_reached", "websocket_unavailable"} {
		check(t, client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
		_, msg, err := client.Read(ctx)
		check(t, err)
		if !strings.Contains(string(msg), code) {
			t.Fatal(string(msg))
		}
	}
	if calls.Load() != 2 || svc.Load().Routing.Cooling != 0 {
		t.Fatal(calls.Load(), svc.Load())
	}
	c := svc.Runtime.Current().Routes[[2]string{"responses-ws", "client-model"}].Candidates[0]
	checkSubscriptionCooldown(t, svc.Runtime.ChannelDecisions(c.Channel), minRetry)
}

func TestHTTPHalfOpenConnection(t *testing.T) {
	t.Parallel()
	var connections atomic.Int32
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"id":"ok"}`) }))
	up.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			connections.Add(1)
		}
	}
	up.Start()
	defer up.Close()
	s, ep := relayFixture(t, t.Context(), up.URL, generalHTTP)
	post := func(want int32) {
		t.Helper()
		if got := subscriptionPost(t, ep, ""); got != 200 || connections.Load() != want {
			t.Fatalf("status=%d connections=%d want=%d", got, connections.Load(), want)
		}
	}
	post(1)
	snap := s.Runtime.Current()
	cfg := snap.Settings
	cfg.Health.Threshold = 1
	cfg.Health.Cooldown = 0
	pick := func() *routing.Lease {
		return s.State.Pick(snap.Routes[[2]string{"responses", "client-model"}], snap.Authenticate("local-parity-only"), nil, routing.Preference{})
	}
	l := pick()
	l.ExecutionFailed(&cfg)
	l.Release()
	post(1)
	l = pick()
	l.ConnectionFailed(&cfg)
	l.Release()
	post(2)
	post(2)
}

func TestPreHeaderEOFHealth(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		calls.Add(1)
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	}))
	defer up.Close()
	svc, ep := relayFixture(t, t.Context(), up.URL, generalHTTP)
	for i, want := range []int{502, 502, 502, 503} {
		if got := subscriptionPost(t, ep, ""); got != want || int(calls.Load()) != min(i+1, 3) {
			t.Fatalf("request %d status=%d calls=%d", i, got, calls.Load())
		}
	}
	if svc.Load().Routing.Cooling != 1 {
		t.Fatal(svc.Load().Routing)
	}
}

func TestPreHeaderAbortHealth(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"client", "shutdown"} {
		t.Run(reason, func(t *testing.T) {
			ready := make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				close(ready)
				<-r.Context().Done()
			}))
			defer up.Close()
			s := fixtureService(t, t.Context(), up.URL, "codex", `{"account_id":"mock-account"}`, true, func(s *routing.Snapshot) { generalHTTP(s); s.Settings.Health.Threshold = 1 })
			h := s.Handler()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); h.ServeHTTP(httptest.NewRecorder(), streamRequest(ctx)) }()
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			stop := map[string]func(){"client": cancel, "shutdown": s.Close}
			stop[reason]()
			<-done
			if reason == "client" {
				s.Close()
			}
			if s.Load().Routing.Cooling != 0 {
				t.Fatal(s.Load().Routing)
			}
		})
	}
}

func rejectedHandshake(t *testing.T, endpoint string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	defer client.CloseNow()
	check(t, client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	_, msg, err := client.Read(ctx)
	check(t, err)
	if !strings.Contains(string(msg), "websocket_unavailable") {
		t.Fatal(string(msg))
	}
}

func TestWSInvalidHandshakeHealth(t *testing.T) {
	t.Parallel()
	for _, status := range []int{200, 101, 502, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(status)
				io.WriteString(w, "not a websocket")
			}))
			defer up.Close()
			s, ep := codexRelay(t, t.Context(), up.URL)
			for range 3 {
				rejectedHandshake(t, ep)
			}
			client, res, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(ep, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
			if err == nil {
				client.CloseNow()
				t.Fatal("accepted a fourth upgrade")
			}
			if res == nil || res.StatusCode != 426 {
				t.Fatal(err)
			}
			res.Body.Close()
			snap := s.Runtime.Current()
			k := snap.Authenticate("local-parity-only")
			if calls.Load() != 3 || s.Load().Routing.Cooling != 1 || !s.State.Available(snap.Routes[[2]string{"responses", "client-model"}], k, clientinfo.Client{Kind: clientinfo.Other}) {
				t.Fatal(calls.Load(), s.Load().Routing)
			}
		})
	}
}

func TestWSAuthRejection(t *testing.T) {
	t.Parallel()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer up.Close()
	s, ep := codexRelay(t, t.Context(), up.URL)
	rejectedHandshake(t, ep)
	var reauth bool
	check(t, s.DB.QueryRow(`SELECT reauth_required FROM oauth_credentials`).Scan(&reauth))
	if !reauth || s.Load().Routing.Cooling != 0 {
		t.Fatal(reauth, s.Load().Routing)
	}
}

func TestWSConnectFailure(t *testing.T) {
	t.Parallel()
	up := httptest.NewServer(http.NotFoundHandler())
	up.Close()
	s, ep := relayFixture(t, t.Context(), up.URL, func(s *routing.Snapshot) { s.Settings.Health.Threshold = 1 })
	rejectedHandshake(t, ep)
	snap := s.Runtime.Current()
	k := snap.Authenticate("local-parity-only")
	if s.Load().Routing.Cooling != 1 || s.State.Available(snap.Routes[[2]string{"responses", "client-model"}], k, clientinfo.Client{Kind: clientinfo.Other}) {
		t.Fatal(s.Load().Routing)
	}
}

func TestRustIPCStallHealth(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(t.TempDir(), "t.sock")
	l, err := net.Listen("unix", socket)
	check(t, err)
	defer l.Close()
	s := fixtureService(t, t.Context(), "http://127.0.0.1:1", "codex", `{"account_id":"mock-account"}`, true, func(s *routing.Snapshot) {
		generalHTTP(s)
		c := s.Routes[[2]string{"responses", "client-model"}].Candidates[0]
		c.Transport = "rust"
		c.Connect = 200 * time.Millisecond
		c.Head = 200 * time.Millisecond
		s.Settings.Health.Threshold = 1
	})
	s.TransportSocket = socket
	h := s.Handler()
	defer s.Close()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, streamRequest(t.Context()))
	check(t, s.Drain(t.Context()))
	if w.Code != 504 || !strings.Contains(w.Body.String(), `"code":"transport_timeout"`) || s.Load().Routing.Cooling != 0 {
		t.Fatalf("status=%d routing=%+v", w.Code, s.Load().Routing)
	}
}
