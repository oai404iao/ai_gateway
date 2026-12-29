package codex_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
)

func TestResponsesPreparation(t *testing.T) {
	t.Parallel()
	entry, ok := builtin.Default().Lookup("codex")
	p := entry.Provider()
	if !ok {
		t.Fatal("missing Codex provider")
	}
	in := provider.Input{
		Client: clientinfo.Client{Kind: clientinfo.Codex},
		ID:     "22222222-2222-4222-8222-222222222222", Credential: provider.Credential{ID: "11111111-1111-4111-8111-111111111111", Kind: "oauth", Token: "mock", Data: codex.CredentialData{AccountID: "account", Fedramp: true}},
		Base: "https://example.test/api/", Query: "q=%2B", Operation: "responses", Compression: "zstd",
		Headers: http.Header{"Session-Id": {"session"}, "X-Codex-Turn-Metadata": {`{"installation_id":"private","workspaces":{"private":{}}}`}, "X-Codex-Routing-Hint": {"spoof"}, "X-Forbidden": {"private"}},
		Body:    []byte(`{"model":"wire","service_tier":"priority","stream":true,"store":true,"temperature":0.1,"max_output_tokens":5,"background":false,"prompt_cache_options":{"ttl":"30m"},"extension":9007199254740993,"client_metadata":{"x-codex-installation-id":"private"}}`),
	}
	req, err := p.Prepare(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	if provider.Validate(req, in.Base) != nil || req.URL.String() != "https://example.test/api/responses?q=%2B" || req.GetBody != nil {
		t.Fatal("unexpected target or replayable request")
	}
	for k, v := range map[string]string{"Authorization": "Bearer mock", "ChatGPT-Account-ID": "account", "X-Openai-Fedramp": "true", "X-Codex-Routing-Hint": "model=wire;tier=priority", "Content-Encoding": "zstd", "X-Forbidden": "", "Accept": "text/event-stream", "Thread-Id": "session"} {
		if req.Header.Get(k) != v {
			t.Errorf("wrong %s", k)
		}
	}
	const install = "d3c8659c-e5a3-42ed-aa68-abd014393d91"
	turn := req.Header.Get("X-Codex-Turn-Metadata")
	if !strings.Contains(turn, install) || strings.Contains(turn, "private") || !strings.Contains(turn, "/workspace") {
		t.Fatal(turn)
	}
	src, closeDecoder, err := provider.DecodeResponse(req.Body, req.Header)
	defer closeDecoder()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err = json.NewDecoder(src).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if string(m["store"]) != "false" || m["temperature"] != nil || m["max_output_tokens"] != nil || m["background"] != nil || string(m["extension"]) != "9007199254740993" || string(m["prompt_cache_options"]) != `{"ttl":"30m"}` || string(m["prompt_cache_key"]) != `"session"` || !strings.Contains(string(m["client_metadata"]), install) {
		t.Fatal("wrong body policy")
	}
	req.URL.Host = "other.test"
	if provider.Validate(req, in.Base) == nil {
		t.Fatal("accepted out-of-scope host")
	}
	in.Operation = "web_search"
	in.Body = []byte(`{"model":"wire","max_output_tokens":2}`)
	search, err := p.Prepare(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer search.Body.Close()
	b, err := io.ReadAll(search.Body)
	if err != nil || string(b) != string(in.Body) || search.URL.Path != "/api/alpha/search" || search.Header.Get("Content-Encoding") != "" {
		t.Fatal("unexpected search adaptation")
	}
}

func TestCodexStreamAccounting(t *testing.T) {
	t.Parallel()
	o := codex.Provider{}.Observer("responses", true)
	o.Push([]byte("event: response.completed\ndata: {}\n\ndata: [DONE]\n\n"))
	o.Push([]byte(`data: {"type":"response.created","response":{"service_tier":"priority","model":"early","usage":{"input_tokens":999,"output_tokens":10}}}` + "\n\n"))
	o.Push([]byte(`data: {"type":"error","error":{"code":"notice"}}` + "\n\n"))
	if f := o.Snapshot(); f.Terminal != "" || f.Usage != nil || f.Model != "early" {
		t.Fatalf("premature billing: %+v", f)
	}
	o.Push([]byte(`data: {"response":{"id":"r","end_turn":true,"usage":{"other":"`))
	padding := make([]byte, 64<<10)
	for i := range padding {
		padding[i] = 'x'
	}
	for range 129 {
		o.Push(padding)
	}
	o.Push([]byte(`","input_tokens":6,"output_tokens":2,"total_tokens":8,"input_tokens_details":{"cached_tokens":4},"output_tokens_details":{"reasoning_tokens":1}}},"type":"response.completed"}` + "\n\n"))
	f := o.Finish()
	if f.Terminal != "completed" || f.ServiceTier != "priority" || f.Usage == nil || f.Usage.InputTokens != 6 || f.Usage.CachedInputTokens != 4 || f.Usage.ReasoningTokens != 1 {
		t.Fatalf("oversized completion: %+v %+v", f, f.Usage)
	}
	o = codex.Provider{}.Observer("responses", true)
	o.Push([]byte(`data: {"type":"error","error":{"code":"insufficient_quota","message":"No quota"}}` + "\n\n"))
	if f = o.Finish(); f.Terminal != "failed" || f.ErrorCode != "insufficient_quota" || !strings.HasPrefix(f.ErrorSummary, "No quota") {
		t.Fatalf("quota failure: %+v", f)
	}
}

func TestLargeCompletionMetadata(t *testing.T) {
	t.Parallel()
	padding := strings.Repeat("x", 8<<20)
	for _, tc := range []struct {
		amount, state string
	}{{`0.1`, "final"}, {`"0.1"`, "final"}} {
		o := codex.Provider{}.Observer("responses", true)
		o.Push([]byte(`data: {"type":"response.completed","response":{"id":"r","output":"` + padding))
		o.Push([]byte(`","usage_metadata":{"other":"` + padding[:4096] + `","amount":` + tc.amount + `},"usage":{"input_tokens":50,"output_tokens":10}}}` + "\n\n"))
		f := o.Finish()
		if f.Terminal != "completed" || f.Usage == nil || f.UsageState != tc.state {
			t.Fatalf("amount=%s: %+v", tc.amount, f)
		}
	}
}

func TestCompletionPricingEvidence(t *testing.T) {
	t.Parallel()
	const conflict = `data: {"type":"response.created","response":{"usage":{"service_tier":"priority"}},"message":{"usage":{"service_tier":"default"}}}` + "\n\n"
	const invalid = `data: {"type":"response.in_progress","service_tier":42}` + "\n\n"
	const end = `data: {"type":"response.completed","response":{"id":"r","usage":{"input_tokens":4,"output_tokens":1}}`
	long := `,"service_tier":"` + strings.Repeat("x", 3700) + `"`
	for _, tc := range []struct{ name, first, extra, state string }{
		{"unresolved conflict", conflict, "", "partial"},
		{"unresolved invalid", invalid, `,"service_tier":"auto"`, "partial"},
		{"explicit override", conflict, `,"service_tier":"default"`, "final"},
		{"non ASCII", "", `,"service_tier":"PR\u0130ORITY"`, "partial"},
		{"overlong", "", long, "partial"},
		{"projected overlong", "", long + `,"padding":"` + strings.Repeat("z", 8<<20) + `"`, "partial"},
		{"reasoning detail", "", `,"message":{"usage":{"input_tokens":4,"output_tokens":1,"output_tokens_details":{"reasoning_tokens":1}}}`, "final"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := codex.Provider{}.Observer("responses", true)
			o.Push([]byte(tc.first + end + tc.extra + "}\n\n"))
			f := o.Finish()
			if f.Terminal != "completed" || f.UsageState != tc.state || f.Usage == nil || f.Usage.InputTokens != 4 || f.Usage.OutputTokens != 1 {
				t.Fatal(f)
			}
		})
	}
}
