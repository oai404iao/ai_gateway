package codex_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/continuation"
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

func TestBridgeTurnMetadata(t *testing.T) {
	prepare := func(header, nested, options string) (*provider.PreparedTurn, continuation.Effective) {
		t.Helper()
		in := provider.Input{
			Client:     clientinfo.Client{Kind: clientinfo.Codex},
			ID:         "22222222-2222-4222-8222-222222222222",
			Credential: provider.Credential{ID: "11111111-1111-4111-8111-111111111111", Kind: "oauth", Token: "test", Data: codex.CredentialData{}},
			Base:       "https://example.test/api/",
			Operation:  "responses",
			Headers:    http.Header{"Session-Id": {"session"}, "X-Codex-Turn-Metadata": {header}},
			Body:       fmt.Appendf(nil, `{"model":"wire","stream":true,"input":[],"client_metadata":{"x-codex-turn-metadata":%q}%s}`, nested, options),
		}
		turn, err := (codex.Provider{}).PrepareTurn(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { turn.HTTP.Body.Close() })
		full, reason := continuation.Parse(turn.Body, continuation.Strict)
		if reason != "" {
			t.Fatal(reason)
		}
		return turn, full
	}
	const first = `{"turn_id":"one","root_turn_id":"one","turn_started_at_unix_ms":1700000000123}`
	const next = `{"turn_id":"two","root_turn_id":"two","turn_started_at_unix_ms":1700000000456}`
	base, initial := prepare(first, first, "")
	turn, full := prepare(next, next, `,"stream_options":{"reasoning_summary_delivery":"sequential_cutoff","include_obfuscation":false}`)
	if base.Stable != turn.Stable {
		t.Error("per-request fields split the connection pool")
	}
	if initial.Shape != full.Shape {
		t.Error("per-request fields changed the context")
	}
	frame, err := turn.Create("parent", []byte(`[{"role":"user","content":"next"}]`))
	if err != nil {
		t.Fatal(err)
	}
	var create struct {
		Meta    map[string]string `json:"client_metadata"`
		Options map[string]any    `json:"stream_options"`
	}
	var meta struct {
		Started int64 `json:"turn_started_at_unix_ms"`
	}
	if json.Unmarshal(frame, &create) != nil || json.Unmarshal([]byte(create.Meta["x-codex-turn-metadata"]), &meta) != nil ||
		meta.Started != 1700000000456 || create.Options["reasoning_summary_delivery"] != "sequential_cutoff" || create.Options["include_obfuscation"] != false {
		t.Fatal(string(frame))
	}
	conflict, _ := prepare(first, `{"turn_id":"one","root_turn_id":"one","turn_started_at_unix_ms":1700000000456}`, "")
	if _, err := conflict.Create("parent", []byte(`[]`)); err == nil {
		t.Error("accepted contradictory header and body timestamps")
	}
	for _, changed := range []string{
		`{"turn_id":"two","root_turn_id":"one"}`, `{"turn_id":"two","root_turn_id":"two","parent_turn_id":"one"}`,
		`{"parent_turn_id":"fork"}`, `{"context_window_id":"window"}`, `{"subagent_kind":"review"}`,
		`{"turn_started_at_unix_ms":"unexpected"}`, `{"unknown":42}`,
	} {
		other, body := prepare(changed, changed, "")
		if base.Stable == other.Stable || initial.Shape == body.Shape {
			t.Errorf("ignored %s", changed)
		}
	}
	for _, changed := range []string{
		`"stream_options":{"unknown":true}`, `"stream_options":{"reasoning_summary_delivery":"unknown"}`,
		`"stream_options":{"include_obfuscation":"false"}`, `"instructions":"different"`,
		`"reasoning":{"effort":"high"}`, `"tools":[{"type":"web_search"}]`,
	} {
		_, body := prepare(first, first, ","+changed)
		if initial.Shape == body.Shape {
			t.Errorf("ignored %s", changed)
		}
	}
}
