package policy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
)

func TestPolicy(t *testing.T) {
	h := http.Header{"Openai-Service-Tier": {"fast"}, "Authorization": {"Bearer client"}, "Connection": {"X-Request-ID"}, "X-Request-Id": {"secret"}}
	r, e := Parse("responses", []byte(`{"model":"m","service_tier":null,"bogus":1,"input":9007199254740993}`), h)
	if e != nil || r.Tier != "fast" || r.TierFromHeader != "fast" {
		t.Fatal(r, e)
	}
	b, e := r.ForModel("x")
	if e != nil || strings.Contains(string(b), "bogus") || !strings.Contains(string(b), "9007199254740993") {
		t.Fatal(string(b))
	}
	if len(Header(h)) != 1 {
		t.Fatal(Header(h))
	}
	for _, raw := range []string{`{"model":"m","model":"x"}`, `{"model":"m","service_tier":false}`, `{"model":"m"} {}`} {
		if _, e := Parse("responses", []byte(raw), h); e == nil {
			t.Fatal(raw)
		}
	}
}
func TestUnmodifiedBody(t *testing.T) {
	for _, op := range []string{"chat_completion", "responses"} {
		b := `{"model":"m","stream":true,"service_tier":"fast"}`
		r, e := Parse(op, []byte(b), http.Header{"Openai-Service-Tier": {"other"}})
		if e != nil || string(r.Body) != b || !r.Stream || r.Tier != "fast" || r.TierFromHeader != "" {
			t.Fatal(op, r, e)
		}
	}
}

func TestNullableStream(t *testing.T) {
	const body = `{"model":"m", "stream":null, "safety_check":{"level":"high"}, "title":{"enabled":true}}`
	for op, request := range map[string]string{
		"chat_completion":    `{"model":"m", "stream":null, "safety_check":{"level":"high"}, "title":{"enabled":true}, "user_id":"demo"}`,
		"responses":          body,
		"anthropic_messages": body,
	} {
		r, err := Parse(op, []byte(request), nil)
		if err != nil || r.Stream || string(r.Body) != request {
			t.Errorf("%s stream=%t body=%s err=%v", op, r.Stream, r.Body, err)
		}
		if _, err := Parse(op, []byte(`{"model":"m","stream":"false"}`), nil); err != ErrBody {
			t.Errorf("%s accepted string stream: %v", op, err)
		}
	}
	if _, err := Parse("responses-ws", []byte(`{"model":"m","stream":null}`), nil); err != ErrBody {
		t.Fatalf("Responses WS stream:null: %v", err)
	}
}

func TestReasoningLabel(t *testing.T) {
	for _, tc := range []struct{ op, body, want string }{
		{"responses", `{"model":"m","reasoning":{"effort":" HIGH "}}`, "high"},
		{"responses-ws", `{"model":"m","reasoning":{"effort":"x.y"}}`, ""},
		{"chat_completion", `{"model":"m","reasoning_effort":"Medium"}`, "medium"},
	} {
		r, err := Parse(tc.op, []byte(tc.body), nil)
		if err != nil || r.ReasoningEffort != tc.want {
			t.Errorf("%s: %q %v", tc.op, r.ReasoningEffort, err)
		}
	}
}

func TestHTTPContinuation(t *testing.T) {
	r, err := Parse("responses", []byte(`{"model":"m","previous_response_id":"prior"}`), nil)
	if err != nil || r.Previous != "prior" {
		t.Fatal(r, err)
	}
}

func TestInboundSessionMetadata(t *testing.T) {
	h := http.Header{"Originator": {"codex_cli_rs"}, "Thread-Id": {"thread"}}
	client := clientinfo.FromHeader(h, "responses")
	b := []byte(`{"model":"m","prompt_cache_key":"cache","previous_response_id":"prior","metadata":{"session_id":"other"},"client_metadata":{"turn_id":"turn","thread_id":"child"}}`)
	r, err := ParseInbound("responses", b, Header(h), &client)
	if err != nil || client.SessionID != "" || client.Invalid || r.Previous != "prior" {
		t.Fatal(client, r.Previous, err)
	}
	b = []byte(`{"model":"m","client_metadata":{"session_id":"root"},"unknown":true}`)
	r, err = ParseInbound("responses", b, Header(h), &client)
	if err != nil || client.SessionID != "root" || strings.Contains(string(r.Body), "unknown") {
		t.Fatal(client, string(r.Body), err)
	}
	chat := clientinfo.FromHeader(h, "chat_completion")
	_, err = ParseInbound("chat_completion", b, Header(h), &chat)
	if err != nil || chat.SessionID != "" {
		t.Fatal(chat, err)
	}
}
