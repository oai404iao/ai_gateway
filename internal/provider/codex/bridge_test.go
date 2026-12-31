package codex_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
)

func TestPreparedBridge(t *testing.T) {
	in := provider.Input{Client: clientinfo.Client{Kind: clientinfo.Codex}, ID: "22222222-2222-4222-8222-222222222222", Credential: provider.Credential{ID: "11111111-1111-4111-8111-111111111111", Kind: "oauth", Token: "test", Data: codex.CredentialData{AccountID: "account"}}, Base: "https://example.test/api/", Query: "q=%2B", Operation: "responses", Compression: "zstd",
		Headers: http.Header{"Session-Id": {"session"}, "Traceparent": {"trace"}, "X-Codex-Turn-State": {"state"}, "X-Openai-Internal-Codex-Responses-Lite": {"true"}, "X-Codex-Turn-Metadata": {`{"turn_id":"mapped","request_kind":"normal"}`}},
		Body:    []byte(`{"model":"wire","input":[{"role":"user","content":"hello"}],"stream":true,"store":true,"temperature":0.1}`)}
	turn, err := (codex.Provider{}).PrepareTurn(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer turn.HTTP.Body.Close()
	turn.HTTP.Header.Set("X-Injected", "stable")
	req, err := turn.Upgrade(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != "wss://example.test/api/responses?q=%2B" || req.Method != "GET" || req.Header.Get("X-Injected") != "stable" || req.Header.Get("OpenAI-Beta") != "responses_websockets=2026-02-06" || req.Header.Get("ChatGPT-Account-Id") != "account" || req.Header.Get("Content-Encoding") != "" || req.Header.Get("Traceparent") != "" || req.Header.Get("Accept") != "" || turn.HTTP.Header.Get("Content-Encoding") != "zstd" {
		t.Fatal("incorrect upgrade")
	}
	frame, err := turn.Create("r1", []byte(`[{"role":"user","content":"next"}]`))
	if err != nil {
		t.Fatal(err)
	}
	var create struct {
		Type          string
		Parent        string `json:"previous_response_id"`
		Input         json.RawMessage
		Stream, Store bool
		Meta          map[string]string `json:"client_metadata"`
	}
	if json.Unmarshal(frame, &create) != nil || create.Type != "response.create" || create.Parent != "r1" || string(create.Input) != `[{"role":"user","content":"next"}]` || !create.Stream || create.Store || create.Meta["turn_id"] != "mapped" || create.Meta["ws_request_header_traceparent"] != "trace" || create.Meta[provider.ResponsesLiteKey] != "true" || create.Meta["x-codex-turn-state"] != "state" {
		t.Fatal(string(frame))
	}
}
