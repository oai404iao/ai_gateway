package relay_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMessagesRefusalMetering(t *testing.T) {
	const start = `event: message_start
data: {"type":"message_start","message":{"id":"m","role":"assistant","content":[],"usage":{"input_tokens":2,"output_tokens":0}}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal"}}`
	const usage = `,"usage":{"output_tokens":3,"output_tokens_details":{"safety_tokens":1}}}` + "\n\n"
	const stop = "event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	for _, tc := range []struct{ name, tail, want string }{
		{"clean EOF", usage, "succeeded delivered completed final 2 3 0.008"},
		{"message_stop", usage + stop, "succeeded delivered completed final 2 3 0.008"},
		{"no final output count", `,"usage":{"input_tokens":2}}` + "\n\n", "failed delivered incomplete partial 2 0 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, start+tc.tail)
			}))
			defer mock.Close()
			s := protocolFixtureService(t, t.Context(), mock.URL, "anthropic_messages")
			defer s.Close()
			publishChange(t, s, strings.ReplaceAll(chatToResponses, "'responses'", "'anthropic_messages'"))
			w := chatPost(s.Handler(), `{"model":"client-model","messages":[{"role":"user","content":"hi"}],"safety_check":{"level":"high"},"stream":true}`)
			check(t, s.Drain(t.Context()))
			body := w.Body.String()
			if w.Code != 200 || strings.Count(body, `"finish_reason":"content_filter"`) != 1 || strings.Count(body, "data: [DONE]") != 1 {
				t.Fatalf("status=%d body=%s", w.Code, body)
			}
			var receipts int
			var facts string
			check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_settlements),
 f.outcome||' '||f.delivery_outcome||' '||f.upstream_outcome||' '||f.usage_state||' '||f.input_tokens||' '||f.output_tokens||' '||r.cost_amount
 FROM request_metering_facts f JOIN request_settlements r ON r.request_id=f.id`).Scan(&receipts, &facts))
			t.Logf("dispatches=%d receipts=%d facts=%s", calls.Load(), receipts, facts)
			if calls.Load() != 1 || receipts != 1 || facts != tc.want {
				t.Fatalf("want one dispatch, one receipt and %s", tc.want)
			}
		})
	}
}

func TestMessagesCodexOutputLimitAndErrors(t *testing.T) {
	codex := &continuationPeer{httpReply: func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens       json.RawMessage `json:"max_tokens"`
			MaxOutputTokens json.RawMessage `json:"max_output_tokens"`
			Input           json.RawMessage
			Reasoning       struct{ Effort string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.MaxTokens != nil || body.MaxOutputTokens != nil || body.Input == nil || body.Reasoning.Effort != "high" {
			t.Errorf("unexpected Codex request: %+v, %v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"message":"slow down","code":"rate_limit_exceeded"}}`)
	}}
	s, _ := codex.serve(t, "off")
	h := s.Handler()
	publishChange(t, s, strings.ReplaceAll(chatToResponses, "chat_completion", "anthropic_messages"))
	post := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
		r.Header.Set("X-Api-Key", "local-parity-only")
		r.Header.Set("Anthropic-Version", "2023-06-01")
		r.Header.Set("Content-Type", "application/json")
		return inputPost(h, r)
	}
	const start = `{"model":"client-model","stream":true,"messages":[` + firstQuestion + `]`
	denied := post(start + `,"max_tokens":64,"thinking":{"type":"invalid"}}`)
	checkSessionReply(t, denied, 400, `"type":"invalid_request_error"`)
	checkSessionReply(t, denied, 400, `unsupported_conversion /thinking/type`)
	denied = post(start + `,"safety_check":{"level":"high"}}`)
	checkSessionReply(t, denied, 400, `unsupported_conversion /safety_check`)
	denied = post(start + `,"title":{"enabled":true}}`)
	checkSessionReply(t, denied, 400, `unsupported_conversion /title`)
	codex.counts(t, 0, 0, 0)

	reply := post(start + `,"max_tokens":64,"thinking":{"type":"adaptive"}}`)
	checkSessionReply(t, reply, 429, `"type":"rate_limit_error"`)
	checkSessionReply(t, reply, 429, `"message":"slow down"`)
	check(t, s.Drain(t.Context()))
	codex.counts(t, 0, 0, 1)
}
