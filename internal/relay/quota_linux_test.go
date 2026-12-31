package relay_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func included() provider.QuotaSnapshot {
	return provider.QuotaSnapshot{ObservedAt: time.Now().Add(-time.Hour / 2), Funding: []provider.FundingSource{{ID: "plan", Kind: "subscription", Availability: "available"}}}
}

func saveQuota(t *testing.T, db *sql.DB, name string, q provider.QuotaSnapshot) {
	t.Helper()
	tx, err := db.Begin()
	check(t, err)
	defer tx.Rollback()
	var id, rev string
	check(t, tx.QueryRow(`SELECT id,revision FROM upstream_credentials WHERE name=$1`, name).Scan(&id, &rev))
	check(t, quota.Apply(t.Context(), tx, true, id, rev, q, q.ObservedAt.Add(time.Hour)))
	check(t, tx.Commit())
}

func TestQuotaDispatch(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		err := json.NewDecoder(r.Body).Decode(&body)
		want := []string{"/other", "/wire-model", "/wire-model"}
		i := int(calls.Add(1)) - 1
		if got := r.Header.Get("X-Funding") + "/" + body.Model; err != nil || i >= len(want) || got != want[i] {
			t.Errorf("attempt %d: %q: %v", i, got, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Test-Funding-Source", "extra_credits")
		w.Header().Set("X-Test-Credits-Cost", "0.00000000000000017")
		w.Header().Set("X-Test-Credits-Unit", "test")
		io.WriteString(w, `{"model":"served","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer server.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(server.URL))
	svc, url := oauthRelayFixture(t, ctx, server.URL, providertest.Kind, `{"workspace_id":"abc"}`, false, nil)
	exec := func(stmt string) { t.Helper(); _, err := svc.DB.Exec(stmt); check(t, err) }
	send := func(status int, n int32) {
		t.Helper()
		check(t, svc.Publish(ctx))
		if got := subscriptionPost(t, url, ""); got != status || calls.Load() != n {
			t.Fatalf("got %d and %d dispatches, want %d and %d", got, calls.Load(), status, n)
		}
	}
	exec(`DELETE FROM credential_quota_snapshots;
 UPDATE channel_capabilities SET available_models=json_array('wire-model','other'),updated_at=ag_now();
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) SELECT ag_md5_uuid('fallback'),rule_id,operation,1,strategy FROM model_capability_tiers;
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) SELECT ag_md5_uuid('fallback'),operation,operation,capability_id,'other',1 FROM model_capability_candidates`)
	send(503, 0)
	now := time.Now().Add(-time.Minute)
	q := provider.QuotaSnapshot{
		ObservedAt: now,
		Limits: []provider.Limit{{
			ID: "premium", Scope: provider.Scope{Models: []string{"wire-model"}, Operations: []string{"responses"}},
			State: "exhausted", Period: provider.Period{Kind: "calendar"}, Unit: provider.Unit{Kind: "ratio"},
		}},
		Balances: []provider.Balance{{
			ID: "cash", Scope: provider.Scope{Kind: "workspace"}, Kind: "purchased",
			Unit: provider.Unit{Kind: "currency", Currency: "USD"}, Remaining: new("5"),
		}},
		Funding: []provider.FundingSource{
			{ID: "plan", Kind: "subscription", Availability: "available", LimitIDs: []string{"premium"}},
			{ID: "paid", Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"cash"}},
		},
	}
	saveQuota(t, svc.DB, "relay", q)
	send(200, 1)
	check(t, svc.Drain(ctx))
	var observed int
	check(t, svc.DB.QueryRow(`SELECT count(*) FROM request_logs WHERE expected_funding_source='subscription' AND NOT allow_extra_credits AND actual_funding_source='extra_credits' AND credits_cost='0.00000000000000017' AND credits_unit='test'`).Scan(&observed))
	if observed != 1 {
		t.Fatal("route permission replaced actual upstream observation")
	}
	exec(`UPDATE upstream_channels SET allow_extra_credits=true,updated_at=ag_now()`)
	send(200, 2)
	exec(`INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,provider_kind) SELECT ag_md5_uuid('peer'),'peer',kind,allowed_base_urls,provider_kind FROM upstream_credentials`)
	q.ObservedAt = now.Add(time.Second)
	q.Balances[0].Remaining = new("0")
	saveQuota(t, svc.DB, "peer", q)
	send(200, 3)
	exec(`UPDATE oauth_credentials SET refresh_state='uncertain',updated_at=ag_now()`)
	send(404, 3)
	exec(`UPDATE oauth_credentials SET refresh_state='idle',reauth_required=true,updated_at=ag_now()`)
	send(404, 3)
}

func TestCodexQuotaWSReload(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sock, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer sock.CloseNow()
		for {
			if _, _, err := sock.Read(ctx); err != nil {
				return
			}
			calls.Add(1)
			if err := sock.Write(ctx, websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"r1","model":"wire-model"}}`)); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	svc, url := codexRelay(t, ctx, server.URL)
	dial := func() (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	}
	client, _, err := dial()
	check(t, err)
	defer client.CloseNow()
	check(t, client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	_, first, err := client.Read(ctx)
	check(t, err)
	if !strings.Contains(string(first), "response.completed") {
		t.Fatal(string(first))
	}
	q := included()
	q.ObservedAt = time.Now()
	q.Funding[0].Availability = "exhausted"
	saveQuota(t, svc.DB, "relay", q)
	check(t, svc.Publish(ctx))
	check(t, client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	_, msg, err := client.Read(ctx)
	check(t, err)
	if !strings.Contains(string(msg), "websocket_unavailable") || calls.Load() != 1 {
		t.Fatalf("existing WS dispatched: %s", msg)
	}
	_, resp, err := dial()
	if err == nil || resp == nil || resp.StatusCode != 426 {
		t.Fatalf("new WS accepted: %v", err)
	}
}

func TestPassiveFailures(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1:
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"code":"insufficient_quota"}}`)
		case 2:
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"code":"invalid_token"}}`)
		default:
			t.Error("unexpected dispatch")
		}
	}))
	defer srv.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	svc, url := oauthRelayFixture(t, ctx, srv.URL, providertest.Kind, `{"workspace_id":"abc"}`, false, nil)
	q := included()
	q.ObservedAt = time.Now()
	q.Balances = []provider.Balance{{ID: "cash", Kind: "purchased", Unit: provider.Unit{Kind: "currency", Currency: "USD"}, Remaining: new("2")}}
	q.Funding = append(q.Funding, provider.FundingSource{ID: "cash", Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"cash"}})
	saveQuota(t, svc.DB, "relay", q)
	check(t, svc.Publish(ctx))
	if subscriptionPost(t, url, "") != 429 || subscriptionPost(t, url, "") != 503 || calls.Load() != 1 {
		t.Fatal("subscription did not cool down")
	}
	var reauth bool
	check(t, svc.DB.QueryRow(`SELECT reauth_required FROM oauth_credentials`).Scan(&reauth))
	if reauth || svc.Load().Routing.Cooling != 0 {
		t.Fatal("quota changed auth or health")
	}
	_, err := svc.DB.Exec(`UPDATE upstream_channels SET allow_extra_credits=true,updated_at=ag_now()`)
	check(t, err)
	check(t, svc.Publish(ctx))
	if subscriptionPost(t, url, "") != 401 || subscriptionPost(t, url, "") != 404 || calls.Load() != 2 {
		t.Fatal("explicit rejection did not stop credential")
	}
	check(t, svc.DB.QueryRow(`SELECT reauth_required FROM oauth_credentials`).Scan(&reauth))
	if !reauth {
		t.Fatal("missing reauth flag")
	}
}

func withCredits() provider.QuotaSnapshot {
	q := included()
	q.ObservedAt = time.Now()
	q.Balances = []provider.Balance{{ID: "cash", Kind: "workspace", Unit: provider.Unit{Kind: "currency", Currency: "USD"}, Remaining: new("2")}}
	q.Funding = append(q.Funding, provider.FundingSource{ID: "cash", Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"cash"}})
	return q
}

type slowPreparation struct {
	providertest.Provider
	expires chan time.Time
}

func (p slowPreparation) Prepare(ctx context.Context, in provider.Input) (*http.Request, error) {
	req, err := p.Provider.Prepare(ctx, in)
	time.Sleep(time.Until(<-p.expires))
	return req, err
}

func TestDrainingBackupExpiresBeforeDispatch(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	p := slowPreparation{providertest.Provider{Base: server.URL}, make(chan time.Time, 1)}
	ctx := provider.WithRegistry(t.Context(), builtin.New(p))
	svc, url := oauthRelayFixture(t, ctx, server.URL, providertest.Kind, `{"workspace_id":"abc"}`, false, nil)
	_, err := svc.DB.Exec(`UPDATE upstream_channels SET allow_extra_credits=true,updated_at=ag_now();
        UPDATE upstream_credentials SET quota_threshold_percent=95,updated_at=ag_now()`)
	check(t, err)
	q := withCredits()
	q.Limits = []provider.Limit{{ID: "plan-window", Period: provider.Period{Kind: "calendar"}, Unit: provider.Unit{Kind: "ratio"}, State: "available", UsedRatio: new("0.96")}}
	q.Funding[0].LimitIDs = []string{"plan-window"}
	expiry := time.Now().Add(2 * time.Second)
	q.Balances[0].ExpiresAt = &expiry
	p.expires <- expiry
	close(p.expires)
	saveQuota(t, svc.DB, "relay", q)
	check(t, svc.Publish(ctx))
	if got := subscriptionPost(t, url, ""); got != 502 || len(p.expires) != 0 || calls.Load() != 0 {
		t.Fatalf("status=%d pending preparations=%d calls=%d", got, len(p.expires), calls.Load())
	}
}

func TestRepeatedQuotaFailureStopsCredits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, media, body string
		status            int
	}{
		{"HTTP", "application/json", `{"error":{"code":"insufficient_quota"}}`, 429},
		{"SSE", "text/event-stream", `data: {"type":"error","error":{"code":"usage_limit_reached"}}` + "\n\n", 200},
		{"SSEFlat", "text/event-stream", `data: {"type":"error","code":"insufficient_quota","message":"No quota"}` + "\n\n", 200},
		{"CreditsFallbackRejected", "application/json", `{"error":{"code":"usage_not_included"}}`, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(429)
					io.WriteString(w, `{"error":{"code":"insufficient_quota"}}`)
					return
				}
				w.Header().Set("Content-Type", tc.media)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			svc, url := codexRelay(t, t.Context(), server.URL)
			saveQuota(t, svc.DB, "relay", withCredits())
			_, err := svc.DB.Exec(`UPDATE upstream_channels SET allow_extra_credits=true,updated_at=ag_now()`)
			check(t, err)
			check(t, svc.Publish(t.Context()))
			for i, status := range []int{429, tc.status, 503} {
				req, err := http.NewRequestWithContext(t.Context(), "POST", url, strings.NewReader(`{"model":"client-model","stream":true,"input":"hello"}`))
				check(t, err)
				req.Header.Set("Authorization", "Bearer local-parity-only")
				req.Header.Set("Content-Type", "application/json")
				res, err := http.DefaultClient.Do(req)
				check(t, err)
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				check(t, err)
				if res.StatusCode != status || int(calls.Load()) != min(i+1, 2) {
					t.Fatalf("request %d: status=%d calls=%d body=%s", i+1, res.StatusCode, calls.Load(), body)
				}
			}
			check(t, svc.Drain(t.Context()))
			var sources int
			check(t, svc.DB.QueryRow(`SELECT count(DISTINCT expected_funding_source) FROM request_logs
 WHERE expected_funding_source IN ('subscription','extra_credits') AND actual_funding_source IS NULL AND credits_cost IS NULL`).Scan(&sources))
			if sources != 2 {
				t.Fatal("expected plan and credits attempts without inferred charges")
			}
			var reauth bool
			check(t, svc.DB.QueryRow(`SELECT reauth_required FROM oauth_credentials`).Scan(&reauth))
			if reauth {
				t.Fatal("quota rejection invalidated OAuth")
			}
		})
	}
}

func TestWSQuotaErrorStopsNextTurn(t *testing.T) {
	t.Parallel()
	workspace := withCredits()
	workspace.Funding[0].Availability = "exhausted"
	for _, tc := range []struct {
		quota         provider.QuotaSnapshot
		name, payload string
		calls         int32
		cooling       int
		minCooldown   time.Duration
	}{
		{withCredits(), "two turns", `{"type":"error","status":429,"error":{"code":"insufficient_quota"},"headers":{"retry-after":99}}`, 2, 0, 99 * time.Second},
		{included(), "subscription", `{"type":"error","status":429,"error":{"code":"usage_limit_reached"},"headers":{"retry-after":"99"}}`, 1, 0, 99 * time.Second},
		{workspace, "workspace", `{"type":"error","status":429,"error":{"type":"usage_limit_reached"},"headers":{"x-codex-rate-limit-reached-type":"workspace_member_credits_depleted","retry-after":"99"}}`, 1, 0, 99 * time.Second},
		{included(), "health", `{"type":"error","status":503,"error":{"code":"server_error"}}`, 3, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				if _, _, err = conn.Read(ctx); err != nil {
					t.Error(err)
					return
				}
				calls.Add(1)
				if err = conn.Write(ctx, websocket.MessageText, []byte(tc.payload)); err != nil {
					t.Error(err)
				}
			}))
			defer upstream.Close()
			svc, url := codexRelay(t, ctx, upstream.URL)
			tc.quota.ObservedAt = time.Now()
			saveQuota(t, svc.DB, "relay", tc.quota)
			_, err := svc.DB.Exec(`UPDATE upstream_channels SET allow_extra_credits=true,updated_at=ag_now()`)
			check(t, err)
			check(t, svc.Publish(ctx))
			client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
			check(t, err)
			defer client.CloseNow()
			turn := func() string {
				t.Helper()
				check(t, client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
				_, data, err := client.Read(ctx)
				check(t, err)
				return string(data)
			}
			earliestRetry := time.Now().Add(tc.minCooldown)
			for range tc.calls {
				if data := turn(); data != tc.payload {
					t.Fatalf("unexpected upstream result %s", data)
				}
			}
			if data := turn(); !strings.Contains(data, "websocket_unavailable") || calls.Load() != tc.calls || svc.Load().Routing.Cooling != tc.cooling {
				t.Fatalf("result %s calls=%d health=%+v", data, calls.Load(), svc.Load().Routing)
			}
			route := svc.Runtime.Current().Routes[[2]string{"responses-ws", "client-model"}]
			decisions := svc.Runtime.ChannelDecisions(route.Candidates[0].Channel)
			if tc.name == "subscription" {
				checkSubscriptionCooldown(t, decisions, earliestRetry)
			}
			if !slices.ContainsFunc(decisions, func(d routing.ChannelDecision) bool {
				return d.Operation == "responses-ws" && d.RetryAt != nil && !d.RetryAt.Before(earliestRetry)
			}) {
				t.Fatalf("expected WS cooldown through %s, got %+v", earliestRetry, decisions)
			}
		})
	}
}
