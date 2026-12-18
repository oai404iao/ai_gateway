package policy

import (
	"net/http"
	"strings"
	"testing"
)

func TestPolicy(t *testing.T) {
	h := http.Header{"Openai-Service-Tier": {"fast"}, "Authorization": {"Bearer client"}, "Connection": {"X-Request-ID"}, "X-Request-Id": {"secret"}}
	r, e := Parse("responses", []byte(`{"model":"m","service_tier":null,"bogus":1,"input":9007199254740993}`), h)
	if e != nil || r.Tier != "fast" {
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
		r, e := Parse(op, []byte(b), nil)
		if e != nil || string(r.Body) != b || !r.Stream || r.Tier != "fast" {
			t.Fatal(op, r, e)
		}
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
