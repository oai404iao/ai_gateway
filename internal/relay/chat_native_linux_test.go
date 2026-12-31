package relay_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNativeChatCompletions(t *testing.T) {
	const call = `"index":0,"id":"read1","type":"deepseek_read_url","kind":"read_link","action":{"type":"read_link","url":"https://example.com/post"}`
	const result = call + `,"status":"completed","page":{"url":"https://example.com/post","title":"Post"}`
	const metadata = `"server_tool_calls":[{"index":0,"reasoning_content":"read","calls":[{` + result + `,"signature":"opaque+/="}]}],"annotations":[{"type":"url_citation","url_citation":{"url":"https://example.com/post","title":"Post","start_index":0,"end_index":1}}],"title":"标题"`
	const message = `{"role":"assistant","reasoning_content":"answer","content":"好",` + metadata + `}`
	const history = `{"model":"client-model","user":"legacy","user_id":"demo","title":{"enabled":true},"safety_check":{"level":"high"},
		"thinking":{"type":"enabled"},"reasoning_effort":"max","tools":[{"type":"deepseek_web_search"},{"type":"deepseek_read_url"}],
		"messages":[{"role":"user","content":"https://example.com/post"},` + message + `,
		{"role":"user","content":"lookup"},
		{"role":"assistant","content":null,"reasoning_content":"lookup","tool_calls":[{"id":"c1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":[{"type":"file","file_data":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=","filename":"a.png"}]},
		{"role":"latest_reminder","content":"2026-11-09,星期一,新加坡,Web,中文"},
		{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/img.png","detail":"original"}},{"type":"file","file_id":"file-api-1"}]}],"stream":true}`
	const request = `{"model":"client-model","messages":[{"role":"user","content":"hi"}]`
	const stream = request + `,"stream":true}`
	const usage = `"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_cache_hit_tokens":4,"prompt_cache_miss_tokens":6,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":3,"safety_tokens":1},"server_tool_use":{"tool_fetch":1}}`
	const reply = `{"choices":[{"index":0,"message":` + message + `,"finish_reason":"stop"}],` + usage + `}`
	const frames = `: keep-alive

data: {"choices":[{"index":0,"delta":{"reasoning_content":"read"},"finish_reason":null}],"usage":null}

data: {"choices":[{"index":0,"delta":{},"server_tool_event":{"type":"step_reasoning_done","step":0}}]}

data: {"choices":[{"index":0,"delta":{},"server_tool_event":{"type":"call_started","step":0,"call":{` + call + `}}}]}

data: {"choices":[{"index":0,"delta":{},"server_tool_event":{"type":"call_completed","step":0,"call":{` + result + `}}}]}

data: {"choices":[{"index":0,"delta":{"reasoning_content":"answer"}}]}

data: {"choices":[{"index":0,"delta":{"content":"好"}}]}

`
	const tail = `data: {"choices":[{"index":0,"delta":{"content":"",` + metadata + `},"finish_reason":"stop"}],` + usage + "}\n\ndata: [DONE]\n\n"
	const failure = `"error":{"type":"api_error","message":"Generation failed"},` + usage
	const success = "succeeded completed final 0.018 0.018 -"
	const failed = "failed failed final 0.018 0 "
	for _, tc := range []struct{ name, body, media, wire, want string }{
		{"history", history, "text/event-stream", frames + tail, success},
		{"nullable", request + `,"stream":null}`, "application/json", "\n" + reply, success},
		{"aborted", request + `,"stream":false}`, "application/json", strings.Replace(reply, `"stop"`, `"aborted"`, 1), failed + "aborted"},
		{"resources", stream, "text/event-stream", frames + strings.Replace(tail, `"stop"`, `"insufficient_system_resource"`, 1), failed + "insufficient_system_resource"},
		{"error-json", request + `}`, "application/json", `{` + failure + `}`, failed + "api_error"},
		{"error-sse", stream, "text/event-stream", frames + `data: {"choices":[],` + failure + "}\n\n", failed + "api_error"},
		{"cache-conflict", stream, "text/event-stream", strings.Replace(tail, `"prompt_cache_miss_tokens":6`, `"prompt_cache_miss_tokens":9`, 1), "succeeded completed partial - - -"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want map[string]any
			check(t, json.Unmarshal([]byte(tc.body), &want))
			want["model"] = "wire-model"
			var calls atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var got map[string]any
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || r.URL.Path != "/v1/chat/completions" || !reflect.DeepEqual(got, want) {
					t.Errorf("upstream %s: %v err=%v", r.URL, got, err)
				}
				w.Header().Set("Content-Type", tc.media)
				io.WriteString(w, tc.wire)
			}))
			defer mock.Close()
			s := protocolFixtureService(t, t.Context(), mock.URL, "chat_completion")
			defer s.Close()
			w := chatPost(s.Handler(), tc.body)
			check(t, s.Drain(t.Context()))
			if calls.Load() != 1 || w.Code != 200 || w.Body.String() != tc.wire {
				t.Fatalf("calls=%d status=%d body=%q", calls.Load(), w.Code, w.Body.String())
			}
			var got string
			check(t, s.DB.QueryRow(`SELECT f.outcome||' '||f.upstream_outcome||' '||f.usage_state||' '||coalesce(f.calculated_amount,'-')||' '||coalesce(r.cost_amount,'-')||' '||coalesce(l.error_code,'-')
 FROM request_metering_facts f JOIN request_logs l ON l.id=f.id LEFT JOIN request_settlements r ON r.request_id=f.id
 WHERE f.delivery_outcome='delivered' AND f.input_tokens=10 AND f.cached_input_tokens=4 AND f.output_tokens=5 AND f.reasoning_tokens=3`).Scan(&got))
			if got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}
