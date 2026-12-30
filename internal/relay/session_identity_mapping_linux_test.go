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
	"github.com/oai404iao/ai_gateway/internal/routing"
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
}
