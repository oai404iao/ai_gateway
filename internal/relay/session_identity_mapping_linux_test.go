package relay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

func TestCodexSessionIdentityMappingHTTPAndWS(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	var mu sync.Mutex
	var capturedHTTPHeaders http.Header
	var capturedHTTPBody map[string]any
	var capturedWSHeaders http.Header
	var capturedWSBodies []map[string]any

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			mu.Lock()
			capturedWSHeaders = r.Header.Clone()
			mu.Unlock()
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				_, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				var reqObj map[string]any
				_ = json.Unmarshal(data, &reqObj)
				mu.Lock()
				capturedWSBodies = append(capturedWSBodies, reqObj)
				mu.Unlock()
				cm, _ := reqObj["client_metadata"].(map[string]any)
				mappedTurn, _ := cm["turn_id"].(string)
				respID := "resp_" + uuid.NewString()[:8]
				frames := []map[string]any{
					{"type": "response.created", "response": map[string]any{"id": respID}},
					{
						"type": "response.output_item.done",
						"item": map[string]any{
							"id":   "msg_ws_1",
							"type": "message",
							"internal_chat_message_metadata_passthrough": map[string]any{
								"turn_id":     mappedTurn,
								"create_time": 1800000100.5,
							},
						},
					},
					{
						"type": "response.completed",
						"response": map[string]any{
							"id":     respID,
							"status": "completed",
							"usage":  map[string]any{"input_tokens": 5, "output_tokens": 5, "total_tokens": 10},
							"output": []any{
								map[string]any{
									"id": "msg_ws_1",
									"internal_chat_message_metadata_passthrough": map[string]any{
										"turn_id": mappedTurn,
									},
								},
							},
						},
					},
				}
				for _, f := range frames {
					b, _ := json.Marshal(f)
					if err := c.Write(r.Context(), websocket.MessageText, b); err != nil {
						return
					}
				}
			}
		}

		raw, _ := io.ReadAll(r.Body)
		var reqObj map[string]any
		_ = json.Unmarshal(raw, &reqObj)
		mu.Lock()
		capturedHTTPHeaders = r.Header.Clone()
		capturedHTTPBody = reqObj
		mu.Unlock()

		cm, _ := reqObj["client_metadata"].(map[string]any)
		mappedTurn, _ := cm["turn_id"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		ev1, _ := json.Marshal(map[string]any{
			"type": "response.output_item.done",
			"item": map[string]any{
				"id":   "msg_1",
				"type": "message",
				"internal_chat_message_metadata_passthrough": map[string]any{
					"turn_id":     mappedTurn,
					"create_time": 1800000000.125,
				},
			},
		})
		ev2, _ := json.Marshal(map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     "resp_http_1",
				"status": "completed",
				"usage":  map[string]any{"input_tokens": 10, "output_tokens": 5, "total_tokens": 15},
				"output": []any{
					map[string]any{
						"id": "msg_1",
						"internal_chat_message_metadata_passthrough": map[string]any{
							"turn_id": mappedTurn,
						},
					},
					map[string]any{
						"id": "msg_2",
						"internal_chat_message_metadata_passthrough": map[string]any{
							"turn_id": "unknown-upstream-turn",
						},
					},
				},
			},
		})
		_, _ = w.Write([]byte("event: response.output_item.done\ndata: " + string(ev1) + "\n\n"))
		_, _ = w.Write([]byte("event: response.completed\ndata: " + string(ev2) + "\n\n"))
	}))
	defer mock.Close()

	svc, url := oauthRelayFixture(t, ctx, mock.URL+"/api", "codex", `{"account_id":"mock-account"}`, true, func(snap *routing.Snapshot) {
		for _, r := range snap.Routes {
			for _, c := range r.Candidates {
				c.SessionIdentityMappingEnabled = true
			}
		}
	})
	_ = svc

	const (
		clientSession = "019a0000-0000-7000-8000-000000000001"
		clientTurn1   = "019a0000-0000-7000-8000-000000000011"
		clientTurn2   = "019a0000-0000-7000-8000-000000000012"
		clientCtxWin  = "019a0000-0000-7000-8000-000000000021"
	)

	turnMeta, _ := json.Marshal(map[string]any{
		"session_id":        clientSession,
		"thread_id":         clientSession,
		"turn_id":           clientTurn2,
		"root_turn_id":      clientTurn2,
		"window_id":         clientSession + ":0",
		"window_number":     0,
		"context_window_id": clientCtxWin,
	})
	reqBody, _ := json.Marshal(map[string]any{
		"model":            "client-model",
		"stream":           true,
		"prompt_cache_key": clientSession,
		"client_metadata": map[string]any{
			"session_id":            clientSession,
			"thread_id":             clientSession,
			"turn_id":               clientTurn2,
			"x-codex-window-id":     clientSession + ":0",
			"x-codex-turn-metadata": string(turnMeta),
		},
		"input": []any{
			map[string]any{
				"role":    "user",
				"content": "hello",
				"internal_chat_message_metadata_passthrough": map[string]any{
					"turn_id":     clientTurn1,
					"create_time": 1800000000.0,
				},
			},
		},
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "codex_cli_rs/0.118.0")
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("Session-Id", clientSession)
	req.Header.Set("Thread-Id", clientSession)
	req.Header.Set("X-Client-Request-Id", clientSession)
	req.Header.Set("X-Codex-Window-Id", clientSession+":0")
	req.Header.Set("X-Codex-Turn-Metadata", string(turnMeta))

	resp, err := http.DefaultClient.Do(req)
	check(t, err)
	respBytes, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	check(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP status = %d, body = %s", resp.StatusCode, string(respBytes))
	}

	mu.Lock()
	h := capturedHTTPHeaders
	b := capturedHTTPBody
	mu.Unlock()

	mappedSession := h.Get("Session-Id")
	if mappedSession == "" || mappedSession == clientSession {
		t.Fatalf("Session-Id not mapped: %q", mappedSession)
	}
	if h.Get("Thread-Id") != mappedSession || h.Get("X-Client-Request-Id") != mappedSession {
		t.Fatalf("Thread-Id / X-Client-Request-Id lost equality: %q / %q vs %q", h.Get("Thread-Id"), h.Get("X-Client-Request-Id"), mappedSession)
	}
	if h.Get("X-Codex-Window-Id") != mappedSession+":0" {
		t.Fatalf("X-Codex-Window-Id = %q, want %q", h.Get("X-Codex-Window-Id"), mappedSession+":0")
	}
	if b["prompt_cache_key"] != mappedSession {
		t.Fatalf("prompt_cache_key = %v, want %q", b["prompt_cache_key"], mappedSession)
	}
	cm, _ := b["client_metadata"].(map[string]any)
	mappedTurn2, _ := cm["turn_id"].(string)
	if mappedTurn2 == "" || mappedTurn2 == clientTurn2 {
		t.Fatalf("turn_id not mapped: %q", mappedTurn2)
	}
	// History turn_id must be mapped too.
	inArr, _ := b["input"].([]any)
	pt, _ := inArr[0].(map[string]any)["internal_chat_message_metadata_passthrough"].(map[string]any)
	if pt["turn_id"] == clientTurn1 || pt["turn_id"] == "" {
		t.Fatalf("history turn_id not mapped: %v", pt["turn_id"])
	}
	// Client SSE response must have turn_id restored back to clientTurn2, and preserve unknown turn_id and create_time.
	sseText := string(respBytes)
	if !strings.Contains(sseText, `"turn_id":"`+clientTurn2+`"`) {
		t.Fatalf("SSE response did not restore client turn_id: %s", sseText)
	}
	if strings.Contains(sseText, mappedTurn2) {
		t.Fatalf("SSE response leaked mapped turn_id %q: %s", mappedTurn2, sseText)
	}
	if !strings.Contains(sseText, `"turn_id":"unknown-upstream-turn"`) || !strings.Contains(sseText, `1800000000.125`) {
		t.Fatalf("SSE response altered unknown turn_id or create_time: %s", sseText)
	}

	// Now verify WebSocket on the same credential reuses the same mappedSession and restores WS response turn_id.
	wsURL := "ws" + strings.TrimPrefix(url, "http")
	wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": {"Bearer local-parity-only"},
			"User-Agent":    {"codex_cli_rs/0.118.0"},
			"Originator":    {"codex_cli_rs"},
			"Session-Id":    {clientSession},
			"Thread-Id":     {clientSession},
		},
	})
	check(t, err)
	defer wsConn.CloseNow()

	const clientTurn3 = "019a0000-0000-7000-8000-000000000013"
	wsCreate, _ := json.Marshal(map[string]any{
		"type":             "response.create",
		"model":            "client-model",
		"prompt_cache_key": clientSession,
		"client_metadata": map[string]any{
			"session_id":        clientSession,
			"thread_id":         clientSession,
			"turn_id":           clientTurn3,
			"x-codex-window-id": clientSession + ":0",
		},
		"input": []any{},
	})
	check(t, wsConn.Write(ctx, websocket.MessageText, wsCreate))

	var wsReceived []string
	for {
		_, data, err := wsConn.Read(ctx)
		check(t, err)
		wsReceived = append(wsReceived, string(data))
		if strings.Contains(string(data), `"response.completed"`) {
			break
		}
	}

	mu.Lock()
	wh := capturedWSHeaders
	wbs := capturedWSBodies
	mu.Unlock()

	if wh.Get("Session-Id") != mappedSession {
		t.Fatalf("WS Session-Id = %q, want same mapped session %q", wh.Get("Session-Id"), mappedSession)
	}
	if len(wbs) != 1 {
		t.Fatalf("expected 1 WS create frame, got %d", len(wbs))
	}
	wcm, _ := wbs[0]["client_metadata"].(map[string]any)
	mappedTurn3, _ := wcm["turn_id"].(string)
	if mappedTurn3 == "" || mappedTurn3 == clientTurn3 || mappedTurn3 == mappedTurn2 {
		t.Fatalf("WS turn_id mapping invalid: %q", mappedTurn3)
	}
	allWS := strings.Join(wsReceived, "\n")
	if !strings.Contains(allWS, `"turn_id":"`+clientTurn3+`"`) {
		t.Fatalf("WS response did not restore clientTurn3: %s", allWS)
	}
	if strings.Contains(allWS, mappedTurn3) {
		t.Fatalf("WS response leaked mappedTurn3 %q: %s", mappedTurn3, allWS)
	}
}

func TestSessionIdentityMappingFailClosedOnDBError(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	hitUpstream := false
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitUpstream = true
		w.WriteHeader(http.StatusOK)
	}))
	defer mock.Close()

	svc, url := oauthRelayFixture(t, ctx, mock.URL+"/api", "codex", `{"account_id":"mock-account"}`, false, func(snap *routing.Snapshot) {
		for _, r := range snap.Routes {
			for _, c := range r.Candidates {
				c.SessionIdentityMappingEnabled = true
			}
		}
	})
	_, err := svc.DB.ExecContext(ctx, `DROP TABLE credential_identity_mappings`)
	check(t, err)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"model":"client-model","stream":true,"input":[]}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session-Id", "019a0000-0000-7000-8000-000000000099")

	resp, err := http.DefaultClient.Do(req)
	check(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", resp.StatusCode, string(body))
	}
	if !strings.Contains(string(body), "session_identity_mapping_unavailable") {
		t.Fatalf("body = %s, want session_identity_mapping_unavailable", string(body))
	}
	if hitUpstream {
		t.Fatal("upstream was contacted despite session identity mapping DB error")
	}

	// Verify P3-1: logged error_code must be session_identity_mapping_unavailable, not upstream_http_error.
	svc.Logs.Drain(ctx)
	var errCode, errSummary string
	err = svc.DB.QueryRowContext(ctx, `SELECT coalesce(error_code,''), coalesce(error_summary,'') FROM request_logs ORDER BY started_at DESC LIMIT 1`).Scan(&errCode, &errSummary)
	check(t, err)
	if errCode != "session_identity_mapping_unavailable" {
		t.Fatalf("logged error_code = %q, want session_identity_mapping_unavailable (summary=%q)", errCode, errSummary)
	}
	if strings.Contains(errSummary, "upstream returned HTTP") {
		t.Fatalf("logged error_summary misleadingly blames upstream: %q", errSummary)
	}
}

func TestSessionIdentityMappingDoesNotChangePricing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		ev, _ := json.Marshal(map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     "resp_price_1",
				"status": "completed",
				"usage":  map[string]any{"input_tokens": 1000, "output_tokens": 1000, "total_tokens": 2000},
			},
		})
		_, _ = w.Write([]byte("event: response.completed\ndata: " + string(ev) + "\n\n"))
	}))
	defer mock.Close()

	run := func(mappingEnabled bool) string {
		svc, url := oauthRelayFixture(t, ctx, mock.URL+"/api", "codex", `{"account_id":"mock-account"}`, false, func(snap *routing.Snapshot) {
			pol, err := billing.ParseAdvanced([]byte(`{
				"request_multipliers": [{
					"json_pointer": "/prompt_cache_key",
					"value": "shared",
					"multiplier": 0.5
				}]
			}`))
			check(t, err)
			for _, r := range snap.Routes {
				r.Policy = pol
				for _, c := range r.Candidates {
					c.SessionIdentityMappingEnabled = mappingEnabled
				}
			}
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"model":"client-model","stream":true,"prompt_cache_key":"shared","input":[]}`))
		check(t, err)
		req.Header.Set("Authorization", "Bearer local-parity-only")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Session-Id", "shared")
		resp, err := http.DefaultClient.Do(req)
		check(t, err)
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("mapping=%v status=%d", mappingEnabled, resp.StatusCode)
		}
		svc.Close()
		var cost string
		err = svc.DB.QueryRowContext(ctx, `SELECT coalesce(cost_amount,'') FROM request_settlements LIMIT 1`).Scan(&cost)
		check(t, err)
		return cost
	}

	costOff := run(false)
	costOn := run(true)
	if costOff == "" || costOff != costOn {
		t.Fatalf("identity mapping changed billed cost: off=%q on=%q", costOff, costOn)
	}
}

func TestCodexPreservesMappedCacheKeyWithoutSessionAndBodyOnlyNativeCodex(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	var mu sync.Mutex
	var gotHeaders []http.Header
	var gotBodies []map[string]any

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		gotHeaders = append(gotHeaders, r.Header.Clone())
		gotBodies = append(gotBodies, b)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"))
	}))
	defer mock.Close()

	_, url := oauthRelayFixture(t, ctx, mock.URL+"/api", "codex", `{"account_id":"mock-account"}`, false, func(snap *routing.Snapshot) {
		for _, r := range snap.Routes {
			for _, c := range r.Candidates {
				c.SessionIdentityMappingEnabled = true
			}
		}
	})

	// P1-2: Pi without Session-Id, distinct prompt_cache_key values must remain distinct upstream.
	for _, key := range []string{"cache-A", "cache-B"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"model":"client-model","stream":true,"prompt_cache_key":"`+key+`","input":[]}`))
		check(t, err)
		req.Header.Set("Authorization", "Bearer local-parity-only")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "pi/1.0")
		resp, err := http.DefaultClient.Do(req)
		check(t, err)
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("Pi cache %s status=%d", key, resp.StatusCode)
		}
	}

	mu.Lock()
	pckA, _ := gotBodies[0]["prompt_cache_key"].(string)
	pckB, _ := gotBodies[1]["prompt_cache_key"].(string)
	mu.Unlock()
	if pckA == "" || pckB == "" || pckA == "cache-A" || pckB == "cache-B" || pckA == pckB {
		t.Fatalf("expected distinct mapped prompt_cache_key values, got A=%q B=%q", pckA, pckB)
	}

	// Boundary 2: native Codex with body-only client_metadata.session_id must get stable Session-Id/Thread-Id across requests.
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"model":"client-model","stream":true,"client_metadata":{"session_id":"body-only-sess"},"input":[]}`))
		check(t, err)
		req.Header.Set("Authorization", "Bearer local-parity-only")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "codex_cli_rs/0.118.0")
		req.Header.Set("Originator", "codex_cli_rs")
		resp, err := http.DefaultClient.Do(req)
		check(t, err)
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("native body-only status=%d", resp.StatusCode)
		}
	}

	mu.Lock()
	h2, h3 := gotHeaders[2], gotHeaders[3]
	mu.Unlock()
	if h2.Get("Session-Id") == "" || h2.Get("Session-Id") == "body-only-sess" || h2.Get("Session-Id") != h3.Get("Session-Id") {
		t.Fatalf("expected stable mapped Session-Id for body-only native Codex, got %q vs %q", h2.Get("Session-Id"), h3.Get("Session-Id"))
	}
	if h2.Get("Thread-Id") != h2.Get("Session-Id") || h3.Get("Thread-Id") != h3.Get("Session-Id") {
		t.Fatalf("expected Thread-Id to match Session-Id, got %q/%q and %q/%q", h2.Get("Thread-Id"), h2.Get("Session-Id"), h3.Get("Thread-Id"), h3.Get("Session-Id"))
	}
}

func TestGeneralHeaderRenameAndHistoryRestoreAndWSResume(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	var mu sync.Mutex
	var gotHTTPHeaders http.Header
	var wsTurn int

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				_, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				var reqObj map[string]any
				_ = json.Unmarshal(data, &reqObj)
				mu.Lock()
				wsTurn++
				respID := "resp_gen_" + string(rune('0'+wsTurn))
				mu.Unlock()
				for _, f := range []map[string]any{
					{"type": "response.created", "response": map[string]any{"id": respID}},
					{"type": "response.completed", "response": map[string]any{"id": respID, "status": "completed", "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}},
				} {
					b, _ := json.Marshal(f)
					if err := c.Write(r.Context(), websocket.MessageText, b); err != nil {
						return
					}
				}
			}
		}

		raw, _ := io.ReadAll(r.Body)
		var reqObj map[string]any
		_ = json.Unmarshal(raw, &reqObj)
		mu.Lock()
		gotHTTPHeaders = r.Header.Clone()
		mu.Unlock()

		cm, _ := reqObj["client_metadata"].(map[string]any)
		mappedTurn, _ := cm["turn_id"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		ev, _ := json.Marshal(map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     "resp_gen_http",
				"status": "completed",
				"usage":  map[string]any{"input_tokens": 2, "output_tokens": 2},
				"output": []any{
					map[string]any{
						"id": "msg_1",
						"internal_chat_message_metadata_passthrough": map[string]any{
							"turn_id": mappedTurn,
						},
					},
				},
			},
		})
		_, _ = w.Write([]byte("event: response.completed\ndata: " + string(ev) + "\n\n"))
	}))
	defer mock.Close()

	plan, err := transform.CompileOperation("responses", []byte(`{
		"version": 1,
		"api_format": "open_ai_responses",
		"request_headers": {"rename": {"Session-Id": "X-Partner-Session"}}
	}`), nil)
	check(t, err)

	svc, url := oauthRelayFixture(t, ctx, mock.URL+"/api", "codex", `{"account_id":"mock-account"}`, true, func(snap *routing.Snapshot) {
		for _, r := range snap.Routes {
			for _, c := range r.Candidates {
				c.Provider = "general"
				c.Auth = "bearer"
				c.Secret = "sk-general-test"
				c.SessionIdentityMappingEnabled = true
				if r.Operation == "responses" {
					c.Plan = plan
				} else {
					c.UpstreamSessionHeader = "Session-Id"
				}
			}
		}
	})

	// P1-3 Case 1 + P2-3: General header rename maps before rename, and SSE restores turn_id.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"model":"client-model","stream":true,"prompt_cache_key":"shared","client_metadata":{"turn_id":"orig-turn-1"},"input":[]}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session-Id", "shared")
	req.Header.Set("X-Client-Request-Id", "shared")
	resp, err := http.DefaultClient.Do(req)
	check(t, err)
	respBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("general HTTP status=%d body=%s", resp.StatusCode, respBytes)
	}
	mu.Lock()
	partner := gotHTTPHeaders.Get("X-Partner-Session")
	clientReq := gotHTTPHeaders.Get("X-Client-Request-Id")
	mu.Unlock()
	if partner == "" || partner == "shared" || partner != clientReq {
		t.Fatalf("renamed header leaked or mismatched: X-Partner-Session=%q X-Client-Request-Id=%q", partner, clientReq)
	}
	if !strings.Contains(string(respBytes), `"turn_id":"orig-turn-1"`) {
		t.Fatalf("General SSE response did not restore turn_id: %s", respBytes)
	}

	// P2-1 + P2-2: General WS resume with UpstreamSessionHeader + transient DB failure preserves continuation.
	wsURL := "ws" + strings.TrimPrefix(url, "http")
	wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": {"Bearer local-parity-only"},
			"User-Agent":    {"codex_cli_rs/0.118.0"},
			"Originator":    {"codex_cli_rs"},
		},
	})
	check(t, err)
	defer wsConn.CloseNow()

	// Turn 1: session only in body.
	check(t, wsConn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model","client_metadata":{"session_id":"ws-body-sess"},"input":[]}`)))
	var respID1 string
	for {
		_, data, err := wsConn.Read(ctx)
		check(t, err)
		var ev map[string]any
		_ = json.Unmarshal(data, &ev)
		if ev["type"] == "response.completed" {
			respID1, _ = ev["response"].(map[string]any)["id"].(string)
			break
		}
	}
	if respID1 == "" {
		t.Fatal("missing respID1")
	}

	// P2-2: Simulate temporary DB failure on turn 2, expect 503 session_identity_mapping_unavailable and preserved continuation.
	_, err = svc.DB.ExecContext(ctx, `ALTER TABLE credential_identity_mappings RENAME TO credential_identity_mappings_bak`)
	check(t, err)
	check(t, wsConn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model","previous_response_id":"`+respID1+`","prompt_cache_key":"new-key-trigger-db","input":[]}`)))
	_, errFrame, err := wsConn.Read(ctx)
	check(t, err)
	if !strings.Contains(string(errFrame), "session_identity_mapping_unavailable") {
		t.Fatalf("expected session_identity_mapping_unavailable, got %s", errFrame)
	}

	// Recover DB and reconnect to retry turn 2 without repeating session_id -> P2-1 + P2-2 must succeed (not 404).
	_, err = svc.DB.ExecContext(ctx, `ALTER TABLE credential_identity_mappings_bak RENAME TO credential_identity_mappings`)
	check(t, err)
	wsConn2, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": {"Bearer local-parity-only"},
			"User-Agent":    {"codex_cli_rs/0.118.0"},
			"Originator":    {"codex_cli_rs"},
		},
	})
	check(t, err)
	defer wsConn2.CloseNow()
	check(t, wsConn2.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model","previous_response_id":"`+respID1+`","input":[]}`)))
	var completed2 bool
	for {
		_, data, err := wsConn2.Read(ctx)
		check(t, err)
		if strings.Contains(string(data), `"response.completed"`) {
			completed2 = true
			break
		}
		if strings.Contains(string(data), `"error"`) {
			t.Fatalf("WS resume failed after DB recovery: %s", data)
		}
	}
	if !completed2 {
		t.Fatal("turn 2 did not complete")
	}
}

func TestMappedWSClientRequestIDContinuation(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"general", "codex"} {
		for _, requestID := range []string{"session", "thread", "independent"} {
			t.Run(provider+"/"+requestID, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				t.Cleanup(cancel)
				f := &sessionFlow{wsReload: wsReload{ctx: ctx, seen: make(chan wsCreate, 1)}}
				peer := httptest.NewServer(http.HandlerFunc(f.upstream))
				t.Cleanup(peer.Close)
				f.s = fixtureService(t, ctx, peer.URL, "codex", `{"account_id":"mock-account"}`, true, func(snap *routing.Snapshot) {
					for _, c := range snap.Routes[[2]string{"responses-ws", "client-model"}].Candidates {
						c.SessionIdentityMappingEnabled = true
						if provider == "general" {
							c.Provider, c.Auth = "general", "bearer"
						}
					}
				})
				f.h = f.s.Handler()
				t.Cleanup(f.s.Close)
				f.dial(t, http.Header{"Originator": {"codex_cli_rs"}, "X-Client-Request-Id": {requestID}})
				create := `{"type":"response.create","model":"client-model","client_metadata":{"session_id":"session"}}`
				if requestID == "thread" {
					create = `{"type":"response.create","model":"client-model","client_metadata":{"session_id":"session","thread_id":"thread"}}`
				}
				first := f.completed(t, create, "wire-model", "", 1)
				want := requestID
				if requestID != "independent" {
					check(t, f.s.DB.QueryRowContext(ctx, `SELECT gateway_identity FROM credential_identity_mappings WHERE identity_type='session' AND client_identity=$1`, requestID).Scan(&want))
				}
				if got := first.header.Get("X-Client-Request-Id"); got != want || first.Metadata.Session == "session" || first.Metadata.Session == "" {
					t.Fatalf("request ID=%q want %q; session=%q", got, want, first.Metadata.Session)
				}
				f.completed(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`, "wire-model", "resp1", 1)
				f.completed(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp2","prompt_cache_key":"independent"}`, "wire-model", "resp2", 1)
				f.rejected(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp3","client_metadata":{"session_id":"different"}}`, 404, "previous_response_not_found")
				f.drain(t)
			})
		}
	}
}

func TestMappedCodexTurnHeaderRename(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	publishChange(t, s, `UPDATE upstream_credentials SET session_identity_mapping_enabled=true,updated_at=ag_now();
 UPDATE channel_capabilities SET updated_at=ag_now(),override_document='{"version":2,"api_format":"open_ai_responses","request_headers":{"rename":{"X-Codex-Turn-State":"X-Codex-Turn-Metadata"}}}' WHERE operation='responses'`)
	h := http.Header{"Originator": {"codex_cli_rs"}, "X-Codex-Turn-State": {`{"turn_id":"T","root_turn_id":"T","context_window_id":"window"}`}}
	const body = `"client_metadata":{"turn_id":"T","root_turn_id":"T","x-codex-turn-metadata":"{\"turn_id\":\"T\",\"root_turn_id\":\"T\"}"}`
	for _, filtered := range []bool{false, true} {
		if filtered {
			publishChange(t, s, enableCodexFilter)
		}
		wire := post(h, body)
		var out struct {
			Client map[string]any `json:"client_metadata"`
		}
		check(t, json.Unmarshal([]byte(wire.body), &out))
		var turn string
		check(t, s.DB.QueryRow(`SELECT gateway_identity FROM credential_identity_mappings WHERE identity_type='turn' AND client_identity='T'`).Scan(&turn))
		nested, _ := out.Client["x-codex-turn-metadata"].(string)
		for _, raw := range []string{wire.header.Get("X-Codex-Turn-Metadata"), nested} {
			var meta map[string]any
			check(t, json.Unmarshal([]byte(raw), &meta))
			if meta["turn_id"] != turn || meta["root_turn_id"] != turn || out.Client["turn_id"] != turn || out.Client["root_turn_id"] != turn || meta["context_window_id"] == "window" {
				t.Fatalf("filter=%t: expected one mapping %q in header and body; got %v, %v", filtered, turn, meta, out.Client)
			}
		}
	}
}
