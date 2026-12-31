package relay_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestNativeReplay(t *testing.T) {
	const messages = `{"model":"client-model","messages":[{"role":"user","content":"read"},
		{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":""},
		{"type":"server_tool_use","id":"srv","name":"deepseek_read_url","kind":"read_link","input":{"url":"https://example.org"}},
		{"type":"web_fetch_tool_result","tool_use_id":"srv","kind":"read_link","signature":"opaque+/=","content":{"type":"web_fetch_result","url":"https://example.org",
		"content":{"type":"document","source":{"type":"text","media_type":"text/plain","data":""},"title":null}}}]},
		{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"file-api-1"}}]}],
		"tools":[{"type":"deepseek_read_url"}],"thinking":{"type":"adaptive","budget_tokens":null},"output_config":{"effort":"high"},
		"safety_check":{"level":"high"},"title":{"enabled":true},"container":null,"mcp_servers":[],"stream":null}`
	const messageUsage = `"usage":{"input_tokens":6,"cache_creation_input_tokens":0,"cache_read_input_tokens":4,"output_tokens":5,"output_tokens_details":{"thinking_tokens":3,"safety_tokens":1},"service_tier":"standard","server_tool_use":{"tool_fetch":1}}`
	const message = `{"type":"message","role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"opaque"},{"type":"text","text":"ok"}],"stop_reason":"end_turn",` + messageUsage + `}`
	const messageStream = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":6,"cache_read_input_tokens":4,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},` + messageUsage + `}

event: message_stop
data: {"type":"message_stop"}

`
	const input = `[{"type":"reasoning","content":[{"type":"reasoning_text","text":"plan"}],"summary":[],"encrypted_content":null},{"type":"web_search_call","id":"srv","kind":"read_link","action":{"type":"open_page","url":"https://example.org"},"signature":"opaque+/="}]`
	const responses = `{"model":"client-model","input":` + input + `,"stream":true,"reasoning":{"effort":"max"},"tools":[{"type":"deepseek_read_url"}],"title":{"enabled":true},"safety_check":{"level":"high"}}`
	const response = `{"object":"response","status":"completed","output":` + input + `,"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":4},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":3,"safety_tokens":1},"total_tokens":15,"server_tool_use":{"tool_fetch":1,"tool_search":0}}}`
	const responseStream = `event: response.created
data: {"type":"response.created","response":{"status":"in_progress","usage":null}}

event: response.reasoning_text.delta
data: {"type":"response.reasoning_text.delta","delta":"plan"}

event: response.completed
data: {"type":"response.completed","response":` + response + `}

`
	for _, tc := range []struct{ name, op, path, base, target, body, media, wire string }{
		{"messages-json", "anthropic_messages", "/v1/messages", "/anthropic", "/anthropic/v1/messages", messages, "application/json", message},
		{"messages-sse", "anthropic_messages", "/v1/messages", "/anthropic", "/anthropic/v1/messages", strings.Replace(messages, `"stream":null`, `"stream":true`, 1), "text/event-stream", messageStream},
		{"instructions-only", "responses", "/v1/responses", "", "/v1/responses", `{"model":"client-model","instructions":"answer","stream":null,"previous_response_id":null}`, "application/json", response},
		{"responses-sse", "responses", "/v1/responses", "/responses", "/responses", responses, "text/event-stream", responseStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want map[string]any
			check(t, json.Unmarshal([]byte(tc.body), &want))
			want["model"] = "wire-model"
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var got map[string]any
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || r.URL.Path != tc.target || !reflect.DeepEqual(got, want) {
					t.Errorf("upstream %s: %v err=%v", r.URL, got, err)
				}
				if tc.op == "anthropic_messages" && r.Header.Get("Anthropic-Beta") != "files-api-2025-04-14" {
					t.Error("missing files beta header")
				}
				w.Header().Set("Content-Type", tc.media)
				io.WriteString(w, tc.wire)
			}))
			defer mock.Close()
			s := protocolFixtureService(t, t.Context(), mock.URL+tc.base, tc.op)
			defer s.Close()
			gateway := httptest.NewServer(s.Handler())
			defer gateway.Close()
			r, err := http.NewRequestWithContext(t.Context(), "POST", gateway.URL+tc.path, strings.NewReader(tc.body))
			check(t, err)
			r.Header.Set("Authorization", "Bearer local-parity-only")
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Anthropic-Beta", "files-api-2025-04-14")
			res, err := gateway.Client().Do(r)
			check(t, err)
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			check(t, err)
			check(t, s.Drain(t.Context()))
			if res.StatusCode != 200 || string(body) != tc.wire {
				t.Fatalf("status=%d body=%q", res.StatusCode, body)
			}
			var got string
			check(t, s.DB.QueryRow(`SELECT f.outcome||' '||f.usage_state||' '||f.input_tokens||' '||f.cached_input_tokens||' '||f.output_tokens||' '||f.reasoning_tokens||' '||r.cost_amount
 FROM request_metering_facts f JOIN request_settlements r ON r.request_id=f.id`).Scan(&got))
			if got != "succeeded final 10 4 5 3 0.018" {
				t.Fatalf("unexpected metering: %s", got)
			}
			var output bool
			check(t, s.DB.QueryRow(`SELECT ttft_ms IS NOT NULL FROM request_logs`).Scan(&output))
			if tc.media == "text/event-stream" && !output {
				t.Error("missed first thinking delta")
			}
		})
	}
}
