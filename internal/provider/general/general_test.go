package general

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func TestEndpointRequiresCompletePathSegments(t *testing.T) {
	const chat = "/v1/chat/completions"
	for _, tc := range []struct{ base, op, path, want string }{
		{"https://example.test/chat/completions", "chat_completion", chat, "/chat/completions"},
		{"https://example.test/beta", "chat_completion", chat, "/beta" + chat},
		{"https://example.test/notchat/completions", "chat_completion", chat, "/notchat/completions" + chat},
		{"https://chat/completions", "chat_completion", chat, "/completions" + chat},
		{"https://example.test/beta%2Fchat/completions", "chat_completion", chat, "/beta%2Fchat/completions" + chat},
		{"https://example.test/chat/completions", "responses", "/v1/responses", "/chat/completions/v1/responses"},
		{"https://example.test/responses/", "responses", "/v1/responses", "/responses"},
		{"https://example.test/v1/responses", "responses", "/v1/responses", "/v1/responses"},
		{"https://example.test/beta%2Fresponses", "responses", "/v1/responses", "/beta%2Fresponses/v1/responses"},
		{"https://example.test/responses", "responses-ws", "/v1/responses", "/responses/v1/responses"},
	} {
		in := provider.Input{Base: tc.base, Operation: tc.op, Path: tc.path}
		req, err := (Provider{}).Prepare(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		req.Body.Close()
		if err := provider.ValidatePrepared(req, tc.base, "general", tc.op); err != nil {
			t.Errorf("%s %s: %v", tc.op, req.URL, err)
		}
		if got := req.URL.EscapedPath(); got != tc.want {
			t.Errorf("%s %s: path %s, want %s", tc.op, tc.base, got, tc.want)
		}
	}
}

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

type modelSender func(*http.Request) (*http.Response, error)

func (s modelSender) RoundTrip(r *http.Request) (*http.Response, error) { return s(r) }

func TestModelsKeepFormatSpecificHeadersAndPaging(t *testing.T) {
	for _, format := range []string{"", "open_ai_images", "open_ai_responses", "open_ai_chat_completions", "anthropic_messages"} {
		a := provider.Account{Base: "https://example.test", Format: format, Credential: provider.Credential{Kind: "bearer", Token: "configured"}}
		version := ""
		if format == "anthropic_messages" {
			version = "2026-10-21"
			a.Headers = http.Header{"Anthropic-Version": {version}}
		}
		send := modelSender(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != a.Base+"/v1/models" || r.Header.Get("Anthropic-Version") != version || r.Header.Get("Authorization") != "Bearer configured" {
				t.Fatalf("%s: unexpected request %s", format, r.URL)
			}
			body := `{"data":[{"id":" m "},{"id":"m"}],"has_more":true,"last_id":"m"}`
			if format == "anthropic_messages" {
				body = `{"data":[{"id":"m"}],"has_more":false,"last_id":"m"}`
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		if got, err := (Provider{}).Models(t.Context(), send, a); err != nil || !slices.Equal(got, []string{"m"}) {
			t.Fatalf("%s: got %v, %v", format, got, err)
		}
	}
}

func TestModelsRejectIncompleteCatalog(t *testing.T) {
	const more = `{"models":[{"name":"models/one"}],"nextPageToken":"next"}`
	for _, tc := range []struct {
		name, format string
		pages        []string
	}{
		{"wrong envelope", "gemini_generate_content", []string{`{"data":[{"id":"one"}]}`}},
		{"missing resource", "gemini_generate_content", []string{`{"models":[null]}`}},
		{"invalid resource", "gemini_generate_content", []string{`{"models":[{"name":"models/one?alt=json"}]}`}},
		{"duplicate cursor", "gemini_generate_content", []string{more, more}},
		{"invalid second page", "gemini_generate_content", []string{more, `{}`}},
		{"aggregate size", "gemini_generate_content", []string{more, strings.Repeat(" ", (2<<20)-20) + `{"models":[]}`}},
		{"missing cursor", "anthropic_messages", []string{`{"data":[{"id":"one"}],"has_more":true}`}},
		{"too many rows", "open_ai_responses", []string{`{"data":[` + strings.Repeat(`{"id":"m"},`, 10000) + `{"id":"m"}]}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			send := modelSender(func(*http.Request) (*http.Response, error) {
				if requests >= len(tc.pages) {
					t.Fatal("unexpected extra request")
				}
				body := tc.pages[requests]
				requests++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			a := provider.Account{Base: "https://example.test", Format: tc.format}
			got, err := (Provider{}).Models(t.Context(), send, a)
			if got != nil || err != provider.ErrUnavailable || requests != len(tc.pages) {
				t.Fatalf("got %v, %v after %d requests", got, err, requests)
			}
		})
	}
}
