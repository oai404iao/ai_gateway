package relay_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/affinity"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func twoModels(s *routing.Snapshot, op string) {
	r := s.Routes[[2]string{op, "client-model"}]
	c := r.Candidates[0]
	c.Auth = "bearer"
	c.Connector = "general"
	c.Model = "one"
	c.Strategy = "weighted_round_robin"
	b := *c
	b.Model = "two"
	r.Candidates = append(r.Candidates, &b)
}

func TestResumeSameChannelDifferentModels(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var connections atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sock, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer sock.CloseNow()
		id := connections.Add(1)
		for {
			_, data, err := sock.Read(ctx)
			if err != nil {
				return
			}
			var req struct{ Model string }
			if json.Unmarshal(data, &req) != nil {
				t.Error("invalid upstream payload")
				return
			}
			message := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp%d","model":%q,"usage":{"input_tokens":1,"output_tokens":1}}}`, id, req.Model)
			if err := sock.Write(ctx, websocket.MessageText, []byte(message)); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	defer server.Close()
	_, endpoint := relayFixture(t, ctx, "", server.URL, func(s *routing.Snapshot) { twoModels(s, "responses-ws") })
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	defer c.CloseNow()
	for _, tc := range []struct{ previous, model, id string }{{"", "one", "resp1"}, {"", "two", "resp2"}, {"resp2", "two", "resp2"}, {"resp1", "one", "resp1"}} {
		msg := `{"type":"response.create","model":"client-model"`
		if tc.previous != "" {
			msg += `,"previous_response_id":"` + tc.previous + `"`
		}
		check(t, c.Write(ctx, websocket.MessageText, []byte(msg+`}`)))
		_, data, err := c.Read(ctx)
		check(t, err)
		var result struct{ Response struct{ ID, Model string } }
		check(t, json.Unmarshal(data, &result))
		if result.Response.ID != tc.id || result.Response.Model != tc.model {
			t.Fatalf("previous %s expected %s on %s, got %s", tc.previous, tc.model, tc.id, data)
		}
	}
	if connections.Load() != 2 {
		t.Fatal("continuation dialled a new upstream")
	}
}

func TestAffinityUsesModelAndForgetsFailedHit(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("bad request")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 3 {
			w.WriteHeader(503)
		}
		fmt.Fprintf(w, `{"model":%q,"usage":{"input_tokens":1,"output_tokens":1}}`, req.Model)
	}))
	defer server.Close()
	s, endpoint := relayFixture(t, t.Context(), "", server.URL, func(s *routing.Snapshot) {
		twoModels(s, "responses")
		p, err := affinity.Parse([]byte(`{"enabled":true,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"request_header","name":"session_id"}]}]}`))
		check(t, err)
		s.Settings.Affinity = p
	})
	for _, tc := range []struct {
		session, model  string
		status, entries int
	}{{"", "one", 200, 0}, {"a", "two", 200, 1}, {"a", "two", 503, 0}, {"a", "one", 200, 1}, {"a", "one", 200, 1}} {
		req, err := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(`{"model":"client-model","input":"hello"}`))
		check(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer local-parity-only")
		req.Header.Set("session_id", tc.session)
		res, err := http.DefaultClient.Do(req)
		check(t, err)
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		check(t, err)
		if res.StatusCode != tc.status || !strings.Contains(string(data), `"model":"`+tc.model+`"`) || s.Load().Affinity != tc.entries {
			t.Fatalf("session %s status %d %s entries %d", tc.session, res.StatusCode, data, s.Load().Affinity)
		}
	}
}
