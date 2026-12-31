package relay_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatExplicitEndpoint(t *testing.T) {
	const input = `{"model":"client-model","messages":[{"role":"user","content":"Continue"},{"role":"assistant","content":"Hello","prefix":true}],"tools":[{"type":"function","function":{"name":"lookup","strict":true,"parameters":{"type":"object","properties":{},"required":[],"additionalProperties":false}}}]}`
	const reply = `{"model":"wire-model","choices":[{"index":0,"message":{"role":"assistant","content":" world"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":1}}`
	type payload struct {
		Messages []struct{ Prefix bool }
		Tools    []struct{ Function struct{ Strict bool } }
	}
	const query = "?tag=a%2Bb&tag=c"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body payload
		err := json.NewDecoder(r.Body).Decode(&body)
		if err != nil || len(body.Messages) != 2 || !body.Messages[1].Prefix || len(body.Tools) != 1 || !body.Tools[0].Function.Strict {
			t.Errorf("unexpected chat payload: %+v, err=%v", body, err)
		}
		if r.Method != "POST" || r.RequestURI != "/beta/chat/completions"+query || r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Errorf("unexpected authenticated upstream request: %s %s", r.Method, r.RequestURI)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, reply)
	}))
	defer mock.Close()
	s := protocolFixtureService(t, t.Context(), mock.URL+"/beta/chat/completions/", "chat_completion")
	defer s.Close()
	req := httptest.NewRequest("POST", "/v1/chat/completions"+query, strings.NewReader(input))
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	check(t, s.Drain(t.Context()))
	if w.Code != 200 || w.Body.String() != reply {
		t.Fatalf("code=%d body=%s", w.Code, w.Body)
	}
}
