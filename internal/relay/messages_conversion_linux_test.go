package relay_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
