package relay_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/affinity"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

func TestRetryBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, op, first        string
		codex, retry, fallback bool
	}{
		{"status", "responses", "status", false, true, true},
		{"unavailable-backup", "responses", "status", false, true, false},
		{"duplicate-only", "responses", "status", false, true, false},
		{"duplicate-fallback", "responses", "status", false, true, true},
		{"http-connect", "responses", "connect", false, true, true},
		{"shared-connect", "responses", "connect", false, true, true},
		{"ws-shared-connect", "responses-ws", "connect", false, true, true},
		{"http-written", "responses", "lost-response", false, true, false},
		{"disabled", "responses", "status", false, false, false},
		{"continuation", "responses", "status", false, true, false},
		{"empty-continuation", "responses", "empty", false, true, false},
		{"image", "images_generation", "status", false, true, false},
		{"upload", "images_edit", "missing", false, false, true},
		{"upload-committed", "images_edit", "status", false, true, false},
		{"ws-connect", "responses-ws", "connect", false, true, true},
		{"ws-expired", "responses-ws", "expiry", false, false, true},
		{"ws-retry-prepare-error", "responses-ws", "connect", false, true, false},
		{"ws-rejected", "responses-ws", "status", false, true, false},
		{"ws-written", "responses-ws", "drop", false, true, false},
		{"ws-disabled", "responses-ws", "connect", false, false, false},
		{"codex-sticky", "responses", "sticky", true, true, false},
		{"codex-skip-non-stream", "responses", "non-stream", true, false, true},
		{"codex-http", "responses", "status", true, true, false},
		{"codex-ws-connect", "responses-ws", "connect", true, true, true},
		{"codex-ws-rejected", "responses-ws", "status", true, true, false},
		{"codex-ws-written", "responses-ws", "drop", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			var firstCalls, lastCalls atomic.Int32
			rejection := `{"error":{"code":"busy"}}`
			if tc.name == "unavailable-backup" || tc.name == "disabled" {
				rejection += strings.Repeat(" ", 64<<10)
			}
			firstClosed := make(chan struct{})
			expiry := make(chan time.Time, 1)
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				firstCalls.Add(1)
				if tc.first == "expiry" {
					time.Sleep(time.Until(<-expiry))
					sock, err := websocket.Accept(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer sock.CloseNow()
					if _, _, err = sock.Read(ctx); err == nil {
						t.Error("expired credential sent create")
					}
					return
				}
				if tc.name == "status" {
					payload, err := io.ReadAll(r.Body)
					if err != nil || !bytes.Contains(payload, []byte("first-only")) || r.Header.Get("X-First-Only") != "yes" {
						t.Error("first attempt missing transform")
					}
					w.WriteHeader(503)
					io.WriteString(w, strings.Repeat(" ", 64<<10))
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
						close(firstClosed)
					case <-ctx.Done():
						t.Error("first response left open")
					}
					return
				}
				if tc.first == "lost-response" {
					if n, err := io.Copy(io.Discard, r.Body); err != nil || n == 0 {
						t.Errorf("upstream did not receive the request: %d bytes, %v", n, err)
					}
					panic(http.ErrAbortHandler)
				}
				if tc.first == "sticky" {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_sticky\"}}\n\n")
					return
				}
				if tc.first == "drop" {
					sock, err := websocket.Accept(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer sock.CloseNow()
					if _, _, err = sock.Read(ctx); err != nil {
						t.Error(err)
					}
					return
				}
				w.Header().Set("X-Rejection", "first")
				if tc.name == "unavailable-backup" {
					w.Header().Set("Content-Encoding", "gzip")
					w.WriteHeader(503)
					z := gzip.NewWriter(w)
					io.WriteString(z, rejection)
					z.Close()
					return
				}
				w.WriteHeader(503)
				io.WriteString(w, rejection)
			}))
			defer first.Close()
			last := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lastCalls.Add(1)
				if tc.name == "status" {
					select {
					case <-firstClosed:
					case <-ctx.Done():
						t.Error("retry waited for first response EOF")
					}
				}
				if r.Header.Get("Authorization") != "Bearer final-secret" {
					t.Error("stale credentials")
				}
				if r.Header.Get("X-First-Only") != "" {
					t.Error("inherited previous request header")
				}
				const response = `{"id":"resp_retry","model":"served","usage":{"input_tokens":4,"output_tokens":1}}`
				var payload []byte
				if tc.op == "responses-ws" {
					sock, err := websocket.Accept(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer sock.CloseNow()
					_, payload, err = sock.Read(ctx)
					if err != nil {
						t.Error(err)
						return
					}
					if err = sock.Write(ctx, websocket.MessageText, []byte(`{"type":"response.completed","response":`+response+`}`)); err != nil {
						t.Error(err)
					}
				} else {
					payload, _ = io.ReadAll(r.Body)
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, response)
				}
				if bytes.Contains(payload, []byte("first-only")) || !bytes.Contains(payload, []byte("wire-model")) || bytes.Contains(payload, []byte("stale-model")) {
					t.Errorf("stale body %s", payload)
				}
			}))
			defer last.Close()
			var finalID string
			svc, endpoint := relayFixture(t, ctx, last.URL, func(s *routing.Snapshot) {
				if tc.first == "sticky" {
					a, err := affinity.Parse([]byte(`{"enabled":true,"max_entries":100,"default_ttl_seconds":60,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"request_header","name":"session_id"}]}]}`))
					check(t, err)
					s.Settings.Affinity = a
				}
				s.Settings.Retry.Enabled = tc.retry
				s.Settings.Retry.Max = 1
				s.Settings.Retry.Status = []int{503}
				op := tc.op
				if strings.HasPrefix(op, "images_") {
					op = "responses"
				}
				route := s.Routes[[2]string{op, "client-model"}]
				route.Operation = tc.op
				s.Routes[[2]string{tc.op, "client-model"}] = route
				final := route.Candidates[0]
				final.Operation, final.TargetOperation = tc.op, tc.op
				finalID = final.ID
				failed := *final
				failed.ID = "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"
				failed.Base = first.URL
				failed.Model = "stale-model"
				failed.Priority = 0
				if tc.first == "expiry" {
					failed.TokenExpiry = time.Now().Add(time.Second)
					expiry <- failed.TokenExpiry
				}
				if tc.name == "status" || tc.name == "ws-connect" {
					plan, err := transform.Compile("open_ai_responses", tc.op, nil, []byte(`{"version":1,"api_format":"open_ai_responses","request_headers":{"set":{"x-first-only":"yes"}},"request_json":[{"op":"add","path":"/instructions","value":"first-only"}]}`))
					check(t, err)
					failed.Plan = plan
				}
				if tc.first == "missing" {
					failed.Settings = json.RawMessage(`{}`)
				}
				if !tc.codex && tc.first != "missing" {
					failed.Provider = "general"
					failed.Auth = "bearer"
				}
				final.Priority = 1
				final.Provider = "general"
				final.Auth = "bearer"
				final.Secret = "final-secret"
				final.Multiplier = "2"
				if tc.name == "unavailable-backup" {
					final.Proxy = &routing.Proxy{}
				}
				if tc.name == "ws-retry-prepare-error" {
					s.Settings.Diagnostics.Capture = false
					plan, err := transform.Compile("open_ai_responses", tc.op, nil, []byte(`{"version":1,"api_format":"open_ai_responses","request_json":[{"op":"replace","path":"/instructions","value":"forced"}]}`))
					check(t, err)
					final.Plan = plan
				}
				route.Candidates = []*routing.Candidate{&failed, final}
				if strings.Contains(tc.name, "shared-connect") {
					sibling := failed
					sibling.ID, sibling.Priority = "bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", 1
					final.Priority = 2
					route.Candidates = []*routing.Candidate{&failed, &sibling, final}
				}
				if strings.HasPrefix(tc.name, "duplicate-") {
					failed.Model = final.Model
					duplicate := failed
					duplicate.Priority = 1
					final.Priority = 2
					route.Candidates = []*routing.Candidate{&failed, &duplicate, final}
					if tc.name == "duplicate-only" {
						route.Candidates = route.Candidates[:2]
					}
				}
			})
			if tc.first == "connect" {
				first.Close()
			}
			var read func() map[string]any
			if strings.Contains(tc.name, "shared-connect") || tc.name == "ws-retry-prepare-error" {
				read = lifecycleReader(t, svc)
			}
			_, err := svc.DB.Exec(`INSERT INTO channel_identity_registry(id,label) VALUES ('aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa','first')`)
			check(t, err)
			headers := http.Header{"Authorization": {"Bearer local-parity-only"}}
			var ok bool
			if tc.op == "responses-ws" {
				sock, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: headers})
				check(t, err)
				defer sock.CloseNow()
				check(t, sock.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
				_, data, err := sock.Read(ctx)
				if err != nil && tc.first != "drop" {
					t.Fatal(err)
				}
				ok = bytes.Contains(data, []byte("response.completed"))
				if tc.name == "ws-retry-prepare-error" {
					var frame struct {
						Status int
						Error  struct{ Code string }
					}
					check(t, json.Unmarshal(data, &frame))
					if frame.Status != 426 || frame.Error.Code != "websocket_unavailable" {
						t.Fatalf("unexpected client error: %s", data)
					}
					for svc.Load().Routing.InFlight != 0 {
						check(t, ctx.Err())
						time.Sleep(time.Millisecond)
					}
					attempts := read()["attempts"].([]any)
					if len(attempts) != 2 {
						t.Fatal(attempts)
					}
					a, b := attempts[0].(map[string]any), attempts[1].(map[string]any)
					if a["channel_id"] != "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa" || a["failure_kind"] != "connection_failure" || a["retry_reason"] != "connect_failed" ||
						b["channel_id"] != finalID || b["failure_kind"] != "prepare_failed" || b["error_code"] != "invalid_request" {
						t.Fatal(attempts)
					}
					var n, status int
					var id, code string
					check(t, svc.DB.QueryRow(`SELECT count(*),channel_id,response_status_code,error_code FROM request_logs`).Scan(&n, &id, &status, &code))
					if n != 1 || id != finalID || status != frame.Status || code != frame.Error.Code {
						t.Fatalf("logs=%d final=%t status=%d code=%s", n, id == finalID, status, code)
					}
					var settlements int
					check(t, svc.DB.QueryRow(`SELECT count(*) FROM request_settlements`).Scan(&settlements))
					if settlements != 1 || svc.Load().Ledger.Committed != 1 {
						t.Fatal(settlements, svc.Load())
					}
				}
			} else {
				body := `{"model":"client-model","input":"hi"}`
				if tc.codex && tc.first != "non-stream" {
					body = `{"model":"client-model","input":"hi","stream":true}`
				}
				if tc.first == "empty" {
					body = `{"model":"client-model","previous_response_id":""}`
				}
				if tc.name == "continuation" {
					body = `{"model":"client-model","input":"hi","previous_response_id":"resp_old"}`
				}
				headers.Set("Content-Type", "application/json")
				if tc.op == "images_generation" {
					endpoint = strings.TrimSuffix(endpoint, "responses") + "images/generations"
					body = `{"model":"client-model","prompt":"hi"}`
				}
				if tc.op == "images_edit" {
					endpoint = strings.TrimSuffix(endpoint, "responses") + "images/edits"
					svc.ImageDir = t.TempDir()
					headers.Set("Content-Type", "multipart/form-data; boundary=test")
					body = "--test\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nclient-model\r\n--test\r\nContent-Disposition: form-data; name=\"image\"; filename=\"input.png\"\r\nContent-Type: image/png\r\n\r\nPNG\r\n--test--\r\n"
				}
				if tc.first == "sticky" {
					headers.Set("session_id", "sticky")
					req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(body))
					check(t, err)
					req.Header = headers.Clone()
					res, err := http.DefaultClient.Do(req)
					check(t, err)
					_, err = io.Copy(io.Discard, res.Body)
					check(t, err)
					res.Body.Close()
					if res.StatusCode != 200 {
						t.Fatal(res.StatusCode)
					}
					req, err = http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(`{"model":"client-model","input":"hi"}`))
					check(t, err)
					req.Header = headers.Clone()
					res, err = http.DefaultClient.Do(req)
					check(t, err)
					_, err = io.Copy(io.Discard, res.Body)
					check(t, err)
					res.Body.Close()
					if res.StatusCode != 200 || lastCalls.Load() != 1 || svc.Load().Affinity != 1 {
						t.Fatal("non-stream request did not preserve Codex affinity while using its alternate")
					}
					lastCalls.Store(0)
					first.Close()
				}
				req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(body))
				check(t, err)
				req.Header = headers
				res, err := http.DefaultClient.Do(req)
				check(t, err)
				defer res.Body.Close()
				data, err := io.ReadAll(res.Body)
				check(t, err)
				if tc.first == "sticky" || tc.first == "lost-response" {
					if res.StatusCode != 502 {
						t.Fatal(res.StatusCode)
					}
				} else if res.StatusCode != 503 && res.StatusCode != 200 {
					t.Fatalf("status %d: %s", res.StatusCode, data)
				}
				if tc.name == "unavailable-backup" || tc.name == "disabled" {
					if res.Header.Get("X-Rejection") != "first" || string(data) != rejection {
						t.Fatalf("lost upstream rejection %d: %d bytes", res.StatusCode, len(data))
					}
					check(t, svc.Drain(ctx))
					var n int
					check(t, svc.DB.QueryRow(`SELECT count(*) FROM request_settlements s JOIN request_logs l ON l.id=s.request_id WHERE l.channel_id='aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa' AND l.upstream_status_code=503 AND l.response_status_code=503`).Scan(&n))
					if n != 1 || svc.Load().Ledger.Committed != 1 {
						t.Fatal(n, svc.Load())
					}
				}
				ok = res.StatusCode == 200
			}
			wantFirst := int32(1)
			if tc.first == "missing" || tc.first == "connect" || tc.first == "non-stream" {
				wantFirst = 0
			}
			if ok != tc.fallback || firstCalls.Load() != wantFirst || (lastCalls.Load() == 1) != tc.fallback || lastCalls.Load() > 1 {
				t.Fatalf("success=%t first=%d final=%d", ok, firstCalls.Load(), lastCalls.Load())
			}
			if tc.first == "lost-response" || tc.first == "drop" {
				for svc.Load().Routing.InFlight != 0 {
					check(t, ctx.Err())
					time.Sleep(time.Millisecond)
				}
				check(t, svc.Drain(ctx))
				var count int
				check(t, svc.DB.QueryRow(`SELECT count(*) FROM request_logs l JOIN request_settlements s ON s.request_id=l.id WHERE l.upstream_outcome='unknown' AND l.usage_state='missing' AND l.outcome='failed' AND l.calculated_amount IS NULL AND s.cost_amount='0'`).Scan(&count))
				if count != 1 || svc.Load().Ledger.Committed != 1 {
					t.Fatalf("uncertain dispatch: receipts=%d load=%+v", count, svc.Load())
				}
			}
			if tc.fallback && !strings.HasPrefix(tc.op, "images_") {
				for ctx.Err() == nil {
					check(t, svc.Drain(ctx))
					var n int
					check(t, svc.DB.QueryRow("SELECT count(*) FROM request_logs l JOIN request_settlements r ON r.request_id=l.id").Scan(&n))
					if n > 0 && svc.Load().Routing.InFlight == 0 {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				var n int
				load := svc.Load()
				if load.Routing.Requests != 1 || load.Routing.InFlight != 0 || load.Routing.HalfOpen != 0 || load.Routed != 0 || load.Ledger.Committed != 1 || load.WebSocket.Leased != 0 {
					t.Fatalf("retry admission or release: %+v", load)
				}
				var id, model, cost string
				check(t, svc.DB.QueryRow("SELECT count(*),channel_id,upstream_model,cost_amount FROM request_logs").Scan(&n, &id, &model, &cost))
				if read != nil {
					l := read()
					attempts := l["attempts"].([]any)
					a, b := attempts[0].(map[string]any), attempts[1].(map[string]any)
					if len(attempts) != 2 || a["dispatch_state"] != "not_sent" || a["failure_scope"] != "path" || a["retry"] != "other_path" || l["excluded"].(map[string]any)["same_path"] != float64(1) || b["priority"] != float64(2) || b["stop_reason"] != "success" {
						t.Fatal(l)
					}
				}
				if n != 1 || id != finalID || model != "wire-model" || cost != "0.012" {
					t.Fatalf("logs=%d final=%t model=%q cost=%q", n, id == finalID, model, cost)
				}
			}
		})
	}
}

func TestRetryModelSlotsAndBudget(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		limit, status int
		want          string
	}{{1, 503, "one,two"}, {2, 200, "one,two,three"}} {
		t.Run(tt.want, func(t *testing.T) {
			var mu sync.Mutex
			var models []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				models = append(models, body.Model)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if body.Model != "three" {
					w.WriteHeader(503)
					io.WriteString(w, `{"error":{"message":"Server overloaded."}}`)
					return
				}
				io.WriteString(w, `{"model":"three","usage":{"input_tokens":4,"output_tokens":1}}`)
			}))
			defer upstream.Close()
			_, endpoint := relayFixture(t, t.Context(), upstream.URL, func(s *routing.Snapshot) {
				s.Settings.Retry.Enabled = true
				s.Settings.Retry.Max = tt.limit
				s.Settings.Retry.Status = []int{503}
				route := s.Routes[[2]string{"responses", "client-model"}]
				orig := route.Candidates[0]
				unavailable := *orig
				unavailable.Provider, unavailable.Auth = "general", "bearer"
				unavailable.Proxy = &routing.Proxy{}
				route.Candidates = []*routing.Candidate{&unavailable}
				for priority, model := range []string{"one", "two", "three"} {
					c := *orig
					c.Auth = "bearer"
					c.Provider = "general"
					c.Priority = priority + 1
					c.Model = model
					route.Candidates = append(route.Candidates, &c)
				}
			})
			r, err := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(`{"model":"client-model","input":"test"}`))
			check(t, err)
			r.Header.Set("Authorization", "Bearer local-parity-only")
			r.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(r)
			check(t, err)
			defer res.Body.Close()
			_, err = io.Copy(io.Discard, res.Body)
			check(t, err)
			mu.Lock()
			defer mu.Unlock()
			if res.StatusCode != tt.status || strings.Join(models, ",") != tt.want {
				t.Fatalf("HTTP %d; dispatched to %v", res.StatusCode, models)
			}
		})
	}
}

func TestRejectContinuationPatch(t *testing.T) {
	t.Parallel()
	_, err := transform.Compile("open_ai_responses", "responses", nil, []byte(`{"version":1,"api_format":"open_ai_responses","request_json":[{"op":"add","path":"/previous_response_id","value":"resp_added"}]}`))
	if err == nil {
		t.Fatal("channel injected continuation")
	}
}

func TestFirstSSEErrorDoesNotReplay(t *testing.T) {
	t.Parallel()
	const first = ": ping\n\ndata: {\"type\":\"error\",\"status\":429,\"code\":\"insufficient_quota\"}\n\n"
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, first[:15])
		w.(http.Flusher).Flush()
		io.WriteString(w, first[15:]+": ignored\n\n")
	}))
	defer mock.Close()
	svc, endpoint := relayFixture(t, t.Context(), mock.URL, func(s *routing.Snapshot) {
		s.Settings.Retry.Enabled = true
		s.Settings.Retry.Max = 1
		s.Settings.Retry.Status = []int{429, 503}
		route := s.Routes[[2]string{"responses", "client-model"}]
		c := route.Candidates[0]
		c.Provider, c.Auth = "general", "bearer"
		alternate := *c
		alternate.Model, alternate.Priority = "alternate", c.Priority+1
		route.Candidates = append(route.Candidates, &alternate)
	})
	req, err := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(`{"model":"client-model","stream":true}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	check(t, err)
	if calls.Load() != 1 || res.StatusCode != 200 || string(got) != first {
		t.Fatalf("calls=%d status=%d body=%q", calls.Load(), res.StatusCode, got)
	}
	check(t, svc.Drain(t.Context()))
	var n int
	check(t, svc.DB.QueryRow(`SELECT count(*) FROM request_logs l JOIN request_settlements s ON s.request_id=l.id WHERE l.upstream_outcome='failed' AND l.error_code='insufficient_quota' AND s.cost_amount='0'`).Scan(&n))
	if n != 1 || svc.Load().Ledger.Committed != 1 {
		t.Fatalf("receipts=%d facts=%d", n, svc.Load().Ledger.Committed)
	}
}
