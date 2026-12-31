package relay_test

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

type failedWriter struct {
	*httptest.ResponseRecorder
	err error
}

func (w failedWriter) Write([]byte) (int, error) { return 0, w.err }

func TestDeliveryFacts(t *testing.T) {
	t.Parallel()
	const response = `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`
	const frame = `data: {"type":"response.completed","response":` + response + `}` + "\n\n"
	for _, tc := range []struct{ name, media, body, want string }{
		{"json", "application/json", response, "succeeded completed delivered final 0.006 0.006 -"},
		{"bad-json", "application/json", response[:len(response)-1], "failed incomplete delivered invalid - 0 upstream_body_error"},
		{"json-timeout", "application/json", response, "failed completed write_failed final 0.006 0 downstream_write_timeout"},
		{"disconnect", "text/event-stream", frame, "cancelled completed disconnected final 0.006 0 client_disconnected"},
		{"sse-timeout", "text/event-stream", frame, "failed completed write_failed final 0.006 0 downstream_write_timeout"},
		{"transform", "text/event-stream", frame, "failed completed transform_failed final 0.006 0 response_transform_failed"},
		{"eof", "text/event-stream", "data: {\"type\":\"response.created\"}\n\n", "failed incomplete delivered missing - 0 upstream_incomplete"},
		{"error", "text/event-stream", strings.Replace(frame, "completed", "failed", 1), "failed failed delivered final 0.006 0 upstream_sse_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.media)
				io.WriteString(w, tc.body)
			}))
			defer mock.Close()
			s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, true, func(snap *routing.Snapshot) {
				c := snap.Routes[[2]string{"responses", "client-model"}].Candidates[0]
				c.Provider, c.Auth = "general", "bearer"
				if tc.name == "transform" {
					p, err := transform.Compile("open_ai_responses", "responses", nil, []byte(`{"version":1,"api_format":"open_ai_responses","sse":[{"event":"response.completed","json":[{"op":"replace","path":"/absent","value":1}]}]}`))
					check(t, err)
					c.Plan = p
				}
			})
			req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi","stream":`+strconv.FormatBool(tc.media == "text/event-stream")+`}`))
			req.Header.Set("Authorization", "Bearer local-parity-only")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Encoding", "gzip")
			var w http.ResponseWriter = httptest.NewRecorder()
			if strings.HasSuffix(tc.name, "timeout") {
				w = failedWriter{httptest.NewRecorder(), os.ErrDeadlineExceeded}
			}
			if tc.name == "disconnect" {
				w = failedWriter{httptest.NewRecorder(), io.ErrClosedPipe}
			}
			defer s.Close()
			s.Handler().ServeHTTP(w, req)
			check(t, s.Drain(t.Context()))
			var got string
			check(t, s.DB.QueryRow(`SELECT outcome||' '||upstream_outcome||' '||delivery_outcome||' '||usage_state||' '||coalesce(calculated_amount,'-')||' '||cost_amount||' '||coalesce(error_code,'-') FROM request_logs WHERE upstream_status_code=200 AND response_status_code=200`).Scan(&got))
			if got != tc.want || s.Load().Ledger.Committed != 1 {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestSSERewritePreservesIncompleteUsage(t *testing.T) {
	t.Parallel()
	const delta = `data: {"delta":"raw","type":"response.output_text.delta"}` + "\n\n"
	const terminal = `data: {"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":4,"output_tokens":1}}}` + "\n\n"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, delta+terminal)
	}))
	defer mock.Close()
	s := publicationService(t, mock.URL)
	defer s.Close()
	plan, err := transform.Compile("open_ai_responses", "responses", nil, []byte(`{"version":1,"api_format":"open_ai_responses","sse":[{"event":"response.output_text.delta","json":[{"op":"replace","path":"/delta","value":"filtered"}]}]}`))
	check(t, err)
	s.Runtime.Current().Routes[[2]string{"responses", "client-model"}].Candidates[0].Plan = plan
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, streamRequest(t.Context()))
	if w.Code != 200 || w.Body.String() != strings.Replace(delta, "raw", "filtered", 1)+terminal {
		t.Fatalf("status=%d body=%q", w.Code, w.Body)
	}
	check(t, s.Drain(t.Context()))
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_metering_facts m JOIN request_settlements r ON r.request_id=m.id
 WHERE m.outcome='failed' AND m.delivery_outcome='delivered' AND m.usage_state='final' AND m.input_tokens=4 AND m.output_tokens=1 AND r.cost_amount='0'`).Scan(&n))
	if n != 1 {
		t.Fatalf("incomplete responses with preserved usage and zero charge: %d", n)
	}
}

func TestChatDoneStopsBeforeEOF(t *testing.T) {
	t.Parallel()
	const wire = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, wire+": heartbeat\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("gateway waited for EOF")
		}
	}))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, chatHTTP)
	defer s.Close()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"client-model","messages":[],"stream":true}`))
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	s.Handler().ServeHTTP(w, req)
	if w.Body.String() != wire {
		t.Fatalf("forwarded: %s", w.Body)
	}
	check(t, s.Drain(t.Context()))
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs WHERE outcome='succeeded' AND usage_state='final' AND cost_amount='0.006'`).Scan(&n))
	if n != 1 {
		t.Fatalf("charged requests: %d", n)
	}
}

func TestSSEBootstrapDeadline(t *testing.T) {
	t.Parallel()
	const frame = "data: {\"type\":\"response.completed\"}\n\n"
	release := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, frame[:9])
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-time.After(2 * time.Second):
			t.Error("no headers during stalled first event")
		}
		io.WriteString(w, frame[9:])
	}))
	defer mock.Close()
	_, endpoint := relayFixture(t, t.Context(), mock.URL, func(s *routing.Snapshot) {
		c := s.Routes[[2]string{"responses", "client-model"}].Candidates[0]
		c.Provider, c.Auth = "general", "bearer"
	})
	req, err := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(`{"model":"client-model","stream":true}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	close(release)
	check(t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	check(t, err)
	if string(data) != frame {
		t.Fatalf("prefix lost: %q", data)
	}
}

type cancellingWriter struct {
	*httptest.ResponseRecorder
	cancel     context.CancelFunc
	afterFlush bool
}

func (w cancellingWriter) Write(b []byte) (int, error) {
	if !w.afterFlush {
		w.cancel()
	}
	return w.ResponseRecorder.Write(b)
}

func (w cancellingWriter) Flush() {
	w.ResponseRecorder.Flush()
	if w.afterFlush {
		w.cancel()
	}
}

func TestDeliveryBoundary(t *testing.T) {
	t.Parallel()
	const response = `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`
	const frame = `data: {"type":"response.completed","response":` + response + `}` + "\n\n"
	for _, tc := range []struct {
		name, media, body string
		afterFlush        bool
		want              string
	}{
		{"json-write", "application/json", response, false, "cancelled disconnected 0"},
		{"json-flushed", "application/json", response, true, "succeeded delivered 0.006"},
		{"sse-write", "text/event-stream", frame, false, "cancelled disconnected 0"},
		{"sse-flushed", "text/event-stream", frame, true, "succeeded delivered 0.006"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.media)
				io.WriteString(w, tc.body)
			}))
			defer mock.Close()
			s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, generalHTTP)
			defer s.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi","stream":`+strconv.FormatBool(tc.media == "text/event-stream")+`}`))
			req.Header.Set("Authorization", "Bearer local-parity-only")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Encoding", "gzip")
			w := cancellingWriter{httptest.NewRecorder(), cancel, tc.afterFlush}
			s.Handler().ServeHTTP(w, req)
			check(t, s.Drain(t.Context()))
			var got string
			check(t, s.DB.QueryRow(`SELECT l.outcome||' '||l.delivery_outcome||' '||r.cost_amount
 FROM request_logs l JOIN request_settlements r ON r.request_id=l.id AND r.cost_amount=l.cost_amount
 WHERE l.upstream_outcome='completed' AND l.usage_state='final' AND l.calculated_amount='0.006'`).Scan(&got))
			if ctx.Err() == nil || got != tc.want {
				t.Fatalf("cancel=%v got=%s want=%s", ctx.Err(), got, tc.want)
			}
		})
	}
}

func generalHTTP(snap *routing.Snapshot) {
	c := snap.Routes[[2]string{"responses", "client-model"}].Candidates[0]
	c.Provider, c.Auth = "general", "bearer"
}

func TestErrorReplayWriteFailure(t *testing.T) {
	t.Parallel()
	const body = `{"error":{"code":"overloaded"},"usage":{"input_tokens":4,"output_tokens":1}}`
	for _, tc := range []struct{ name, body, want string }{
		{"full", body, "final 4/1 0.006"},
		{"prefix", body + strings.Repeat(" ", 64<<10) + "invalid", "missing -/- -"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(400)
				io.WriteString(w, tc.body)
			}))
			defer mock.Close()
			s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, generalHTTP)
			defer s.Close()
			req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi"}`))
			req.Header.Set("Authorization", "Bearer local-parity-only")
			req.Header.Set("Content-Type", "application/json")
			s.Handler().ServeHTTP(failedWriter{httptest.NewRecorder(), os.ErrDeadlineExceeded}, req)
			check(t, s.Drain(t.Context()))
			var got string
			check(t, s.DB.QueryRow(`SELECT l.usage_state||' '||coalesce(l.input_tokens,'-')||'/'||coalesce(l.output_tokens,'-')||' '||coalesce(l.calculated_amount,'-')
 FROM request_logs l JOIN request_settlements r ON r.request_id=l.id AND r.cost_amount=l.cost_amount
 WHERE l.outcome='failed' AND l.upstream_outcome='failed' AND l.delivery_outcome='write_failed' AND r.cost_amount='0'`).Scan(&got))
			if got != tc.want {
				t.Fatalf("got=%s want=%s", got, tc.want)
			}
		})
	}
}

func TestRequiredSSECommitsIdentityBeforeFirstFrame(t *testing.T) {
	t.Parallel()
	wire := `data: {"type":"response.created","padding":"` + strings.Repeat("a", 1300) + "\"}\n\n" +
		`data: {"type":"response.completed","response":{"id":"resp"}}` + "\n\n"
	release := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-time.After(2 * time.Second):
			t.Error("gateway waited for the first event before committing headers")
		}
		io.WriteString(w, wire)
	}))
	defer mock.Close()
	_, endpoint := codexRelay(t, t.Context(), mock.URL)
	req, err := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(`{"model":"client-model","stream":true,"input":"hi"}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := http.DefaultClient.Do(req)
	close(release)
	check(t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	check(t, err)
	if res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Content-Encoding") != "" || string(data) != wire {
		t.Fatalf("headers=%v received=%d want=%d", res.Header, len(data), len(wire))
	}
}

func chatHTTP(snap *routing.Snapshot) {
	route := snap.Routes[[2]string{"responses", "client-model"}]
	route.Operation = "chat_completion"
	route.Candidates[0].Operation, route.Candidates[0].TargetOperation = route.Operation, route.Operation
	route.Candidates[0].Provider, route.Candidates[0].Auth = "general", "bearer"
	snap.Routes[[2]string{"chat_completion", "client-model"}] = route
}

func TestChatOutboundChoices(t *testing.T) {
	t.Parallel()
	const first = `{"index":0,"finish_reason":"stop"}`
	const last = `{"index":1,"finish_reason":"length"}`
	const usage = `,"usage":{"prompt_tokens":4,"completion_tokens":1}}`
	const one = `{"choices":[` + first + `]` + usage
	const two = `{"choices":[` + last + `,` + first + `]` + usage
	const frame = "data: " + one + "\n\n"
	const delta = `{"index":0,"delta":{"content":"a"}}`
	const end = `data: {"choices":[` + last + `]` + usage + "\n\ndata: [DONE]\n\n"
	const done = `data: {"choices":[]` + usage + "\n\ndata: [DONE]\n\n"
	const failed = "failed incomplete partial - 0 upstream_incomplete"
	const success = "succeeded completed final 0.006 0.006 -"
	chunk := func(choices string) string { return `data: {"choices":[` + choices + `]}` + "\n\n" }
	interleaved := chunk(`{"index":1,"delta":{"content":"a"}},{"index":0,"delta":{"content":"b"}}`) +
		chunk(last) + chunk(`{"index":0,"delta":{"content":"c"}}`) + frame
	for _, tc := range []struct{ name, media, body, want string }{
		{"early-eof", "text/event-stream", frame, failed},
		{"short-done", "text/event-stream", frame + done, failed},
		{"duplicate-index", "text/event-stream", chunk(delta+","+first) + end, failed},
		{"split-index", "text/event-stream", chunk(delta) + chunk(first) + end, success},
		{"complete", "text/event-stream", interleaved + done, success},
		{"short-json", "application/json", one, failed},
		{"complete-json", "application/json", two, success},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ N int }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.N != 2 {
					t.Errorf("outbound n=%d: %v", body.N, err)
				}
				w.Header().Set("Content-Type", tc.media)
				io.WriteString(w, tc.body)
			}))
			defer mock.Close()
			s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, func(snap *routing.Snapshot) {
				chatHTTP(snap)
				p, err := transform.Compile("open_ai_chat_completions", "chat_completion", nil, []byte(`{"version":1,"api_format":"open_ai_chat_completions","request_json":[{"op":"replace","path":"/n","value":2}]}`))
				check(t, err)
				snap.Routes[[2]string{"chat_completion", "client-model"}].Candidates[0].Plan = p
			})
			defer s.Close()
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"client-model","messages":[],"n":1,"stream":`+strconv.FormatBool(tc.media == "text/event-stream")+`}`))
			req.Header.Set("Authorization", "Bearer local-parity-only")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			check(t, s.Drain(t.Context()))
			var got string
			check(t, s.DB.QueryRow(`SELECT outcome||' '||upstream_outcome||' '||usage_state||' '||coalesce(calculated_amount,'-')||' '||cost_amount||' '||coalesce(error_code,'-') FROM request_logs`).Scan(&got))
			if recorded := s.Load().Ledger.Committed; got != tc.want || recorded != 1 || w.Body.String() != tc.body {
				t.Fatalf("got %s, want %s; facts=%d; body=%s", got, tc.want, recorded, w.Body)
			}
		})
	}
}

func TestQuotaBeforeProjection(t *testing.T) {
	t.Parallel()
	t.Run("confirmed", func(t *testing.T) { quotaBeforeProjection(t, false) })
	t.Run("missed settlement notification", func(t *testing.T) { quotaBeforeProjection(t, true) })
}

func quotaBeforeProjection(t *testing.T, missed bool) {
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, generalHTTP)
	defer s.Close()
	h := s.Handler()
	if missed {
		s.Ledger.OnSettled = nil
	}
	key := s.Runtime.Current().Authenticate("local-parity-only")
	key.Quota = big.NewRat(6, 1000)
	_, err := s.DB.Exec(`CREATE TRIGGER stop_log BEFORE INSERT ON request_logs BEGIN SELECT RAISE(ABORT,'projection unavailable'); END`)
	check(t, err)
	request := func() int {
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi"}`))
		r.Header.Set("Authorization", "Bearer local-parity-only")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	state := func() string {
		var v string
		check(t, s.DB.QueryRow(`SELECT quota_used_amount||'/'||(SELECT count(*) FROM request_settlements)||'/'||(SELECT count(*) FROM request_logs) FROM api_keys`).Scan(&v))
		return v
	}
	_, err = s.DB.Exec(`CREATE TRIGGER stop_intent BEFORE INSERT ON request_intents BEGIN SELECT RAISE(ABORT,'unavailable'); END`)
	check(t, err)
	if got := request(); got != 503 || calls.Load() != 0 {
		t.Fatal(got, calls.Load())
	}
	_, err = s.DB.Exec(`DROP TRIGGER stop_intent`)
	check(t, err)
	a := request()
	if !missed {
		if _, reason, _ := s.State.Admit(key, "responses"); reason != "insufficient_quota" {
			t.Fatalf("quota state before projection: %q", reason)
		}
	}
	check(t, s.Drain(t.Context()))
	if state() != "0.006/1/0" || s.Logs.Stats().Failures != 1 {
		t.Fatal(state())
	}
	t.Log(a, state())
	b := request()
	t.Log(b, state())
	if state() != "0.006/1/0" {
		t.Fatal(state())
	}
	key.Quota = big.NewRat(12, 1000)
	if got := request(); got != 200 || state() != "0.012/2/0" {
		t.Fatal(got, state())
	}
	check(t, s.Drain(t.Context()))
	if s.Logs.Stats().Failures != 2 {
		t.Fatal(s.Logs.Stats())
	}
	_, err = s.DB.Exec(`DROP TRIGGER stop_log`)
	check(t, err)
	check(t, s.Drain(t.Context()))
	t.Log(state())
	if a != 200 || b != 429 || calls.Load() != 2 || state() != "0.012/2/0" {
		t.Fatal(a, b, calls.Load(), state())
	}
}
