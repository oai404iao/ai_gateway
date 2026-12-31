package scriptpreview

import (
	"encoding/json"
	"strings"
	"testing"
)

func chatPreviewInput(source, body string) map[string]any {
	return map[string]any{"capability_id": chatID, "operation": source, "upstream_model": "wire", "sdk_version": 1,
		"source": `transform({text(s){return s}})`, "request": json.RawMessage(body)}
}

func TestPreviewChatInboundConstraints(t *testing.T) {
	h := fixture(t)
	for _, tc := range []struct{ source, req, path string }{
		{"anthropic_messages", `{"model":"code","messages":[{"role":"user","content":"hi"}],"max_tokens":64,"thinking":{"type":"adaptive"},"title":{"enabled":true}}`, "/title"},
		{"responses", `{"model":"code","input":"hi","reasoning":{"effort":"low","summary":null},"safety_check":{"level":"high"}}`, "/safety_check"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			in := chatPreviewInput(tc.source, tc.req)
			var failure problem
			if err := json.Unmarshal(post(t, h, in, 422), &failure); err != nil || failure.Stage != "encode" || failure.Path != tc.path {
				t.Fatalf("%+v: %v", failure, err)
			}
		})
	}
}

func TestPreviewChatSourceAttribution(t *testing.T) {
	h := fixture(t)
	for _, tc := range []struct{ source, req, path string }{
		{"anthropic_messages", `{"model":"code","messages":[{"role":"user","content":"hi"}],"max_tokens":64,"metadata":{"user_id":"member-17"},"title":null}`, "/metadata"},
		{"responses", `{"model":"code","input":"hi","user":"member-17","safety_check":null}`, "/user"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			out := run(t, h, chatPreviewInput(tc.source, tc.req))
			if len(out.Losses) != 1 || out.Losses[0].Path != tc.path || strings.Contains(string(out.Effective), "member-17") {
				t.Fatalf("effective=%s losses=%v", out.Effective, out.Losses)
			}
		})
	}
}
