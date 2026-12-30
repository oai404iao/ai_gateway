package general

import (
	"encoding/json"
	"net/http"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

func (Provider) FilterHeaders(in provider.Input, _ *transform.Plan) error {
	if !in.FilterClientMetadata {
		return nil
	}
	h := in.Headers
	for name := range h {
		switch name {
		case "Idempotency-Key", http.CanonicalHeaderKey("OpenAI-Beta"), http.CanonicalHeaderKey("X-OpenAI-Internal-Codex-Responses-Lite"), http.CanonicalHeaderKey("Anthropic-Version"), http.CanonicalHeaderKey("Anthropic-Beta"), http.CanonicalHeaderKey("Anthropic-Workspace-Id"), http.CanonicalHeaderKey("Api-Revision"):
		default:
			delete(h, name)
		}
	}
	provider.FilterResponsesHeaders(h, in.Operation)
	if in.TierFromHeader != "" {
		h.Set("OpenAI-Service-Tier", in.TierFromHeader)
	}
	if in.Operation != "responses-ws" {
		accept := "application/json"
		if in.Stream {
			accept = "text/event-stream"
		}
		h.Set("Accept", accept)
	}
	return nil
}

func (Provider) FilterJSON(in provider.Input) ([]byte, error) {
	if !in.FilterClientMetadata || in.Operation == "web_search" {
		return in.Body, nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(in.Body, &fields) != nil || fields == nil {
		return nil, provider.ErrInvalid
	}
	metadata := fields["client_metadata"]
	before := len(fields)
	delete(fields, "user")
	delete(fields, "metadata")
	delete(fields, "prompt_cache_key")
	delete(fields, "client_metadata")
	if len(fields) == before {
		return in.Body, nil
	}
	if in.Operation == "responses-ws" && metadata != nil {
		var cm map[string]json.RawMessage
		var flag string
		if json.Unmarshal(metadata, &cm) == nil && json.Unmarshal(cm[provider.ResponsesLiteKey], &flag) == nil && provider.IsResponsesLite(flag) {
			fields["client_metadata"] = json.RawMessage(`{"` + provider.ResponsesLiteKey + `":"true"}`)
		}
	}
	return json.Marshal(fields)
}
