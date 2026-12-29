package routing_test

import (
	"errors"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

func TestSessionHeaderOwnership(t *testing.T) {
	plan, err := transform.Compile("open_ai_responses", "responses",
		[]byte(`{"api_format":"open_ai_responses","version":1,"request_headers":{"set":{"x-set":"X-Value"},"remove":["X-remove"]}}`),
		[]byte(`{"api_format":"open_ai_responses","version":2,"request_headers":{"rename":{"X-Src":"x-dst"}},"response_headers":{"remove":["X-Response"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	general, _ := builtin.Default().Lookup("general")
	codex, _ := builtin.Default().Lookup("codex")
	c := routing.Candidate{Auth: "header", Header: "X-Custom-Credential", Plan: plan}
	for _, name := range []string{"Authorization", "x-CUSTOM-credential", "X-SET", "x-Remove", "x-src", "X-DST"} {
		c.UpstreamSessionHeader = name
		if !errors.Is(c.ValidateSessionHeader(general.Provider()), routing.ErrInvalidConfig) {
			t.Errorf("accepted conflict with %q", name)
		}
	}
	for _, name := range []string{"", "Session-Id", "session_id", "X-Session-ID", "X-Value", "X-Response"} {
		c.UpstreamSessionHeader = name
		if err := c.ValidateSessionHeader(general.Provider()); err != nil {
			t.Errorf("rejected %q: %v", name, err)
		}
	}
	for _, name := range []string{"SESSION-id", "thread-id", "vErSion", "ChatGPT-Account-ID", "X-OpenAI-FedRamp", "X-Codex-Installation-ID", "X-Codex-Turn-Metadata", "x-codex-window-id"} {
		c.UpstreamSessionHeader = name
		if !errors.Is(c.ValidateSessionHeader(codex.Provider()), routing.ErrInvalidConfig) {
			t.Errorf("accepted Codex header %q", name)
		}
	}
}
