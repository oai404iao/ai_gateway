package relay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/affinity"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestRetryBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, op, first           string
		useChild, retry, fallback bool
	}{
		{"status", "responses", "status", false, true, true},
		{"http-connect", "responses", "connect", false, true, true},
		{"http-written", "responses", "lost-response", false, true, false},
		{"disabled", "responses", "status", false, false, false},
		{"continuation", "responses", "status", false, true, false},
		{"image", "images_generation", "status", false, true, false},
		{"upload", "images_edit", "missing", false, false, true},
		{"upload-committed", "images_edit", "status", false, true, false},
		{"ws-connect", "responses-ws", "connect", false, true, true},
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
			bin := ""
			if tc.useChild {
				bin = os.Getenv("GATEWAY_TEST_CONNECTOR")
				if bin == "" {
					t.Skip("requires prebuilt Codex connector")
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			var firstCalls, lastCalls atomic.Int32
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				firstCalls.Add(1)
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
				w.WriteHeader(503)
				io.WriteString(w, `{"error":{"code":"busy"}}`)
			}))
			defer first.Close()
			if tc.first == "connect" {
				first.Close()
			}
			last := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lastCalls.Add(1)
				if r.Header.Get("Authorization") != "Bearer final-secret" {
					t.Error("stale credentials")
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
				if !bytes.Contains(payload, []byte("wire-model")) || bytes.Contains(payload, []byte("stale-model")) {
					t.Errorf("stale body %s", payload)
				}
			}))
			defer last.Close()
			var finalID string
			svc, endpoint := relayFixture(t, ctx, bin, last.URL, func(s *routing.Snapshot) {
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
				finalID = final.ID
				failed := *final
				failed.ID = "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"
				failed.Base = first.URL
				failed.Model = "stale-model"
				failed.Priority = 0
				if !tc.useChild && tc.first != "missing" {
					failed.Connector = "general"
					failed.Auth = "bearer"
				}
				final.Priority = 1
				final.Connector = "general"
				final.Auth = "bearer"
				final.Secret = "final-secret"
				final.Multiplier = "2"
				route.Candidates = []*routing.Candidate{&failed, final}
			})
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
			} else {
				body := `{"model":"client-model","input":"hi"}`
				if tc.useChild && tc.first != "non-stream" {
					body = `{"model":"client-model","input":"hi","stream":true}`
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
					svc.Connector.Close()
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
				ok = res.StatusCode == 200
			}
			wantFirst := int32(1)
			if tc.first == "missing" || tc.first == "connect" || tc.first == "non-stream" {
				wantFirst = 0
			}
			if ok != tc.fallback || firstCalls.Load() != wantFirst || (lastCalls.Load() == 1) != tc.fallback || lastCalls.Load() > 1 {
				t.Fatalf("success=%t first=%d final=%d", ok, firstCalls.Load(), lastCalls.Load())
			}
			if tc.fallback && !strings.HasPrefix(tc.op, "images_") {
				for ctx.Err() == nil {
					check(t, svc.Drain(ctx))
					var n int
					check(t, svc.DB.QueryRow("SELECT count(*) FROM request_settlements").Scan(&n))
					if n > 0 {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				var n int
				var id, model, cost string
				check(t, svc.DB.QueryRow("SELECT count(*),channel_id,upstream_model,cost_amount FROM request_logs").Scan(&n, &id, &model, &cost))
				if n != 1 || id != finalID || model != "wire-model" || cost != "0.012" {
					t.Fatalf("logs=%d final=%t model=%q cost=%q", n, id == finalID, model, cost)
				}
			}
		})
	}
}

func TestRetryModelSlotsAndBudget(t *testing.T) {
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
			_, endpoint := relayFixture(t, t.Context(), "", upstream.URL, func(s *routing.Snapshot) {
				s.Settings.Retry.Enabled = true
				s.Settings.Retry.Max = tt.limit
				s.Settings.Retry.Status = []int{503}
				route := s.Routes[[2]string{"responses", "client-model"}]
				orig := route.Candidates[0]
				route.Candidates = nil
				for priority, model := range []string{"one", "two", "three"} {
					c := *orig
					c.Auth = "bearer"
					c.Connector = "general"
					c.Priority = priority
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
