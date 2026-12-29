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
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func subscriptionPost(t *testing.T, endpoint, session string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(`{"model":"client-model","input":"hello"}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("session_id", session)
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	_, err = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	check(t, err)
	return res.StatusCode
}

func TestSubscriptionRoute(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Workspace-ID") != "abc" || r.Header.Get("Authorization") != "Bearer mock-access" {
			t.Error("missing private credential data")
		}
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) > 1 {
			w.WriteHeader(503)
			io.WriteString(w, `{"error":{"code":"busy"}}`)
			return
		}
		io.WriteString(w, `{"model":"wire-model","usage":{"input_tokens":1,"output_tokens":2}}`)
	}))
	defer server.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(server.URL))
	svc, endpoint := oauthRelayFixture(t, ctx, server.URL, providertest.Kind, `{"workspace_id":"abc"}`, false, func(s *routing.Snapshot) {
		p, err := affinity.Parse([]byte(`{"enabled":true,"max_entries":100,"default_ttl_seconds":60,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"request_header","name":"session_id"}]}]}`))
		check(t, err)
		s.Settings.Affinity = p
		s.Settings.Retry.Enabled = true
		s.Settings.Retry.Max = 1
		s.Settings.Retry.Status = []int{503}
		r := s.Routes[[2]string{"responses", "client-model"}]
		other := *r.Candidates[0]
		other.ID, other.Provider, other.Auth, other.Priority = "other", "general", "bearer", 1
		r.Candidates = append(r.Candidates, &other)
	})
	for _, tc := range []struct {
		session string
		status  int
	}{{"bound", 200}, {"bound", 503}, {"new", 503}} {
		status := subscriptionPost(t, endpoint, tc.session)
		if status != tc.status || svc.Load().Affinity != 1 {
			t.Fatalf("status %d affinity %d", status, svc.Load().Affinity)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("dispatched %d requests", calls.Load())
	}
	check(t, svc.Runtime.Reload(t.Context(), svc.DB, true))
	if len(svc.Runtime.Current().Routes) != 0 {
		t.Fatal("unregistered provider still routable")
	}
	check(t, svc.Runtime.Reload(ctx, svc.DB, true))
	if len(svc.Runtime.Current().Routes) != 1 {
		t.Fatal("configuration not restored on re-registration")
	}
}

func TestWSPrivateIdentity(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var connections, creates atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sock, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer sock.CloseNow()
		n := connections.Add(1)
		if r.Header.Get("ChatGPT-Account-Id") != "mock-account" || (r.Header.Get("X-OpenAI-Fedramp") == "true") != (n == 3) {
			t.Error("stale account headers")
		}
		for {
			if _, _, err = sock.Read(ctx); err != nil {
				return
			}
			creates.Add(1)
			if err = sock.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"r%d","model":"wire-model"}}`, n))); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	svc, endpoint := relayFixture(t, ctx, server.URL, func(s *routing.Snapshot) {
		r := s.Routes[[2]string{"responses-ws", "client-model"}]
		primary := *r.Candidates[0]
		primary.ID, primary.Model = "primary", "primary"
		r.Candidates[0].Priority = 1
		r.Candidates = append([]*routing.Candidate{&primary}, r.Candidates...)
	})
	primary := holdProbe(t, svc, "responses-ws", "primary")
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	defer client.CloseNow()
	turn := func(extra, want string) {
		t.Helper()
		check(t, client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"`+extra+`}`)))
		_, b, err := client.Read(ctx)
		check(t, err)
		var frame struct{ Response struct{ ID string } }
		check(t, json.Unmarshal(b, &frame))
		if frame.Response.ID != want {
			t.Fatalf("expected %s, got %s", want, b)
		}
	}
	turn("", "r1")
	primary.Completed()
	turn(`,"previous_response_id":"r1"`, "r1")
	for i, data := range []string{`{"account_id":"mock-account","user_id":"different"}`, `{"account_id":"mock-account","user_id":"different","is_fedramp":true}`} {
		_, err = svc.DB.ExecContext(ctx, `UPDATE oauth_credentials SET provider_data=$1,updated_at=ag_now()`, data)
		check(t, err)
		check(t, svc.Runtime.Reload(ctx, svc.DB, true))
		check(t, client.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"type":"response.create","model":"client-model","previous_response_id":"r%d"}`, i+1))))
		_, b, err := client.Read(ctx)
		check(t, err)
		if !strings.Contains(string(b), `"previous_response_not_found"`) || creates.Load() != int32(i+2) || connections.Load() != int32(i+1) {
			t.Fatalf("resumed a stale upstream: %s", b)
		}
		turn("", fmt.Sprintf("r%d", i+2))
	}
}

func TestStrictCredentialRebind(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 2 && r.Header.Get("Authorization") != "Bearer refreshed" || n == 3 && r.Header.Get("X-Workspace-ID") != "X" || n == 4 && r.Header.Get("X-Workspace-ID") != "B" {
			t.Error("incorrect credential after reload")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"wire-model","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	svc, endpoint := oauthRelayFixture(t, ctx, srv.URL, providertest.Kind, `{"workspace_id":"A"}`, false, nil)
	reload := func(sql string) {
		t.Helper()
		_, err := svc.DB.Exec(sql)
		check(t, err)
		check(t, svc.Runtime.Reload(ctx, svc.DB, true))
	}
	reload(`UPDATE system_settings SET value=json_set(value,'$.session_affinity.enabled',json('true'),'$.session_affinity.rules',json('[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"request_header","name":"session_id"}],"value_regex":null,"ttl_seconds":null}]')),updated_at=ag_now() WHERE setting_key='forwarding_policy'`)
	if subscriptionPost(t, endpoint, "bound") != 200 || svc.Load().Affinity != 1 {
		t.Fatal("missing session binding")
	}
	reload(`UPDATE oauth_credentials SET access_token='refreshed',updated_at=ag_now()`)
	saveQuota(t, svc.DB, "relay", included())
	check(t, svc.Runtime.Reload(ctx, svc.DB, true))
	if subscriptionPost(t, endpoint, "bound") != 200 {
		t.Fatal("same credential refresh rejected")
	}
	reload(`UPDATE oauth_credentials SET account_id='acct-x',provider_data='{"workspace_id":"X"}',updated_at=ag_now()`)
	saveQuota(t, svc.DB, "relay", included())
	check(t, svc.Runtime.Reload(ctx, svc.DB, true))
	if subscriptionPost(t, endpoint, "bound") != 503 || calls.Load() != 2 || svc.Load().Affinity != 1 {
		t.Fatal("strict session crossed accounts on the same credential")
	}
	if subscriptionPost(t, endpoint, "fresh") != 200 || calls.Load() != 3 {
		t.Fatal("new session cannot use replacement account")
	}
	reload(`INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,provider_kind)
 SELECT ag_md5_uuid('second'),'second',kind,allowed_base_urls,provider_kind FROM upstream_credentials;
 INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,access_token,refresh_token,last_refreshed_at,available_models)
 SELECT provider_kind,'{"workspace_id":"B"}',ag_md5_uuid('second'),'second','acct-b','local-b','local-r',ag_now(),available_models FROM oauth_credentials;
 UPDATE upstream_channels SET credential_id=ag_md5_uuid('second'),binding_revision=ag_md5_uuid('rev2'),updated_at=ag_now()`)
	saveQuota(t, svc.DB, "second", included())
	check(t, svc.Runtime.Reload(ctx, svc.DB, true))
	if subscriptionPost(t, endpoint, "bound") != 503 || calls.Load() != 3 {
		t.Fatal("strict session crossed credentials")
	}
	if subscriptionPost(t, endpoint, "new") != 200 || calls.Load() != 4 {
		t.Fatal("new session cannot use rebound credential")
	}
}
