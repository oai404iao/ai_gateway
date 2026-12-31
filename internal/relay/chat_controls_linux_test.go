package relay_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func postControlRequest(h http.Handler, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer local-parity-only")
	r.Header.Set("Content-Type", "application/json")
	if path == "/v1/messages" {
		r.Header.Set("Anthropic-Version", "2023-06-01")
	}
	return inputPost(h, r)
}

func TestChatInboundConstraints(t *testing.T) {
	for _, tc := range []struct{ source, path, body string }{
		{"anthropic_messages", "/v1/messages", `{"model":"client-model","messages":[{"role":"user","content":"hi"}],"max_tokens":64,"thinking":{"type":"adaptive"},"safety_check":{"level":"high"}}`},
		{"responses", "/v1/responses", `{"model":"client-model","input":"hi","reasoning":{"effort":"low","summary":null},"title":{"enabled":true}}`},
	} {
		t.Run(tc.source, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
			defer upstream.Close()
			s := protocolFixtureService(t, t.Context(), upstream.URL, "chat_completion")
			defer s.Close()
			publishChange(t, s, strings.NewReplacer("'chat_completion'", "'"+tc.source+"'", "'responses'", "'chat_completion'").Replace(chatToResponses))
			w := postControlRequest(s.Handler(), tc.path, tc.body)
			check(t, s.Drain(t.Context()))
			if w.Code != 400 || !strings.Contains(w.Body.String(), "unsupported_conversion") || calls.Load() != 0 {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, calls.Load(), w.Body.String())
			}
		})
	}
}

func TestNativeHTTPTitleAndSafety(t *testing.T) {
	for _, tc := range []struct{ op, path, body string }{
		{"anthropic_messages", "/v1/messages", `"messages":[{"role":"user","content":"hi"}],"max_tokens":64`},
		{"responses", "/v1/responses", `"input":"hi"`},
	} {
		t.Run(tc.op, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var got struct {
					Safety struct{ Level string } `json:"safety_check"`
					Title  struct{ Enabled bool }
				}
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got.Safety.Level != "high" || !got.Title.Enabled {
					t.Errorf("body=%+v error=%v", got, err)
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"reply","usage":{"input_tokens":2,"output_tokens":1}}`)
			}))
			defer upstream.Close()
			s := protocolFixtureService(t, t.Context(), upstream.URL, tc.op)
			defer s.Close()
			w := postControlRequest(s.Handler(), tc.path, `{"model":"client-model","safety_check":{"level":"high"},"title":{"enabled":true},`+tc.body+`}`)
			check(t, s.Drain(t.Context()))
			if w.Code != 200 {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}
