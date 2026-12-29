package general

import (
	"errors"
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func TestResponsesNegotiation(t *testing.T) {
	const beta = "responses_websockets=2026-02-06"
	const lite = "X-OpenAI-Internal-Codex-Responses-Lite"
	h := make(http.Header)
	h.Add("OpenAI-Beta", "private, "+beta)
	h.Add("OpenAI-Beta", beta)
	h.Set(lite, "TRUE")
	h.Set("X-Future-Allowed", "private")
	in := provider.Input{Operation: "responses-ws", FilterClientMetadata: true, Headers: h}
	p := Provider{}
	if err := p.FilterHeaders(in, nil); err != nil || len(h) != 2 || len(h.Values("OpenAI-Beta")) != 1 || h.Get("OpenAI-Beta") != beta || h.Get(lite) != "true" {
		t.Fatal(h, err)
	}
	h.Set(lite, "true,private")
	in.Operation = "responses"
	if err := p.FilterHeaders(in, nil); err != nil || len(h) != 1 || h.Get("Accept") != "application/json" {
		t.Fatal(h, err)
	}
	in.Body = []byte(`{"metadata":"private"`)
	if _, err := p.FilterJSON(in); !errors.Is(err, provider.ErrInvalid) {
		t.Fatal(err)
	}
}
