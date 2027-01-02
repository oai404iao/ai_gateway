package codex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/provider"
)

func (Provider) PrepareTurn(ctx context.Context, in provider.Input) (*provider.PreparedTurn, error) {
	if in.Operation != "responses" {
		return nil, provider.ErrInvalid
	}
	turn := new(provider.PreparedTurn)
	req, err := prepare(ctx, in, turn)
	if err != nil {
		return nil, err
	}
	turn.HTTP = req
	meta := parseTurn(req.Header.Get(turnHeader))
	continuation.StripPerTurnFields(meta)
	stable, _ := json.Marshal([]any{meta, req.Header.Get("X-OpenAI-Internal-Codex-Responses-Lite")})
	turn.Stable = sha256.Sum256(stable)
	return turn, nil
}

var createHeaders = map[string]string{
	"X-Codex-Turn-State":                     "x-codex-turn-state",
	"X-OpenAI-Internal-Codex-Responses-Lite": provider.ResponsesLiteKey,
	"Traceparent":                            "ws_request_header_traceparent",
	"Tracestate":                             "ws_request_header_tracestate",
}

func upgrade(ctx context.Context, req *http.Request, base string, m map[string]any) (*http.Request, error) {
	h := req.Header.Clone()
	if h.Get("Baggage") != "" || h.Get("X-Client-Request-Id") != h.Get("Thread-Id") ||
		m["previous_response_id"] != nil || m["conversation"] != nil || m["type"] != nil || m["background"] != nil {
		return nil, provider.ErrInvalid
	}
	for _, name := range []string{"Accept", "Accept-Encoding", "Content-Type", "Content-Encoding", "Content-Length", turnHeader} {
		h.Del(name)
	}
	for name := range createHeaders {
		h.Del(name)
	}
	h.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
	u := *req.URL
	u.Scheme = "ws" + strings.TrimPrefix(u.Scheme, "http")
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	r.Header = h
	return r, provider.Validate(r, base)
}

func create(h http.Header, body map[string]any, parent string, suffix []byte) ([]byte, error) {
	if len(suffix) == 0 {
		return nil, provider.ErrInvalid
	}
	m := maps.Clone(body)
	client := maps.Clone(m["client_metadata"].(map[string]any))
	nested := parseTurn(text(client, turnHeader))
	for k, v := range parseTurn(h.Get(turnHeader)) {
		if old, ok := nested[k]; ok && !reflect.DeepEqual(old, v) {
			return nil, provider.ErrInvalid
		}
		nested[k] = v
	}
	client[turnHeader] = turnJSON(nested)
	for name, key := range createHeaders {
		if value := h.Get(name); value != "" {
			if old, ok := client[key]; ok && old != value {
				return nil, provider.ErrInvalid
			}
			client[key] = value
		}
	}
	m["client_metadata"] = client
	m["input"] = json.RawMessage(suffix)
	m["type"] = "response.create"
	if parent != "" {
		m["previous_response_id"] = parent
	}
	return json.Marshal(m)
}
