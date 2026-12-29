package relay_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/settings"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

func loginAdmin(t *testing.T, s *relay.Service) (*auth.Service, string) {
	t.Helper()
	cfg := testutil.AuthConfig(t)
	check(t, auth.BootstrapAdmin(t.Context(), s.DB, s.SQLite, "admin@example.test", "Admin", "test password for login"))
	a := testutil.Auth(t, s.DB, s.SQLite, cfg)
	login := httptest.NewRecorder()
	a.Login(login, httptest.NewRequest("POST", "/", nil), "admin@example.test", "test password for login")
	var session struct {
		Token string `json:"access_token"`
	}
	check(t, json.Unmarshal(login.Body.Bytes(), &session))
	return a, session.Token
}

func diagnosticAdmin(t *testing.T, s *relay.Service) func(string, string, string, string) *httptest.ResponseRecorder {
	t.Helper()
	a, token := loginAdmin(t, s)
	m := http.NewServeMux()
	s.Diagnostics.Register(m, a)
	settings.Register(m, s.DB, s.SQLite, a, s.Reload, s)
	return func(method, path, tag, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(routing.WithRuntime(t.Context(), s.Runtime), method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("If-Match", tag)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("admin %s %s: %d", method, path, w.Code)
		}
		return w
	}
}

func diagnosticReader(t *testing.T, s *relay.Service) func(string) map[string]any {
	t.Helper()
	call := diagnosticAdmin(t, s)
	return func(id string) map[string]any {
		t.Helper()
		w := call("GET", "request-logs/"+id+"/diagnostics", "", "")
		var v map[string]any
		check(t, json.Unmarshal(w.Body.Bytes(), &v))
		return v
	}
}

func TestOversizedResponseFrame(t *testing.T) {
	t.Parallel()
	const head = `{"type":"response.output_text.delta","delta":"`
	tail := `","logprobs":[{"token":"x","logprob":-0.25` + strings.Repeat("0", 1020) + `}]}`
	payload := head + strings.Repeat("x", (8<<20)-len(head)-len(tail)) + tail + " "
	wire := createdSSE + "data: " + payload + "\n\n" + finalSSE
	run := func(t *testing.T, want string, setup func(*relay.Service)) *relay.Service {
		t.Helper()
		var calls atomic.Int32
		mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, wire)
		}))
		defer mock.Close()
		s := singleSlotService(t, mock.URL)
		setup(s)
		server := httptest.NewServer(s.Handler())
		t.Cleanup(s.Close)
		defer server.Close()
		req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/v1/responses", strings.NewReader(`{"model":"client-model","stream":true}`))
		check(t, err)
		req.Header = streamRequest(t.Context()).Header
		res, err := server.Client().Do(req)
		check(t, err)
		defer res.Body.Close()
		out, err := io.ReadAll(res.Body)
		check(t, err)
		check(t, s.Drain(t.Context()))
		l := s.Load()
		t.Logf("http=%d bytes=%d calls=%d ledger=%+v", res.StatusCode, len(out), calls.Load(), l.Ledger)
		if res.StatusCode != 200 || string(out) != want || calls.Load() != 1 || l.Ledger.Committed != 1 || l.Routing.InFlight != 0 || l.Routing.InputBytes != 0 {
			t.Fatalf("want %d bytes, got %d, load=%+v", len(want), len(out), l)
		}
		return s
	}
	t.Run("optional capture", func(t *testing.T) {
		store, err := diagnostics.New(t.TempDir(), 1<<20, 7)
		check(t, err)
		defer store.Close()
		s := run(t, wire, func(s *relay.Service) {
			s.Diagnostics = store
			cfg := &s.Runtime.Current().Settings.Diagnostics
			cfg.Capture = true
			cfg.Full, cfg.MaxBody, cfg.Tail = true, 64, len(finalSSE)
		})
		var id string
		check(t, s.DB.QueryRow(`SELECT m.id FROM request_metering_facts m JOIN request_settlements r ON r.request_id=m.id
 WHERE m.outcome='succeeded' AND m.delivery_outcome='delivered' AND m.usage_state='final' AND m.input_tokens=4 AND m.output_tokens=1 AND r.cost_amount='0.006'`).Scan(&id))
		v := diagnosticReader(t, s)(id)
		attempt := v["lifecycle"].(map[string]any)["attempts"].([]any)[0].(map[string]any)
		t.Logf("trigger=%v transport=%v", v["trigger_kind"], attempt["transport"])
		if (attempt["transport"] == "rust") != (s.TransportSocket != "") || v["trigger_kind"] != "oversized_sse_frame" || v["upstream_body_bytes"] != float64(len(wire)) ||
			v["upstream_body_truncated"] != true || v["upstream_body"] != wire[:64] || v["stream_tail"] != finalSSE {
			t.Fatal("unexpected diagnostic capture", v["trigger_kind"], v["upstream_body_bytes"], v["upstream_body_truncated"])
		}
	})
	t.Run("required transform", func(t *testing.T) {
		p, err := transform.Compile("open_ai_responses", "responses", nil, []byte(`{"version":1,"api_format":"open_ai_responses","sse":[{"event":"response.output_text.delta","json":[{"op":"replace","path":"/delta","value":"filtered"}]}]}`))
		check(t, err)
		s := run(t, createdSSE, func(s *relay.Service) {
			s.Runtime.Current().Routes[[2]string{"responses", "client-model"}].Candidates[0].Plan = p
		})
		var code string
		check(t, s.DB.QueryRow(`SELECT l.error_code FROM request_logs l JOIN request_settlements r ON r.request_id=l.id
 WHERE l.outcome='failed' AND l.delivery_outcome='transform_failed' AND r.cost_amount='0'`).Scan(&code))
		if code != "response_transform_failed" {
			t.Fatal(code)
		}
	})
}

func TestRawDiagnostics(t *testing.T) {
	t.Parallel()
	const first = `{"type":"response.created","response":{"id":"resp_raw"}}`
	const terminal = `{"type":"response.completed","response":{"id":"resp_raw","model":"wire-model","usage":{"input_tokens":4,"output_tokens":1,"attribution":"UNFILTERED"}}}`
	const stream = "data: " + first + "\r\n\r\nevent: response.completed\r\ndata: " + terminal + "\r\n\r\n"
	for _, tc := range []struct {
		name      string
		ws, codex bool
	}{{"general SSE", false, false}, {"general WS", true, false}, {"Codex SSE", false, true}, {"Codex WS", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.ws {
					c, e := websocket.Accept(w, r, nil)
					if e != nil {
						t.Error(e)
						return
					}
					defer c.CloseNow()
					if _, _, e = c.Read(ctx); e != nil {
						t.Error(e)
						return
					}
					for _, event := range []string{first, terminal} {
						if e = c.Write(ctx, websocket.MessageText, []byte(event)); e != nil {
							t.Error(e)
							return
						}
					}
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Trace", "raw-id")
				w.Header().Set("Set-Cookie", "private-cookie")
				io.WriteString(w, stream)
			}))
			defer mock.Close()
			base := mock.URL
			if tc.codex {
				base += "/api"
			}
			svc, url := relayFixture(t, ctx, base, func(s *routing.Snapshot) {
				s.Settings.Diagnostics.Full = true
				s.Settings.Diagnostics.Tail = 23
				if !tc.codex {
					for _, r := range s.Routes {
						r.Candidates[0].Provider = "general"
						r.Candidates[0].Auth = "bearer"
					}
				}
			})
			store, err := diagnostics.New(t.TempDir(), 1<<20, 7)
			check(t, err)
			defer store.Close()
			svc.Diagnostics = store
			read := diagnosticReader(t, svc)
			hdr := http.Header{"Authorization": {"Bearer local-parity-only"}}
			if tc.ws {
				c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: hdr})
				check(t, err)
				defer c.CloseNow()
				check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model","input":"raw-prompt"}`)))
				for range 2 {
					_, _, err = c.Read(ctx)
					check(t, err)
				}
			} else {
				r, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(`{"model":"client-model","stream":true,"input":"raw-prompt"}`))
				check(t, err)
				r.Header = hdr
				r.Header.Set("Content-Type", "application/json")
				res, err := http.DefaultClient.Do(r)
				check(t, err)
				defer res.Body.Close()
				out, err := io.ReadAll(res.Body)
				check(t, err)
				if strings.Contains(string(out), "UNFILTERED") || res.Header.Get("Set-Cookie") != "" || res.StatusCode != 200 {
					t.Fatalf("invalid public response: %d %s", res.StatusCode, out)
				}
			}
			var id, cost string
			for {
				check(t, svc.Drain(ctx))
				err = svc.DB.QueryRowContext(ctx, "SELECT id,cost_amount FROM request_logs").Scan(&id, &cost)
				if !errors.Is(err, sql.ErrNoRows) {
					check(t, err)
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			for svc.Load().Routed != 0 && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			check(t, ctx.Err())
			store.Close()
			v := read(id)
			var ttft sql.NullInt64
			check(t, svc.DB.QueryRow(`SELECT ttft_ms FROM request_logs WHERE id=?`, id).Scan(&ttft))
			if ttft.Valid {
				t.Fatalf("created and usage without output produced TTFT %d", ttft.Int64)
			}
			life := v["lifecycle"].(map[string]any)
			if life["ttft_ms"] != nil || life["ttfe_ms"] == nil || life["ttfb_ms"] == nil || life["usage_source"] == nil || life["generation_ms"] != nil || life["first_write_ms"] == nil || life["upstream_terminal_ms"] == nil {
				t.Fatal(life)
			}
			body := stream
			if tc.ws {
				body = first + "\n" + terminal
			}
			if cost != "0.006" || v["upstream_body"] != body || v["upstream_body_bytes"] != float64(len(body)) || v["stream_tail"] != body[len(body)-23:] || v["trigger_kind"] != "completed_upstream_capture" || !strings.Contains(v["request_body"].(string), "raw-prompt") || !strings.Contains(v["terminal_frame"].(string), terminal) {
				t.Fatalf("cost=%q capture=%+v", cost, v)
			}
			if v["usage_diagnostic"].(map[string]any)["raw_usage"].(map[string]any)["attribution"] != "UNFILTERED" {
				t.Fatalf("missing usage: %+v", v)
			}
			if !tc.ws && !tc.codex {
				headers := map[string]any{}
				for _, item := range v["upstream_headers"].([]any) {
					pair := item.([]any)
					headers[pair[0].(string)] = pair[1]
				}
				if headers["set-cookie"] != "private-cookie" || headers["x-trace"] != "raw-id" {
					t.Fatal(headers)
				}
			}
		})
	}
}

func TestDiagnosticHTTPAnomaly(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	const response = `{"error":{"code":"custom error","message":"未脱敏的错误"}}`
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Trace", "raw")
		w.WriteHeader(400)
		io.WriteString(w, response)
	}))
	defer mock.Close()
	s, url := relayFixture(t, ctx, mock.URL, func(s *routing.Snapshot) {
		s.Settings.Diagnostics.Capture = true
		s.Settings.Diagnostics.MaxBody = 40
		c := s.Routes[[2]string{"responses", "client-model"}].Candidates[0]
		c.Provider = "general"
		c.Auth = "bearer"
	})
	store, err := diagnostics.New(t.TempDir(), 4096, 7)
	check(t, err)
	defer store.Close()
	s.Diagnostics = store
	read := diagnosticReader(t, s)
	req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(`{"model":"client-model","input":"Bearer SENSITIVE"}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	check(t, err)
	if res.StatusCode != 400 || string(out) != response {
		t.Fatalf("unexpected API response %d %s", res.StatusCode, out)
	}
	check(t, s.Drain(ctx))
	var id string
	check(t, s.DB.QueryRowContext(ctx, "SELECT id FROM request_logs WHERE outcome='failed'").Scan(&id))
	v := read(id)
	if v["trigger_kind"] != "upstream_http_error" || v["upstream_status"] != float64(400) || v["upstream_body_bytes"] != float64(len(response)) || v["upstream_body_truncated"] != true || v["request_body_truncated"] != true || !strings.Contains(v["request_body"].(string), "Bearer SENSITIVE") {
		t.Fatal(v)
	}
}

func enableDiagnostics(t *testing.T, s *relay.Service) func(string) map[string]any {
	t.Helper()
	store, err := diagnostics.New(t.TempDir(), 1<<20, 7)
	check(t, err)
	t.Cleanup(store.Close)
	s.Diagnostics = store
	return diagnosticReader(t, s)
}

func lifecycleReader(t *testing.T, s *relay.Service) func() map[string]any {
	t.Helper()
	read := enableDiagnostics(t, s)
	return func() map[string]any {
		t.Helper()
		check(t, s.Drain(t.Context()))
		var id string
		var ttft sql.NullInt64
		check(t, s.DB.QueryRow(`SELECT id,ttft_ms FROM request_logs`).Scan(&id, &ttft))
		v := read(id)
		life := v["lifecycle"].(map[string]any)
		if v["trigger_kind"] != "lifecycle" || v["upstream_body"] != nil || v["request_body"] != nil || ttft.Valid != (life["ttft_ms"] != nil) || ttft.Valid && float64(ttft.Int64) != life["ttft_ms"] {
			t.Fatalf("ttft=%v diagnostic=%v", ttft, v)
		}
		t.Logf("lifecycle=%v", life)
		return life
	}
}

func (f *sessionFlow) checkLogClient(t *testing.T, id, wantKind, wantSource string, wantSession any) {
	t.Helper()
	var kind, source string
	var session any
	check(t, f.s.DB.QueryRow(`SELECT client_kind,session_source,session_id FROM request_logs WHERE id=$1`, id).Scan(&kind, &source, &session))
	if kind != wantKind || source != wantSource || session != wantSession {
		t.Fatalf("request %s: unexpected client %q, source %q or session value", id, kind, source)
	}
}

func TestSessionDiagnostics(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	read := enableDiagnostics(t, f.s)
	refusal := func(status int, code, reason, source string, session any) {
		t.Helper()
		f.drain(t)
		var id string
		check(t, f.s.DB.QueryRow(`SELECT id FROM request_logs WHERE response_status_code=$1`, status).Scan(&id))
		f.checkLogClient(t, id, "other", source, session)
		life := read(id)["lifecycle"].(map[string]any)
		t.Log(life)
		if life["binding_decision"] != code || life["upstream_session_mode"] != "not_prepared" || len(life["attempts"].([]any)) != 0 ||
			reason != "" && life["excluded"].(map[string]any)[reason] != float64(1) {
			t.Fatal(life)
		}
	}
	publishChange(t, f.s, flowDisableB)
	f.post(t, flowMain, nil, 400, "session_id_required")
	refusal(400, "session_id_required", "session_required", "none", nil)
	h := http.Header{"Session-Id": {"private-root"}}
	f.post(t, flowMain, h, 200, "")
	msg := f.settle(t, "A", .006)
	locked := read(msg.intent)["lifecycle"].(map[string]any)
	if locked["binding_decision"] != "locked" || locked["session_source"] != "session-id" || locked["upstream_session_mode"] != "none" {
		t.Fatal(locked)
	}
	publishChange(t, f.s, flowEnableB+`; UPDATE upstream_channels SET enabled=FALSE,updated_at=ag_now() WHERE name='A'`)
	f.post(t, flowMain, h, 409, flowLocked)
	refusal(409, flowLocked, "session_locked", "session-id", "private-root")
	f.rows(t, "parity:A:true:1")
	_, err := f.s.DB.Exec(`ALTER TABLE session_channel_bindings RENAME TO inaccessible`)
	check(t, err)
	f.post(t, flowMain, h, 503, "session_routing_unavailable")
	refusal(503, "session_routing_unavailable", "", "session-id", "private-root")
	if f.posts.Load() != 1 {
		t.Fatal("unexpected dispatch")
	}
}

func TestSessionDiagnosticsWS(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	read := enableDiagnostics(t, f.s)
	publishChange(t, f.s, `UPDATE upstream_channels SET upstream_session_header='Session-Id',updated_at=ag_now()`)
	const ua = "codex_cli_rs/1 (private-device)"
	f.dial(t, http.Header{"User-Agent": {ua}})
	first := f.completed(t, `{"type":"response.create","model":"client-model","client_metadata":{"session_id":"private-root"}}`, "B", "", 1)
	second := f.completed(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`, "B", "resp1", 1)
	var digest []byte
	check(t, f.s.DB.QueryRow(`SELECT session_digest FROM session_channel_bindings`).Scan(&digest))
	outbound := receivedSession(t, first.header, "Session-Id")
	verify := func(id, source, decision string) {
		t.Helper()
		v := read(id)
		raw, err := json.Marshal(v)
		check(t, err)
		for _, secret := range []string{"private-device", "private-root", outbound, hex.EncodeToString(digest), base64.StdEncoding.EncodeToString(digest)} {
			if strings.Contains(string(raw), secret) {
				t.Fatal("session material leaked into diagnostics")
			}
		}
		life := v["lifecycle"].(map[string]any)
		t.Log(life)
		if life["client_kind"] != "codex" || life["session_source"] != source || life["binding_decision"] != decision || life["upstream_session_mode"] != "real" {
			t.Fatal(life)
		}
	}
	verify(first.intent, "client_metadata.session_id", "bound")
	verify(second.intent, "ws_resume", "retained")
	f.checkLogClient(t, first.intent, "codex", "client_metadata.session_id", "private-root")
	f.checkLogClient(t, second.intent, "codex", "ws_resume", nil)
}

func TestSessionDiagnosticsFormat(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	read := lifecycleReader(t, f.s)
	publishChange(t, f.s, `UPDATE upstream_channels SET upstream_session_header='Session-Id',updated_at=ag_now()`)
	f.post(t, flowMain, http.Header{"User-Agent": {"omp/1 codex_cli_rs/1"}}, 200, "")
	msg := f.settle(t, "B", .006)
	receivedSession(t, msg.header, "Session-Id")
	f.rows(t)
	f.checkLogClient(t, msg.intent, "conflict", "none", nil)
	life := read()
	if life["client_kind"] != "conflict" || life["session_source"] != "none" || life["binding_decision"] != "no_session" || life["upstream_session_mode"] != "format" {
		t.Fatal(life)
	}
}

func TestSessionDiagnosticsWriteFailure(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := publicationService(t, u.server(t, &u).URL)
	defer s.Close()
	read := lifecycleReader(t, s)
	failSessionInsert(t, s, "session_channel_bindings")
	checkSessionReply(t, inputPost(s.Handler(), sessionCall("private-root", "omp/1")), 503, "session_routing_unavailable")
	life := read()
	if life["binding_decision"] != "session_routing_unavailable" || life["upstream_session_mode"] != "none" || u.calls.Load() != 0 {
		t.Fatal(life, u.calls.Load())
	}
}

func TestSessionDiagnosticsRetryFallback(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(503)
		io.WriteString(w, sessionRejection)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	sessionPaths(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET upstream_session_header='X-Test-Session',updated_at=ag_now() WHERE name='1'`)
	read := lifecycleReader(t, s)
	b := retryPause{admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	resume := sync.OnceFunc(func() { close(b.resume) })
	defer resume()
	s.ProxyLog = slog.New(b)
	done := sessionAsync(s.Handler(), sessionCall("private-root", "codex_cli_rs/1"))
	select {
	case <-b.admitted:
	case w := <-done:
		t.Fatal("expected retry", w.Code, w.Body)
	}
	failSessionInsert(t, s, "session_channel_bindings")
	resume()
	w := <-done
	if w.Code != 503 || w.Body.String() != sessionRejection || calls.Load() != 1 {
		t.Fatal(w.Code, w.Body, calls.Load())
	}
	sessionReceipts(t, s, 1, 0)
	checkChannelRow(t, s, "parity", 1, false)
	life := read()
	last := life["attempts"].([]any)[1].(map[string]any)
	if life["upstream_session_mode"] != "real" || last["dispatch_state"] != "not_sent" || last["stop_reason"] != "session_routing_unavailable" {
		t.Fatal(life)
	}
}

func TestLifecycleRetryStream(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			io.WriteString(w, `{"error":{"code":"SECRET"}}`)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 200 OK\r\n")
		time.Sleep(60 * time.Millisecond)
		io.WriteString(conn, "Content-Type: text/event-stream\r\nConnection: close\r\n\r\n")
		for _, part := range []string{": ping\n\n", createdSSE, `data: {"type":"response.output_text.delta","delta":"SECRET"}` + "\n\n", finalSSE} {
			time.Sleep(30 * time.Millisecond)
			io.WriteString(conn, part)
		}
	}))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, func(snap *routing.Snapshot) {
		generalHTTP(snap)
		snap.Settings.Diagnostics.Capture = false
		snap.Settings.Retry.Enabled = true
		snap.Settings.Retry.Max = 1
		snap.Settings.Retry.Status = []int{503}
		route := snap.Routes[[2]string{"responses", "client-model"}]
		next := *route.Candidates[0]
		next.Priority++
		next.Model = "fallback"
		route.Candidates = append(route.Candidates, &next)
	})
	defer s.Close()
	read := lifecycleReader(t, s)
	s.Handler().ServeHTTP(httptest.NewRecorder(), streamRequest(t.Context()))
	l := read()
	attempts := l["attempts"].([]any)
	if len(attempts) != 2 || calls.Load() != 2 || s.Load().Ledger.Committed != 1 {
		t.Fatal(l)
	}
	a, b := attempts[0].(map[string]any), attempts[1].(map[string]any)
	raw, err := json.Marshal(l)
	check(t, err)
	if a["failure_kind"] != "execution_failure" || a["retry"] != "other_candidate" || b["pick"] == nil || b["stop_reason"] != "success" || l["excluded"].(map[string]any)["tried"] != float64(1) {
		t.Fatal(l)
	}
	if strings.Contains(string(raw), "SECRET") || a["number"] != float64(1) || a["status_code"] != float64(503) || a["retry_reason"] != "retryable_status" || b["number"] != float64(2) || b["dispatch_state"] != "responded" || b["retry_reason"] != nil || b["upstream_model"] != "fallback" || b["status_code"] != float64(200) {
		t.Fatal(l)
	}
	ms := func(name string) float64 { return l[name].(float64) }
	first := ms("dispatched_ms") + ms("ttfb_ms")
	if ms("admitted_ms") > ms("routed_ms") || ms("routed_ms") > ms("dispatched_ms") || ms("prepare_ms") < 0 ||
		ms("upstream_headers_ms")-first < 30 || ms("ttfe_ms")-ms("upstream_headers_ms") < 30 ||
		ms("ttft_ms")-ms("ttfe_ms") < 15 || ms("generation_ms") < 15 || ms("delivery_ms") < 30 ||
		ms("delivery_end_ms") < ms("upstream_terminal_ms") || l["usage_source"] != "sse" {
		t.Fatal(l)
	}
}

func TestLifecycleJSONWriteFailure(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, func(snap *routing.Snapshot) {
		generalHTTP(snap)
		snap.Settings.Diagnostics.Capture = false
	})
	defer s.Close()
	read := lifecycleReader(t, s)
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model"}`))
	r.Header = streamRequest(t.Context()).Header
	r.Header.Set("Accept-Encoding", "gzip")
	s.Handler().ServeHTTP(failedWriter{httptest.NewRecorder(), os.ErrDeadlineExceeded}, r)
	l := read()
	a := l["attempts"].([]any)[0].(map[string]any)
	if a["error_code"] != "downstream_write_timeout" || l["ttft_ms"] != nil || l["ttfb_ms"] == nil || l["ttfe_ms"] == nil || l["upstream_terminal_ms"] == nil || l["first_write_ms"] != nil || l["delivery_end_ms"] == nil || l["usage_source"] != "json" {
		t.Fatal(l)
	}
}

func TestLifecycleUnavailable(t *testing.T) {
	t.Parallel()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "99")
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"SECRET","code":"rate_limit_exceeded"}}`)
	}))
	defer up.Close()
	s := fixtureService(t, t.Context(), up.URL, "codex", `{"account_id":"mock-account"}`, false, func(snap *routing.Snapshot) {
		generalHTTP(snap)
		snap.Settings.Diagnostics.Capture = false
	})
	defer s.Close()
	store, err := diagnostics.New(t.TempDir(), 1<<20, 7)
	check(t, err)
	defer store.Close()
	s.Diagnostics = store
	read := diagnosticReader(t, s)
	request := func(status int) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, streamRequest(t.Context()))
		if w.Code != status || strings.Contains(w.Body.String(), "cooldown_until") {
			t.Fatal(w.Code, w.Body)
		}
		check(t, s.Drain(t.Context()))
		var id string
		check(t, s.DB.QueryRow(`SELECT id FROM request_logs WHERE response_status_code=?`, status).Scan(&id))
		life := read(id)["lifecycle"].(map[string]any)
		raw, err := json.Marshal(life)
		check(t, err)
		if strings.Contains(string(raw), "SECRET") {
			t.Fatal("upstream message leaked into routing trace")
		}
		t.Log(life)
		return life
	}
	a := request(429)["attempts"].([]any)[0].(map[string]any)
	if a["failure_kind"] != "resource_rejection" || a["failure_scope"] != "rate_limit" || a["cooldown_until"] == nil {
		t.Fatal(a)
	}
	l := request(503)
	if l["routing_stop"] != "no_candidate" || len(l["attempts"].([]any)) != 0 || l["excluded"].(map[string]any)["rate_limit"] != float64(1) || l["earliest_retry_at"] != a["cooldown_until"] {
		t.Fatal(l)
	}
}

func TestDiagnosticPolicy(t *testing.T) {
	t.Parallel()
	const frame = `{"type":"error","error":{"code":"bad_input","message":"UPSTREAM_MARKER"}}`
	const stream = "data: " + frame + "\n\n"
	const prompt = `{"model":"client-model","input":"REQUEST_MARKER"}`
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		checkUserAgent(t, r.Header, "channel/1")
		if r.Header.Get("Authorization") != "Bearer local-mock-only" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("X-Inbound") != "" {
			t.Error("unexpected upstream request headers")
		}
		if r.Method == "GET" {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.CloseNow()
			if _, _, err = c.Read(ctx); err != nil {
				t.Error(err)
				return
			}
			if err = c.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
				t.Error(err)
			}
			return
		}
		var body struct{ Stream bool }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, stream)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		io.WriteString(w, frame)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	publishChange(t, s, `UPDATE upstream_channels SET upstream_user_agent='channel/1',updated_at=ag_now()`)
	dir := t.TempDir()
	store, err := diagnostics.New(dir, 1<<20, 7)
	check(t, err)
	defer store.Close()
	s.Diagnostics = store
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	defer s.Close()
	admin := diagnosticAdmin(t, s)
	hdr := http.Header{
		"Authorization": {"Bearer local-parity-only"},
		"User-Agent":    {"client/1"},
		"Content-Type":  {"application/json"},
		"Cookie":        {"session=COOKIE_MARKER; theme=dark"},
		"X-Api-Key":     {"KEY_MARKER"},
		"X-Inbound":     {"first,second", "third"},
		"X-City":        {"Montr\xe9al", "東京"},
	}
	send := func(protocol string) {
		t.Helper()
		if protocol == "WS" {
			c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", &websocket.DialOptions{HTTPHeader: hdr})
			check(t, err)
			defer c.CloseNow()
			check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create",`+prompt[1:])))
			_, got, err := c.Read(ctx)
			check(t, err)
			if !strings.Contains(string(got), "UPSTREAM_MARKER") {
				t.Fatal("WS error lost")
			}
			return
		}
		payload, want, status := prompt, frame, 400
		if protocol == "SSE" {
			payload, want, status = `{"stream":true,`+prompt[1:], stream, 200
		}
		req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/responses", strings.NewReader(payload))
		check(t, err)
		req.Header = hdr
		req.ContentLength = -1
		req.Trailer = http.Header{"X-Check": {"TRAILER_MARKER"}}
		res, err := server.Client().Do(req)
		check(t, err)
		defer res.Body.Close()
		got, err := io.ReadAll(res.Body)
		check(t, err)
		if res.StatusCode != status || string(got) != want {
			t.Fatalf("%s changed: %d %s", protocol, res.StatusCode, got)
		}
	}
	seen := map[string]bool{}
	verify := func(stage string, enabled bool) {
		t.Helper()
		for _, protocol := range []string{"HTTP", "SSE", "WS"} {
			send(protocol)
			for s.Load().Routed != 0 && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			check(t, ctx.Err())
			check(t, s.Drain(ctx))
			var id string
			check(t, s.DB.QueryRow(`SELECT l.id FROM request_logs l JOIN request_settlements s ON s.request_id=l.id WHERE l.outcome='failed' AND s.cost_amount='0' ORDER BY l.started_at DESC LIMIT 1`).Scan(&id))
			if seen[id] {
				t.Fatal("missing new receipt")
			}
			seen[id] = true
			w := admin("GET", "request-logs/"+id+"/diagnostics", "", "")
			file, err := os.ReadFile(filepath.Join(dir, "raw-v1", id+".json"))
			check(t, err)
			var v map[string]any
			check(t, json.Unmarshal(w.Body.Bytes(), &v))
			t.Logf("%s %s trigger=%v calls=%d", stage, protocol, v["trigger_kind"], calls.Load())
			if !enabled {
				if strings.Contains(string(file)+w.Body.String(), "_MARKER") || v["trigger_kind"] != "lifecycle" || v["request_headers"] != nil || v["request_body"] != nil || v["upstream_body"] != nil || v["terminal_frame"] != nil || v["stream_tail"] != nil {
					t.Fatal("raw diagnostic while disabled")
				}
				continue
			}
			pairs, _ := v["request_headers"].([]any)
			headers := map[string][]string{}
			for _, item := range pairs {
				pair := item.([]any)
				name := pair[0].(string)
				headers[name] = append(headers[name], pair[1].(string))
			}
			if !slices.Equal(headers["user-agent"], hdr["User-Agent"]) || !slices.Equal(headers["host"], []string{server.Listener.Addr().String()}) || !slices.Equal(headers["cookie"], hdr["Cookie"]) ||
				!slices.Equal(headers["x-api-key"], hdr["X-Api-Key"]) || !slices.Equal(headers["x-inbound"], hdr["X-Inbound"]) {
				t.Fatalf("%s: missing or changed inbound headers", protocol)
			}
			if protocol != "WS" && (!slices.Equal(headers["transfer-encoding"], []string{"chunked"}) ||
				!slices.Equal(headers["trailer"], []string{"X-Check"}) || headers["x-check"] != nil) {
				t.Errorf("%s: expected chunked framing and only the trailer declaration", protocol)
			}
			if !slices.Equal(headers["x-city"], []string{"Montréal", "東京"}) {
				t.Errorf("%s: changed city names: %q", protocol, headers["x-city"])
			}
			if headers["authorization"] != nil || strings.Contains(string(file), "local-parity-only") || strings.Contains(string(file), "local-mock-only") || !strings.Contains(string(file), "COOKIE_MARKER") {
				t.Fatal("unexpected raw header capture on disk or in diagnostics")
			}
			if v["trigger_kind"] == "lifecycle" || v["upstream_body_truncated"] != true || len(v["upstream_body"].(string)) != 48 || !strings.Contains(v["request_body"].(string), "REQUEST_MARKER") || !strings.Contains(string(file), "REQUEST_MARKER") {
				t.Fatal("missing or unbounded capture")
			}
			if protocol != "HTTP" && len(v["stream_tail"].(string)) != 16 {
				t.Fatal("bad tail limit")
			}
		}
	}
	tag := func() string { return admin("GET", "system/settings", "", "").Header().Get("ETag") }
	verify("new", false)
	admin("PATCH", "system/settings/diagnostics", tag(), `{"capture_anomalies":true,"capture_upstream_response":true,"skip_image_operations":true,"max_response_body_bytes":48,"stream_tail_bytes":16,"retention_days":7}`)
	verify("explicit", true)
	admin("POST", "system/settings/diagnostics/reset", tag(), "")
	verify("reset", false)
	if calls.Load() != 9 {
		t.Fatal("unexpected replay")
	}
}

func TestDiagnosticWriteFailure(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := singleSlotService(t, u.server(t, &u).URL)
	dir := t.TempDir()
	store, err := diagnostics.New(dir, 1<<20, 7)
	check(t, err)
	defer store.Close()
	s.Diagnostics = store
	s.Runtime.Current().Settings.Diagnostics.Full = true
	h := s.Handler()
	defer s.Close()
	check(t, os.Rename(filepath.Join(dir, "raw-v1"), filepath.Join(dir, "unavailable")))
	w := inputPost(h, sessionCall("private-root", "omp/1"))
	check(t, s.Drain(t.Context()))
	store.Close()
	checkChannelRow(t, s, "parity", 1, false)
	var count int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_metering_facts f JOIN request_settlements s ON f.id=s.request_id JOIN request_logs l ON l.id=f.id WHERE f.usage_state='final' AND f.input_tokens=4 AND f.output_tokens=1 AND s.cost_amount='0.006' AND l.usage_state='final'`).Scan(&count))
	t.Logf("status=%d calls=%d final usage and settlement=%d", w.Code, u.calls.Load(), count)
	if w.Code != 200 || w.Body.String() != `{"id":"resp_1","usage":{"input_tokens":4,"output_tokens":1}}` || u.calls.Load() != 1 || count != 1 {
		t.Fatal("diagnostics changed response or accounting")
	}
}
