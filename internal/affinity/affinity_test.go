package affinity

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

const fixture = `{"enabled":true,"max_entries":100,"default_ttl_seconds":60,"rules":[
 {"name":"codex","enabled":true,"api_formats":["open_ai_responses"],"model_regex":["^gpt-.*$"],"key_sources":[{"type":"json_pointer","pointer":"/prompt_cache_key"},{"type":"request_header","name":"session_id"},{"type":"request_header","name":"thread_id"}],"value_regex":"^ok-","ttl_seconds":12},
 {"name":"fallback","enabled":true,"api_formats":["open_ai_responses","open_ai_chat_completions"],"model_regex":[],"key_sources":[{"type":"json_pointer","pointer":"/a~1b/~0/0"},{"type":"request_header","name":"x-session-id"}]}
]}`

func TestMatch(t *testing.T) {
	p, err := Parse([]byte(fixture))
	if err != nil || p.MaxEntries() != 100 {
		t.Fatal(err, p.MaxEntries())
	}
	for _, tc := range []struct {
		op, model, body, header, thread, want string
		ttl                                   int
	}{
		{"responses", "gpt-a", `{"prompt_cache_key":"  ok-body  "}`, "ok-first", "ok-next", "ok-body", 12},
		{"responses-ws", "gpt-a", `{"prompt_cache_key":null}`, " ok-first ", "ok-next", "ok-first", 12},
		{"web_search", "gpt-a", `invalid`, "reject", "ok-next", "ok-next", 12},
		{"responses", "gpt-a", `{}","extra"`, "ok-\x00", "ok-valid", "ok-valid", 12},
		{"chat_completion", "gpt-a", `{"a/b":{"~":[true]}}`, "ok-first", "ok-next", "true", 60},
		{"responses", "other", `{"a/b":{"~":[9007199254740993]}}`, "ok-first", "ok-next", "9007199254740993", 60},
		{"responses", "other", `{"a/b":{"~":[12.50]}}`, "ok-first", "ok-next", "12.5", 60},
		{"responses", "other", `{"a/b":{"~":[{}]}}`, "ok-first", "ok-next", "fallback", 60},
		{"responses", "gpt-a", `{}`, "ok-" + strings.Repeat("x", 8190), "", "fallback", 60},
		{"images_edit", "gpt-a", `{}`, "ok-first", "ok-next", "", 0},
	} {
		h := http.Header{}
		h.Set("session_id", tc.header)
		h.Set("thread_id", tc.thread)
		h.Set("X-Session-ID", "fallback")
		got, ok := p.Resolve(tc.op, tc.model, h, []byte(tc.body))
		if ok != (tc.want != "") || got.TTL != time.Duration(tc.ttl)*time.Second || ok && got.Digest != sha256.Sum256([]byte(tc.want)) {
			t.Errorf("%s %s %s: %x, %s, %t", tc.op, tc.model, tc.body, got.Digest, got.TTL, ok)
		}
	}
}

func TestDisabledAndMissing(t *testing.T) {
	if _, err := Parse([]byte(`{}`)); err == nil {
		t.Fatal("accepted missing limits")
	}
	for _, raw := range []string{fixture, strings.Replace(fixture, `"enabled":true`, `"enabled":false`, 1), strings.ReplaceAll(fixture, `"enabled":true`, `"enabled":false`)} {
		p, err := Parse([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		h := http.Header{}
		if raw != fixture {
			h.Set("session_id", "ok-match")
		}
		if _, ok := p.Resolve("responses", "gpt-a", h, nil); ok {
			t.Fatal("unexpected affinity")
		}
	}
}

func TestCacheScope(t *testing.T) {
	p, _ := Parse([]byte(fixture))
	q, _ := Parse([]byte(strings.Replace(fixture, `"ttl_seconds":12`, `"ttl_seconds":13`, 1)))
	body := []byte(`{"prompt_cache_key":"ok-same"}`)
	a, ok := p.Resolve("responses", "gpt-a", nil, body)
	b, ok2 := q.Resolve("responses", "gpt-a", nil, body)
	if !ok || !ok2 || a.CacheKey == b.CacheKey {
		t.Fatal("stale binding survived fixture change")
	}
}

func TestInvalidPolicy(t *testing.T) {
	for _, change := range [][2]string{{"session_id", "Authorization"}, {"session_id", "Cookie"}, {"session_id", "X-Private-Session"}, {"session_id", "x-stainless- bad"}, {"session_id", "connection"}, {"session_id", "content-length"}, {"codex", " FallBack "}, {"open_ai_responses", "open_ai_images"}, {"^ok-", "["}, {"/prompt_cache_key", "/bad~2"}, {`"ttl_seconds":12`, `"ttl_seconds":0`}, {`"max_entries":100`, `"max_entries":1000001`}, {`"default_ttl_seconds":60`, `"default_ttl_seconds":604801`}} {
		if _, err := Parse([]byte(strings.Replace(fixture, change[0], change[1], 1))); err == nil {
			t.Errorf("accepted %v", change)
		}
	}
}

func TestAllowedSources(t *testing.T) {
	raw, err := os.ReadFile("../../docs/reference/request-allowlists.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Headers struct {
			Allow  []string `json:"allow"`
			Ignore []string `json:"ignore"`
		} `json:"client_headers"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(contract.Headers.Allow, "x-stainless-test") {
		_, err := Parse([]byte(strings.Replace(fixture, "session_id", name, 1)))
		unsafe := name == "authorization" || name == "connection" || name == "content-length"
		if (err != nil) != unsafe {
			t.Error(name)
		}
	}
	for _, name := range contract.Headers.Ignore {
		if _, err := Parse([]byte(strings.Replace(fixture, "session_id", name, 1))); err == nil {
			t.Error(name)
		}
	}
}
