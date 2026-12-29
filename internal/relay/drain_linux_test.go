package relay_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

const createdSSE = "data: {\"type\":\"response.created\"}\n\n"
const finalSSE = `data: {"type":"response.completed","response":{"usage":{"input_tokens":4,"output_tokens":1}}}` + "\n\n"

func TestCancelDrain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, prefix, want, reason string
		source                     any
	}{
		{"usage", "", "completed final 0.006", "completed", "sse"},
		{"events", strings.Repeat(":ping\n\n", 256), "incomplete missing -", "events", nil},
		{"bytes", strings.Repeat(":"+strings.Repeat("x", 8190)+"\n", 128) + "\n", "incomplete missing -", "bytes", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, createdSSE)
				w.(http.Flusher).Flush()
				select {
				case <-ctx.Done():
				case <-r.Context().Done():
					return
				}
				io.WriteString(w, tc.prefix+finalSSE)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
					t.Error("upstream not released")
				}
			}))
			defer mock.Close()
			s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, generalHTTP)
			defer s.Close()
			read := lifecycleReader(t, s)
			w := cancellingWriter{httptest.NewRecorder(), cancel, true}
			s.Handler().ServeHTTP(w, streamRequest(ctx))
			l := read()
			if v := s.Load(); v.Draining != 0 || v.DrainStops[tc.reason] != 1 {
				t.Fatal(v)
			}
			if l["drain_ms"] == nil || l["ttft_ms"] != nil || l["delivery_end_ms"] == nil ||
				l["drain_reason"] != tc.reason || l["usage_source"] != tc.source || (l["upstream_terminal_ms"] != nil) != (tc.reason == "completed") {
				t.Fatal(l)
			}
			var got string
			check(t, s.DB.QueryRow(`SELECT upstream_outcome||' '||usage_state||' '||coalesce(calculated_amount,'-') FROM request_logs WHERE outcome='cancelled' AND cost_amount='0'`).Scan(&got))
			if got != tc.want || w.Body.String() != createdSSE || s.Load().Ledger.Committed != 1 || s.Load().Routed != 0 {
				t.Fatalf("result %s, delivered %q, load %+v", got, w.Body.String(), s.Load())
			}
		})
	}
}
func streamRequest(ctx context.Context) *http.Request {
	req := httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", strings.NewReader(`{"model":"client-model","stream":true}`))
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestDrainDeadlines(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		budget, hard, minimum time.Duration
	}{
		{"timeout", 150 * time.Millisecond, 5 * time.Second, 100 * time.Millisecond},
		{"shutdown", 5 * time.Second, 5 * time.Second, 0},
		{"hard", 5 * time.Second, 300 * time.Millisecond, 100 * time.Millisecond},
		{"disabled", 0, 5 * time.Second, 0},
		{"gzip", 170 * time.Millisecond, 5 * time.Second, 100 * time.Millisecond},
		{"heartbeat", 170 * time.Millisecond, 5 * time.Second, 100 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := make(chan struct{})
			released := make(chan struct{})
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(released)
				if tc.name == "gzip" {
					w.Header().Set("Content-Encoding", "gzip")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.(http.Flusher).Flush()
				close(ready)
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-r.Context().Done():
						return
					case <-ticker.C:
						if tc.name == "heartbeat" {
							io.WriteString(w, ":ping\n\n")
							w.(http.Flusher).Flush()
						}
					}
				}
			}))
			defer mock.Close()
			s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, generalHTTP)
			s.CancelDrainTimeout = tc.budget
			defer s.Close()
			ctx, cancel := context.WithTimeout(t.Context(), tc.hard)
			defer cancel()
			h := s.Handler()
			snap := s.Runtime.Current()
			cfg := snap.Settings
			cfg.Health.Threshold, cfg.Health.Cooldown = 1, 0
			route := snap.Routes[[2]string{"responses", "client-model"}]
			key := snap.Authenticate("local-parity-only")
			l := s.State.Pick(route, key, nil, routing.Preference{})
			l.ExecutionFailed(&cfg)
			l.Release()
			done := make(chan struct{})
			w := httptest.NewRecorder()
			w.Code = 0
			go func() { defer close(done); h.ServeHTTP(w, streamRequest(ctx)) }()
			select {
			case <-ready:
			case <-time.After(time.Second):
				t.Fatal("no headers")
			}
			time.Sleep(30 * time.Millisecond)
			start := time.Now()
			cancel()
			if tc.name == "shutdown" {
				time.Sleep(30 * time.Millisecond)
				if s.Load().Routing.HalfOpen != 1 || s.Load().Routing.InFlight != 1 || s.Load().Ledger.Committed != 0 {
					t.Fatal("released during drain")
				}
				s.Close()
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("no absolute deadline")
			}
			elapsed := time.Since(start)
			t.Log("elapsed", elapsed)
			retry := s.State.Pick(route, key, nil, routing.Preference{})
			if retry == nil || s.Load().Routing.HalfOpen != 1 {
				t.Fatal("cancelled drain did not release neutral execution probe", s.Load().Routing)
			}
			retry.Release()
			if elapsed < tc.minimum || w.Code != 0 || w.Body.Len() != 0 || s.Load().Routing.InFlight != 0 {
				t.Fatalf("early finish, output, or admission leak: %v %q %+v", elapsed, w.Body.String(), s.Load())
			}
			select {
			case <-released:
			case <-time.After(time.Second):
				t.Fatal("read still blocked")
			}
			check(t, s.Drain(t.Context()))
			var n int
			check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs WHERE outcome='cancelled' AND cost_amount='0'`).Scan(&n))
			if n != 1 {
				t.Fatalf("cancelled rows=%d", n)
			}
		})
	}
}

func TestWSDisconnectDrain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	release := make(chan struct{})
	closed := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		defer close(closed)
		if _, _, err = c.Read(ctx); err != nil {
			t.Error(err)
			return
		}
		if err = c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp"}}`)); err != nil {
			t.Error(err)
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.function_call_arguments.delta","delta":"{}"}`))
		c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}}`))
		c.Read(ctx)
	}))
	defer mock.Close()
	s, endpoint := codexRelay(t, ctx, mock.URL)
	read := lifecycleReader(t, s)
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	_, b, err := c.Read(ctx)
	check(t, err)
	if !strings.Contains(string(b), "response.created") {
		t.Fatalf("%s", b)
	}
	c.CloseNow()
	time.Sleep(50 * time.Millisecond)
	load := s.Load()
	close(release)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("drained socket still open")
	}
	drainInterruptSession(t, ctx, s)
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs l JOIN request_settlements r ON r.request_id=l.id WHERE l.outcome='cancelled' AND l.upstream_outcome='completed' AND l.usage_state='final' AND l.calculated_amount='0.006' AND r.cost_amount='0'`).Scan(&n))
	after := s.Load()
	l := read()
	if l["drain_reason"] != "completed" || l["drain_ms"] == nil || l["usage_source"] != "websocket" || l["delivery_end_ms"].(float64) >= l["upstream_terminal_ms"].(float64) || l["ttft_ms"].(float64) <= l["delivery_end_ms"].(float64) {
		t.Fatal(l)
	}
	if n != 1 || load.Routing.InFlight != 1 || load.Ledger.Committed != 0 || after.Routing.InFlight != 0 || after.WebSocket.Idle != 0 || after.WebSocket.Discarded != 1 || after.Ledger.Committed != 1 {
		t.Fatalf("rows=%d during=%+v after=%+v", n, load, after)
	}
}

func TestChatTailIsBounded(t *testing.T) {
	t.Parallel()
	const summary = `data: {"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1}}` + "\n\n"
	t.Run("summary only", func(t *testing.T) { t.Parallel(); checkChatTail(t, summary) })
	t.Run("finished choice", func(t *testing.T) {
		t.Parallel()
		checkChatTail(t, `data: {"choices":[{"finish_reason":"stop"}]}`+"\n\n"+summary)
	})
}

func checkChatTail(t *testing.T, summary string) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, summary)
		w.(http.Flusher).Flush()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-deadline.C:
				t.Error("heartbeats extended the tail")
				return
			case <-tick.C:
				io.WriteString(w, ":ping\n\n")
				w.(http.Flusher).Flush()
			}
		}
	}))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, chatHTTP)
	defer s.Close()
	w := httptest.NewRecorder()
	req := streamRequest(t.Context())
	req.URL.Path = "/v1/chat/completions"
	s.Handler().ServeHTTP(w, req)
	check(t, s.Drain(t.Context()))
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs WHERE outcome='failed' AND upstream_outcome='incomplete' AND usage_state='final' AND calculated_amount='0.006' AND cost_amount='0'`).Scan(&n))
	if n != 1 || !strings.HasPrefix(w.Body.String(), summary) {
		t.Fatalf("incomplete=%d, body=%q", n, w.Body.String())
	}
}

func TestChatClientClosedBeforeSummary(t *testing.T) {
	t.Parallel()
	gone := make(chan struct{})
	done := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"choices":[{"finish_reason":"stop"}]}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-gone:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, `data: {"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1}}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
			t.Error("waited for DONE after disconnect and final usage")
		}
	}))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, chatHTTP)
	defer s.Close()
	h := s.Handler()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		stop := context.AfterFunc(r.Context(), func() { close(gone) })
		defer stop()
		h.ServeHTTP(w, r)
	}))
	defer gateway.Close()
	req, err := http.NewRequestWithContext(t.Context(), "POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"client-model","messages":[],"stream":true}`))
	check(t, err)
	req.Header = streamRequest(t.Context()).Header
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	check(t, res.Body.Close())
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("request not released")
	}
	check(t, s.Drain(t.Context()))
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs l JOIN request_settlements r ON r.request_id=l.id WHERE l.outcome='cancelled' AND l.usage_state='final' AND l.calculated_amount='0.006' AND r.cost_amount='0'`).Scan(&n))
	if n != 1 {
		t.Fatal("missing final usage or charged cancelled request")
	}
}

func TestCancelOutsideStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ stage, upstream string }{{"before-headers", "unknown"}, {"json-body", "incomplete"}} {
		t.Run(tc.stage, func(t *testing.T) {
			ready := make(chan struct{})
			released := make(chan struct{})
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(released)
				io.Copy(io.Discard, r.Body)
				if tc.stage == "json-body" {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"id":"r"`)
					w.(http.Flusher).Flush()
				}
				close(ready)
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("upstream stuck")
				}
			}))
			defer mock.Close()
			s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, generalHTTP)
			defer s.Close()
			h := s.Handler()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); h.ServeHTTP(httptest.NewRecorder(), streamRequest(ctx)) }()
			select {
			case <-ready:
			case <-time.After(time.Second):
				t.Fatal("not dispatched")
			}
			time.Sleep(30 * time.Millisecond)
			cancel()
			select {
			case <-released:
			case <-time.After(time.Second):
				t.Fatal("unexpected drain")
			}
			<-done
			check(t, s.Drain(t.Context()))
			var got string
			check(t, s.DB.QueryRow(`SELECT upstream_outcome FROM request_logs WHERE outcome='cancelled' AND cost_amount='0'`).Scan(&got))
			if got != tc.upstream {
				t.Fatalf("upstream %s", got)
			}
		})
	}
}

func TestChatDisconnectAfterFinalUsage(t *testing.T) {
	t.Parallel()
	const wire = `data: {"choices":[{"finish_reason":"stop"}]}` + "\n\n" + `data: {"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1}}` + "\n\n"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, wire)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("tail read still blocked")
		}
	}))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, chatHTTP)
	defer s.Close()
	ctx, cancel := context.WithCancel(t.Context())
	req := streamRequest(ctx)
	req.URL.Path = "/v1/chat/completions"
	delivered := make(chan struct{})
	w := cancellingWriter{httptest.NewRecorder(), sync.OnceFunc(func() { close(delivered) }), true}
	h := s.Handler()
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	defer func() { cancel(); <-done }()
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("no summary")
	}
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("waited for DONE after final usage and disconnect")
	}
	check(t, s.Drain(t.Context()))
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs WHERE outcome='cancelled' AND upstream_outcome='incomplete' AND usage_state='final' AND calculated_amount='0.006' AND cost_amount='0'`).Scan(&n))
	if n != 1 || s.Load().Routing.InFlight != 0 || s.Load().Draining != 0 || len(s.Load().DrainStops) != 0 || w.Body.String() != wire {
		t.Fatalf("rows=%d body=%q load=%+v", n, w.Body.String(), s.Load())
	}
}
