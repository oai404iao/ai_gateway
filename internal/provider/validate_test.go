package provider_test

import (
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func TestValidatePreparedTarget(t *testing.T) {
	const base = "https://example.test/api"
	for _, suffix := range []string{"", "/%2e%2e", "/%5cother", "%2Fresponses"} {
		req, err := http.NewRequest("POST", base+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		if provider.Validate(req, base) == nil {
			t.Errorf("accepted %s", suffix)
		}
	}
}

func TestExactChatTargetScope(t *testing.T) {
	const base = "https://example.test/beta/chat/completions"
	for _, tc := range []struct{ kind, op, method, target string }{
		{"general", "responses", "POST", base},
		{"other", "chat_completion", "POST", base},
		{"general", "chat_completion", "POST", base + "/v1/chat/completions"},
		{"general", "chat_completion", "POST", "https://example.test/chat/completions"},
		{"general", "chat_completion", "POST", "https://example.test/beta%2Fchat/completions"},
		{"general", "chat_completion", "GET", "wss://example.test/beta/chat/completions"},
	} {
		req, err := http.NewRequest(tc.method, tc.target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if provider.ValidatePrepared(req, base, tc.kind, tc.op) == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}
