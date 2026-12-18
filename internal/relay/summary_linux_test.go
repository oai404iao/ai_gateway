package relay_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestPersistedErrorSummary(t *testing.T) {
	for _, tc := range []struct {
		name, protocol         string
		status                 int
		payload, code, summary string
	}{
		{"HTTP", "non_stream", 503, `{"error":{"code":"overloaded","message":"Provider overloaded. Retry in 15 seconds.","param":"SENSITIVE"},"request_id":"private"}`, "overloaded", "Provider overloaded. Retry in 15 seconds."},
		{"SSE", "sse", 200, `data: {"type":"response.failed","response":{"error":{"code":"provider_error","message":"upstream quota exhausted"},"input":"SENSITIVE"}}` + "\n\n", "provider_error", "upstream quota exhausted"},
		{"Codex HTTP", "codex-http", 429, `{"error":{"code":"rate_limit_exceeded","message":"Rate limit exceeded. Try again in 30 seconds.","input":"SENSITIVE"}}`, "rate_limit_exceeded", "Rate limit exceeded. Try again in 30 seconds."},
		{"Chinese error", "non_stream", 429, `{"error":{"message":"请求过于频繁，请稍后重试。"}}`, "upstream_http_error", "请求过于频繁，请稍后重试。"},
		{"Codex WS", "codex-ws", 200, `{"type":"error","status":429,"error":{"code":"rate_limit_exceeded","message":"Rate limit exceeded. Try again in 30 seconds.","input":"SENSITIVE"}}`, "rate_limit_exceeded", "Rate limit exceeded. Try again in 30 seconds."},
		{"WS", "websocket", 200, `{"type":"error","error":{"type":"rate_limit_error","message":"Rate limit exceeded.","input":"SENSITIVE"}}`, "rate_limit_error", "Rate limit exceeded."},
		{"context length", "non_stream", 400, `{"error":{"code":"context_length_exceeded","message":"This model's maximum context length is 8192 tokens. However, your messages resulted in 9430 tokens. Please reduce the length of the messages.","input":"SENSITIVE"}}`, "context_length_exceeded", "This model's maximum context length is 8192 tokens. However, your messages resulted in 9430 tokens. Please reduce the length of the messages."},
		{"suspended", "non_stream", 403, `{"error":{"code":"account_suspended","message":"Your account has been suspended."}}`, "account_suspended", "Your account has been suspended."},
		{"parameter", "non_stream", 400, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: 'temperature'","param":"temperature"}}`, "unsupported_parameter", "Unsupported parameter: 'temperature'"},
		{"Chinese parameter", "non_stream", 400, `{"error":{"code":"参数错误","message":"当前模型不支持此请求参数"}}`, "参数错误", "当前模型不支持此请求参数"},
		{"long", "non_stream", 400, `{"error":{"code":"custom","message":"` + strings.Repeat("错误", 500) + `"}}`, "custom", strings.Repeat("错误", 500)},
		{"credential", "non_stream", 401, `{"error":{"code":"invalid_api_key","message":"Incorrect API key provided: local-mock-only"}}`, "invalid_api_key", "Incorrect API key provided: local-mock-only"},
		{"plain text", "non_stream", 429, `Bearer raw-response`, "upstream_http_error", "Bearer raw-response"},
		{"custom WS code", "websocket", 200, `{"type":"error","error":{"code":"sk-opaque-secret","message":"echoed prompt from user"}}`, "sk-opaque-secret", "echoed prompt from user"},
		{"multi-line SSE", "sse", 200, `data: {"type":"error","message":"Quota exceeded.\nAuthorization: Bearer secret","code":"untrusted_header_value"}` + "\n\n", "untrusted_header_value", "Quota exceeded.\nAuthorization: Bearer secret"},
		{"no message", "non_stream", 400, `{"error":{"code":"unsupported","param":"x"}}`, "unsupported", ""},
		{"empty error", "non_stream", 502, "", "upstream_http_error", "The upstream returned HTTP 502."},
		{"missing terminal", "sse", 200, "data: {}\n\n", "upstream_body_error", "The upstream stream ended without a terminal event."},
		{"success", "non_stream", 200, `{"message":"Rate limit exceeded.","usage":{"input_tokens":1,"output_tokens":2}}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			socket := tc.protocol == "websocket" || tc.protocol == "codex-ws"
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if socket {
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
					if err = c.Write(ctx, websocket.MessageText, []byte(tc.payload)); err != nil {
						t.Error(err)
					}
					return
				}
				if tc.protocol == "sse" {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.payload)
			}))
			defer mock.Close()
			bin, base := "", mock.URL
			if strings.HasPrefix(tc.protocol, "codex-") {
				bin = os.Getenv("GATEWAY_TEST_CONNECTOR")
				if bin == "" {
					t.Skip("set GATEWAY_TEST_CONNECTOR for real connector errors")
				}
				base += "/api"
			}
			s, url := relayFixture(t, ctx, bin, base, func(snap *routing.Snapshot) {
				if bin == "" {
					for _, r := range snap.Routes {
						r.Candidates[0].Connector = "general"
						r.Candidates[0].Auth = "bearer"
					}
				}
			})
			hdr := http.Header{"Authorization": {"Bearer local-parity-only"}, "Content-Type": {"application/json"}}
			if socket {
				c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: hdr})
				check(t, err)
				defer c.CloseNow()
				check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
				_, _, err = c.Read(ctx)
				check(t, err)
			} else {
				body := `{"model":"client-model","input":"echoed prompt from user"}`
				if tc.protocol == "sse" || tc.protocol == "codex-http" {
					body = `{"model":"client-model","stream":true,"input":"test"}`
				}
				req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(body))
				check(t, err)
				req.Header = hdr
				res, err := http.DefaultClient.Do(req)
				check(t, err)
				defer res.Body.Close()
				_, err = io.Copy(io.Discard, res.Body)
				check(t, err)
				if res.StatusCode != tc.status {
					t.Fatalf("HTTP %d", res.StatusCode)
				}
			}
			var code, summary sql.NullString
			for {
				check(t, s.Drain(ctx))
				err := s.DB.QueryRowContext(ctx, "SELECT error_code,error_summary FROM request_logs").Scan(&code, &summary)
				if !errors.Is(err, sql.ErrNoRows) {
					check(t, err)
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			message := summary.String
			payload := strings.TrimSpace(strings.TrimPrefix(tc.payload, "data: "))
			if tc.code != "" && tc.name != "missing terminal" && strings.HasPrefix(payload, "{") {
				var want, got any
				check(t, json.Unmarshal([]byte(payload), &want))
				detail := summary.String
				if tc.summary != "" {
					message, detail, _ = strings.Cut(summary.String, "\n\n")
				} else {
					message = ""
				}
				if json.Unmarshal([]byte(detail), &got) != nil || !reflect.DeepEqual(want, got) {
					t.Errorf("structured error lost: %q", detail)
				}
			}
			if code.String != tc.code || message != tc.summary || summary.Valid != (tc.code != "") {
				t.Errorf("persisted error %q, summary %q", code.String, summary.String)
			}
		})
	}
}
