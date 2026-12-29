package general

import (
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func TestWebSocketUsageRequiresTerminalCounters(t *testing.T) {
	o := Provider{}.Observer("responses-ws", true)
	o.WebSocket([]byte(`{"type":"response.created","response":{"id":"r","model":"early","usage":{"input_tokens":999,"output_tokens":1}}}`))
	f := o.WebSocket([]byte(`{"type":"response.completed","response":{"id":"r"}}`))
	if f.Terminal != "completed" || f.Model != "early" || f.Usage != nil {
		t.Fatalf("unexpected completion: %+v", f)
	}
}

func TestCredentialOwnsAuthHeaders(t *testing.T) {
	in := provider.Input{
		Base: "https://example.test", Path: "/v1/responses",
		Headers:    http.Header{"Authorization": {"client"}, "authorization": {"client"}, "x-custom": {"old"}, "X-Allowed": {"yes"}},
		Credential: provider.Credential{Kind: "header", Header: "X-Custom", Token: "configured"},
	}
	req, err := (Provider{}).Prepare(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	if req.Header["authorization"] != nil || req.Header["Authorization"] != nil || req.Header["x-custom"] != nil ||
		len(req.Header.Values("X-Custom")) != 1 || req.Header.Get("X-Custom") != "configured" || req.Header.Get("X-Allowed") != "yes" {
		t.Fatal("unexpected credential headers")
	}
	in.Credential.Header = "OpenAI-Service-Tier"
	if _, err = (Provider{}).Prepare(t.Context(), in); err != provider.ErrInvalid {
		t.Fatal(err)
	}
}
