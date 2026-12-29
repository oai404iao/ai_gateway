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
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func twoModels(s *routing.Snapshot, op string) {
	r := s.Routes[[2]string{op, "client-model"}]
	c := r.Candidates[0]
	c.Auth = "bearer"
	c.Provider = "general"
	c.Model = "one"
	c.Strategy = "weighted_round_robin"
	b := *c
	b.Model = "two"
	r.Candidates = append(r.Candidates, &b)
}

func TestResumeSameChannelDifferentModels(t *testing.T) {
	t.Parallel()
	testResumeConflict(t, "a", func(s *routing.Snapshot) { twoModels(s, "responses-ws") })
}

func TestResumeAcrossProviders(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "original"} {
		t.Run("initial-key="+key, func(t *testing.T) {
			testResumeConflict(t, key, func(s *routing.Snapshot) {
				r := s.Routes[[2]string{"responses-ws", "client-model"}]
				codex := r.Candidates[0]
				codex.Model, codex.Strategy = "one", "weighted_round_robin"
				general := *codex
				general.ID, general.Model, general.Provider, general.Auth = "other", "two", "general", "bearer"
				r.Candidates = append(r.Candidates, &general)
			})
		})
	}
}

func testResumeConflict(t *testing.T, firstKey string, setup func(*routing.Snapshot)) {
	t.Helper()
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
	_, endpoint := relayFixture(t, ctx, server.URL, func(s *routing.Snapshot) {
		setup(s)
		p, err := affinity.Parse([]byte(`{"enabled":true,"max_entries":100,"default_ttl_seconds":60,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"json_pointer","pointer":"/prompt_cache_key"}]}]}`))
		check(t, err)
		s.Settings.Affinity = p
	})
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	defer c.CloseNow()
	for _, tc := range []struct{ session, previous, model, id string }{
		{firstKey, "", "one", "resp1"},
		{"b", "", "two", "resp2"},
		{"b", "resp2", "two", "resp2"},
		{"b", "resp1", "one", "resp1"},
		{"b", "", "two", "resp2"},
	} {
		msg := fmt.Sprintf(`{"type":"response.create","model":"client-model","prompt_cache_key":%q,"previous_response_id":%q}`, tc.session, tc.previous)
		check(t, c.Write(ctx, websocket.MessageText, []byte(msg)))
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
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("bad request")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 3:
			panic(http.ErrAbortHandler)
		case 4:
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"model":%q,"error":{"code":"unsupported_parameter"}}`, req.Model)
			return
		case 5:
			w.WriteHeader(503)
		}
		fmt.Fprintf(w, `{"model":%q,"usage":{"input_tokens":1,"output_tokens":1}}`, req.Model)
	}))
	defer server.Close()
	s, endpoint := relayFixture(t, t.Context(), server.URL, func(s *routing.Snapshot) {
		twoModels(s, "responses")
		p, err := affinity.Parse([]byte(`{"enabled":true,"max_entries":100,"default_ttl_seconds":60,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"request_header","name":"session_id"}]}]}`))
		check(t, err)
		s.Settings.Affinity = p
	})
	for _, tc := range []struct {
		session, model  string
		status, entries int
	}{{"", "one", 200, 0}, {"a", "two", 200, 1}, {"a", "", 502, 1}, {"a", "two", 400, 1}, {"a", "two", 503, 0}, {"a", "one", 200, 1}, {"a", "one", 200, 1}} {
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
		if res.StatusCode != tc.status || tc.model != "" && !strings.Contains(string(data), `"model":"`+tc.model+`"`) || s.Load().Affinity != tc.entries {
			t.Fatalf("session %s status %d %s entries %d", tc.session, res.StatusCode, data, s.Load().Affinity)
		}
	}
}

func holdProbe(t *testing.T, svc *relay.Service, op, model string) *routing.Lease {
	t.Helper()
	snap := svc.Runtime.Current()
	route := snap.Routes[[2]string{op, "client-model"}]
	key := snap.Authenticate("local-parity-only")
	cfg := snap.Settings
	cfg.Health.Threshold, cfg.Health.Cooldown = 1, 0
	svc.State.Pick(route, key, nil, routing.Preference{}).ExecutionFailed(&cfg)
	probe := svc.State.Pick(route, key, nil, routing.Preference{})
	if probe == nil || probe.Model != model {
		t.Fatalf("failed to reserve %s", model)
	}
	t.Cleanup(probe.Release)
	return probe
}

func TestSessionPriorityRecovery(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		n := calls.Add(1)
		want := []string{"strict", "soft", "primary", "strict", "primary", "primary", "primary", "strict"}
		if int(n) > len(want) || req.Model != want[n-1] {
			t.Errorf("call %d sent to %s", n, req.Model)
		}
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 5:
			w.WriteHeader(500)
		case 7:
			w.WriteHeader(503)
		case 8:
			w.WriteHeader(400)
		}
		fmt.Fprintf(w, `{"model":%q,"usage":{"input_tokens":1,"output_tokens":1}}`, req.Model)
	}))
	defer upstream.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(upstream.URL))
	svc, endpoint := oauthRelayFixture(t, ctx, upstream.URL, providertest.Kind, `{"workspace_id":"abc"}`, false, func(s *routing.Snapshot) {
		p, err := affinity.Parse([]byte(`{"enabled":true,"max_entries":100,"default_ttl_seconds":60,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"request_header","name":"session_id"}]}]}`))
		check(t, err)
		s.Settings.Affinity = p
		s.Settings.Retry.Enabled, s.Settings.Retry.Max, s.Settings.Retry.Status = true, 1, []int{503}
		r := s.Routes[[2]string{"responses", "client-model"}]
		strict := r.Candidates[0]
		primary := *strict
		primary.ID, primary.Model, primary.Provider, primary.Auth = "primary", "primary", "general", "bearer"
		soft := primary
		soft.ID, soft.Model, soft.Priority = "soft", "soft", 2
		strict.Model, strict.Priority = "strict", 1
		r.Candidates = []*routing.Candidate{&primary, strict, &soft}
	})
	post := func(session string, status, entries int) {
		t.Helper()
		got := subscriptionPost(t, endpoint, session)
		if got != status || svc.Load().Affinity != entries {
			t.Fatalf("%s got status %d entries %d", session, got, svc.Load().Affinity)
		}
	}
	primary := holdProbe(t, svc, "responses", "primary")
	post("old", 200, 1)
	strict := holdProbe(t, svc, "responses", "strict")
	post("soft", 200, 2)
	primary.Completed()
	post("new", 200, 3)
	post("old", 503, 3)
	strict.Completed()
	post("old", 200, 3)
	post("soft", 500, 3)
	post("soft", 200, 3)
	post("soft", 400, 2)
	if calls.Load() != 8 {
		t.Fatalf("got %d upstream calls", calls.Load())
	}
}
