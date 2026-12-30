package protocol

import (
	"encoding/json"
	"testing"
)

func TestProbeWireFormats(t *testing.T) {
	for _, tc := range []struct {
		operation string
		format    Format
		stream    bool
		path      string
		body      string
	}{
		{"responses", Responses, true, "/v1/responses", `{"input":"hello","model":"test-1","stream":true}`},
		{"chat_completion", Chat, false, "/v1/chat/completions", `{"messages":[{"content":"hello","role":"user"}],"model":"test-1","stream":false}`},
		{"anthropic_messages", Anthropic, false, "/v1/messages", `{"max_tokens":16,"messages":[{"content":"hello","role":"user"}],"model":"test-1","stream":false}`},
		{"gemini_generate_content", Gemini, false, "/v1beta/models/test-1:generateContent", `{"contents":[{"parts":[{"text":"hello"}],"role":"user"}]}`},
	} {
		path, body := Probe(tc.operation, "test-1", "hello", tc.stream)
		b, err := json.Marshal(body)
		if err != nil || ForOperation(tc.operation) != tc.format || path != tc.path || string(b) != tc.body {
			t.Errorf("%s: %s %s %s, %v", tc.operation, ForOperation(tc.operation), path, b, err)
		}
	}
	for _, op := range []string{"responses-ws", "web_search", "images_edit", "images_generation", "unknown"} {
		if path, _ := Probe(op, "test-1", "hello", false); path != "" {
			t.Errorf("unsupported probe %s: %s", op, path)
		}
	}
	for _, model := range []string{"", "..", "one/two", "m:generateContent", "m?query", "m%2F", "m#fragment"} {
		if path, _ := Probe("gemini_generate_content", model, "hello", false); path != "" {
			t.Errorf("invalid Gemini probe model %q: %s", model, path)
		}
	}
}
