package policy

import (
	"net/http"
	"strings"
	"testing"
)

func TestAnthropicMessagesPolicy(t *testing.T) {
	h := http.Header{
		"X-Api-Key":                 {"sk-ant-client-secret"},
		"Authorization":             {"Bearer client-secret"},
		"Anthropic-Version":         {"2026-10-21"},
		"Anthropic-Beta":            {"prompt-caching-2024-07-31"},
		"Anthropic-User-Profile-Id": {"profile-1"},
		"Anthropic-Workspace-Id":    {"ws-1"},
		"X-Stainless-Lang":          {"js"},
		"X-Unknown-Header":          {"drop-me"},
	}
	filtered := Header(h)
	if filtered.Get("X-Api-Key") != "" || filtered.Get("Authorization") != "" {
		t.Fatalf("auth headers must be stripped: %+v", filtered)
	}
	if filtered.Get("Anthropic-Version") != "2026-10-21" || filtered.Get("Anthropic-Beta") != "prompt-caching-2024-07-31" || filtered.Get("Anthropic-Workspace-Id") != "ws-1" {
		t.Fatalf("protocol headers must be preserved: %+v", filtered)
	}
	if filtered.Get("X-Unknown-Header") != "" {
		t.Fatalf("unknown header should be stripped: %+v", filtered)
	}

	body := `{"model":"claude-opus-4-6","max_tokens":1024,"stream":true,"service_tier":"priority","output_config":{"effort":"XHIGH"},"temperature":0.5,"messages":[{"role":"user","content":"hi"}],"unknown_field":123}`
	r, err := Parse("anthropic_messages", []byte(body), h)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if r.Model != "claude-opus-4-6" || !r.Stream || r.Tier != "priority" || r.ReasoningEffort != "xhigh" {
		t.Fatalf("unexpected parsed request: %+v", r)
	}
	out, err := r.ForModel("claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("ForModel failed: %v", err)
	}
	s := string(out)
	if strings.Contains(s, "unknown_field") || !strings.Contains(s, `"model":"claude-sonnet-4-6"`) || !strings.Contains(s, `"temperature":0.5`) {
		t.Fatalf("unexpected filtered body: %s", s)
	}
}

func TestGeminiGenerateContentPolicy(t *testing.T) {
	h := http.Header{
		"X-Goog-Api-Key":    {"AIza-client-secret"},
		"X-Goog-Api-Client": {"genai-js/1.0.0"},
		"Api-Revision":      {"2026-01-01"},
		"X-Unknown-Header":  {"drop-me"},
	}
	filtered := Header(h)
	if filtered.Get("X-Goog-Api-Key") != "" {
		t.Fatalf("x-goog-api-key must be stripped: %+v", filtered)
	}
	if filtered.Get("X-Goog-Api-Client") != "genai-js/1.0.0" || filtered.Get("Api-Revision") != "2026-01-01" {
		t.Fatalf("gemini headers must be preserved: %+v", filtered)
	}

	body := `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"serviceTier":"FLEX","generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}},"unknownField":1}`
	r, err := Parse("gemini_generate_content", []byte(body), h)
	if err != nil {
		t.Fatalf("Parse without body model failed: %v", err)
	}
	if r.Model != "" || r.Tier != "FLEX" || r.ReasoningEffort != "high" {
		t.Fatalf("unexpected parsed gemini request: %+v", r)
	}
	out, err := r.ForModel("gemini-2.5-pro")
	if err != nil {
		t.Fatalf("ForModel failed: %v", err)
	}
	s := string(out)
	if strings.Contains(s, "unknownField") || strings.Contains(s, `"model"`) {
		t.Fatalf("gemini ForModel must not inject model field and must strip unknownField: %s", s)
	}

	snakeBody := `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"service_tier":"priority","generation_config":{"thinking_config":{"thinking_level":"minimal"}}}`
	r2, err := Parse("gemini_generate_content", []byte(snakeBody), h)
	if err != nil || r2.Tier != "priority" || r2.ReasoningEffort != "minimal" {
		t.Fatalf("snake_case gemini fields failed: %+v err=%v", r2, err)
	}
}
