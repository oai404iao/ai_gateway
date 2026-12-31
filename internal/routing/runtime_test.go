package routing_test

import (
	"context"
	"database/sql"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func authority(t *testing.T) *sql.DB {
	t.Helper()
	db := testutil.SQLite(t)
	fixture, err := os.ReadFile("../../e2e/go_parity/seed_sqlite.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for stmt := range strings.SplitSeq(strings.ReplaceAll(string(fixture), ":mock", "'https://model.test/v1'"), ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err = tx.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestAuthorityValidation(t *testing.T) {
	db := authority(t)
	if _, err := db.Exec(`INSERT INTO upstream_credentials(id,name,kind,header_name,secret,allowed_base_urls)
 SELECT ag_md5_uuid('header'),'header','header','X-Api-Key',secret,allowed_base_urls FROM upstream_credentials`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE upstream_channels SET updated_at=ag_now(),credential_id=ag_md5_uuid('header')`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		valid     bool
	}{
		{"canonical scope", `UPDATE upstream_credentials SET allowed_base_urls=json_array('https://MODEL.test:443/v1/')`, true},
		{"different origin", `UPDATE upstream_credentials SET allowed_base_urls=json_array('https://model.test:8443/v1')`, false},
		{"different path", `UPDATE upstream_credentials SET allowed_base_urls=json_array('https://model.test/V1')`, false},
		{"credential header", `UPDATE upstream_credentials SET header_name='X-API-Key' WHERE kind='header'`, true},
		{"forbidden header", `UPDATE upstream_credentials SET header_name='Host' WHERE kind='header'`, false},
		{"forbidden session header", `UPDATE upstream_channels SET enabled=FALSE,upstream_session_header='Authorization',updated_at=ag_now()`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.Exec(tc.sql); err != nil {
				t.Fatal(err)
			}
			if err = routing.Validate(t.Context(), tx, true); (err == nil) != tc.valid {
				t.Fatalf("valid=%v, got %v", tc.valid, err)
			}
		})
	}
}

func TestExplicitChatRouteToResponses(t *testing.T) {
	db, dsn := testutil.ParityDB(t, "https://example.test/v1", "chat_completion")
	sqlite := strings.HasPrefix(dsn, "sqlite:")
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(strings.ReplaceAll(query, "@now", now)); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE model_operation_rules SET enabled=FALSE,updated_at=@now WHERE operation='responses'`)
	exec(`UPDATE model_capability_candidates SET target_operation='responses',capability_id=(SELECT id FROM channel_capabilities WHERE operation='responses')`)
	exec(`UPDATE channel_capabilities SET responses_continuation='observe',updated_at=@now,
 override_document='{"version":1,"api_format":"open_ai_responses","request_headers":{"set":{"X-Example":"test"}}}' WHERE operation='responses'`)
	var rt routing.Runtime
	name := [2]string{"chat_completion", "client-model"}
	load := func() (*routing.Snapshot, *routing.Key, *routing.Candidate) {
		t.Helper()
		if err := rt.Reload(t.Context(), db, sqlite); err != nil {
			t.Fatal(err)
		}
		s := rt.View()
		return s, s.Authenticate("local-parity-only"), s.Routes[name].Candidates[0]
	}
	s, key, c := load()
	if len(s.Routes) != 1 || c.Operation != "chat_completion" || c.TargetOperation != "responses" || c.ResponsesContinuation != "off" || c.Plan.Empty() {
		t.Fatal("unexpected rule, operation, mode or transform")
	}
	client := clientinfo.Client{Kind: clientinfo.Pi}
	if visible, ws := s.Models[0].Access(key, client); !visible || ws {
		t.Fatal("wrong model visibility or public WS grant")
	}
	if visible, _ := s.Models[0].Access(&routing.Key{}, client); visible || rt.State().CanPick(s.Routes[name], &routing.Key{}, routing.Preference{}) {
		t.Fatal("unauthorized channel visible or selectable")
	}
	exec(`INSERT INTO upstream_accesses(id,name,provider_kind,base_url,enabled) SELECT id,'codex','codex','https://example.test/v1',TRUE FROM models`)
	exec(`INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,provider_kind) SELECT id,'codex','oauth','["https://example.test/v1"]','codex' FROM models`)
	exec(`INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at)
 SELECT 'codex','{"account_id":"mock-account"}',id,'codex','mock-account','mock-identity','mock-access','mock-refresh',@now FROM models`)
	exec(`UPDATE upstream_channels SET access_id=(SELECT id FROM models),credential_id=(SELECT id FROM models),updated_at=@now`)
	_, key, c = load()
	if c.ResponsesContinuation != "observe" || c.Provider != "codex" {
		t.Fatal("rebinding did not resume saved mode")
	}
	session := routing.BridgeSessionFor(key, c)
	native := routing.SessionFor(key, c)
	exec(`UPDATE channel_capabilities SET responses_continuation='off',updated_at=@now WHERE operation='responses'`)
	s, key, _ = load()
	if target, _ := s.Routes[name].Target(key, c, client); target == nil || !s.Accepts(native) || s.Accepts(session) {
		t.Fatal("mode change must retain HTTP permission but retire bridge sessions")
	}
	exec(`UPDATE channel_capabilities SET responses_continuation='observe',updated_at=@now WHERE operation='responses'`)
	s, _, _ = load()
	if s.Accepts(session) {
		t.Fatal("re-enabling continuation revived an old session")
	}
}

func TestChannelPolicyInvalidatesTarget(t *testing.T) {
	db := authority(t)
	var rt routing.Runtime
	if err := rt.Reload(t.Context(), db, true); err != nil {
		t.Fatal(err)
	}
	client := clientinfo.Client{Kind: clientinfo.Pi}
	name := [2]string{"responses", "parity-model"}
	for _, change := range []string{`filter_client_metadata=TRUE`, `allowed_clients='["pi"]'`, `lock_session=TRUE`, `upstream_session_header='X-Custom-Session'`, `upstream_user_agent='Channel/1'`} {
		old := rt.Current()
		candidate := old.Routes[name].Candidates[0]
		session := routing.SessionFor(old.Authenticate("local-parity-only"), candidate)
		if _, err := db.Exec(`UPDATE upstream_channels SET updated_at=ag_now(),` + change); err != nil {
			t.Fatal(err)
		}
		if err := rt.Publish(t.Context(), db, true); err != nil {
			t.Fatal(err)
		}
		next := rt.View()
		if !next.Routes[name].Candidates[0].FilterClientMetadata {
			t.Fatalf("%s lost channel metadata policy", change)
		}
		target, _ := next.Routes[name].Target(next.Authenticate("local-parity-only"), candidate, client)
		if target != nil || next.Accepts(session) {
			t.Fatalf("%s retained the stale plan or connection", change)
		}
	}
}

func TestChannelUserAgentPublishAndReopen(t *testing.T) {
	ctx := t.Context()
	db, dsn := testutil.ParityDB(t, "https://example.test/v1", "chat_completion")
	sqlite := strings.HasPrefix(dsn, "sqlite:")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var rt routing.Runtime
	check(rt.Reload(ctx, db, sqlite))
	name := [2]string{"responses", "client-model"}
	old := rt.View()
	key := old.Authenticate("local-parity-only")
	state := rt.State()
	lease := state.Pick(old.Routes[name], key, nil, routing.Preference{})
	cfg := old.Settings
	cfg.Health.Threshold, cfg.Health.Cooldown = 1, 60
	lease.ExecutionFailed(&cfg)
	lease.Release()
	if state.CanPick(old.Routes[name], key, routing.Preference{}) {
		t.Fatal("expected execution cooldown before changing user agent")
	}
	now := map[bool]string{true: "ag_now()", false: "now()"}[sqlite]
	_, err := db.Exec(`UPDATE upstream_channels SET upstream_user_agent='Channel/1',updated_at=` + now)
	check(err)
	check(rt.Publish(ctx, db, sqlite))
	route := rt.View().Routes[name]
	if route.Candidates[0].UpstreamUserAgent != "Channel/1" || !state.CanPick(route, key, routing.Preference{}) {
		t.Fatal("new user agent missing or inherited the old execution cooldown")
	}
	check(db.Close())
	fresh, err := store.Open(ctx, dsn)
	check(err)
	defer fresh.Close()
	var restarted routing.Runtime
	check(restarted.Reload(ctx, fresh, sqlite))
	c := restarted.View().Routes[name].Candidates[0]
	tx, err := fresh.Begin()
	check(err)
	defer tx.Rollback()
	bindings, err := routing.DisableBindings(ctx, tx, sqlite, &restarted.View().Settings, c.ID)
	check(err)
	if c.UpstreamUserAgent != "Channel/1" || bindings[c.ID].Version.UpstreamUserAgent != "Channel/1" {
		t.Fatal("route and probe must retain the channel user agent after reopening")
	}
}

func TestReloadAndCommittedRevocation(t *testing.T) {
	db := authority(t)
	var rt routing.Runtime
	const secret = "local-parity-only"
	reload := func() {
		t.Helper()
		if err := rt.Reload(t.Context(), db, true); err != nil {
			t.Fatal(err)
		}
	}
	reload()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := rt.Reload(cancelled, db, true); err == nil {
		t.Fatal("cancelled reload succeeded")
	}
	snap := rt.Current()
	key := snap.Authenticate(secret)
	route := snap.Routes[[2]string{"responses", "parity-model"}]
	if key == nil || route == nil || routing.NewState().Pick(route, key, nil, routing.Preference{}) == nil || snap.Authenticate("unknown") != nil {
		t.Fatal("failed refresh did not retain valid grants")
	}
	if _, err := db.Exec(`UPDATE api_keys SET updated_at=ag_now(),created_at='2000-01-01T00:00:00.000000Z',expires_at='2001-01-01T00:00:00.000000Z'`); err != nil {
		t.Fatal(err)
	}
	if err := rt.Publish(cancelled, db, true); err == nil {
		t.Fatal("cancelled publish succeeded")
	}
	if rt.Current() != snap || rt.View() != nil {
		t.Fatal("committed change left stale authority live")
	}
	reload()
	if snap = rt.Current(); snap.Authenticate(secret) != nil || len(snap.Routes) == 0 {
		t.Fatal("recovered authority accepted expired key or lost routes")
	}
}

func TestMonotonicQuota(t *testing.T) {
	state := routing.NewState()
	key := &routing.Key{ID: "key", Quota: big.NewRat(3, 10), Used: big.NewRat(1, 10)}
	state.Settled(key.ID, big.NewRat(29999999, 100000000))
	release, reason, _ := state.Admit(key, "responses")
	if reason != "" {
		t.Fatal(reason)
	}
	release()
	used := big.NewRat(3, 10)
	state.Settled(key.ID, used)
	used.SetInt64(0)
	state.Settled(key.ID, big.NewRat(1, 10))
	state.Reconcile(&routing.Snapshot{})
	if release, reason, _ = state.Admit(key, "responses"); release != nil || reason != "insufficient_quota" {
		t.Fatalf("stale settlement reopened quota: %q", reason)
	}
	key.Used = key.Quota
	if _, reason, _ = routing.NewState().Admit(key, "responses"); reason != "insufficient_quota" {
		t.Fatalf("restart ignored stored quota: %q", reason)
	}
}

func TestReconcileKeyWindows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := routing.NewState()
		empty := &routing.Snapshot{}
		k := &routing.Key{ID: "limited", RPM: 1, Concurrent: 1}
		done, reason, _ := s.Admit(k, "responses")
		if reason != "" {
			t.Fatal(reason)
		}
		s.Reconcile(empty)
		if _, reason, _ := s.Admit(k, "responses"); reason != "rate_limit_exceeded" {
			t.Fatal("re-enabled key bypassed RPM", reason)
		}
		time.Sleep(time.Minute)
		s.Reconcile(empty)
		if _, reason, _ := s.Admit(k, "responses"); reason != "concurrent_limit_exceeded" {
			t.Fatal("active request lost at window boundary", reason)
		}
		done()
		s.Reconcile(empty)
		if got := s.Stats(empty); got.TrackedKeys != 1 || got.InFlight != 0 || got.Requests != 1 {
			t.Fatal(got)
		}
		time.Sleep(time.Minute)
		s.Reconcile(empty)
		if got := s.Stats(empty); got.TrackedKeys != 0 {
			t.Fatal("expired idle window retained", got)
		}
	})
}

func TestAdmissionPrecedence(t *testing.T) {
	s := routing.NewState()
	s.SetAdmissionLimits(1, 1)
	k := &routing.Key{ID: "limited", RPM: 2, Concurrent: 1}
	done, reason, _ := s.Admit(k, "images_edit")
	if reason != "" {
		t.Fatal(reason)
	}
	if _, reason, _ := s.Admit(k, "responses-ws"); reason != "concurrent_limit_exceeded" {
		t.Fatal(reason)
	}
	if _, reason, _ := s.Admit(&routing.Key{ID: "other"}, "responses"); reason != "gateway_busy" {
		t.Fatal(reason)
	}
	done()
	done()
	if _, reason, after := s.Admit(k, "responses"); reason != "rate_limit_exceeded" || after <= 0 {
		t.Fatal(reason, after)
	}
	if v := s.Stats(&routing.Snapshot{}); v.InFlight != 0 || v.Images != 0 || v.Requests != 2 || v.RejectedFull != 1 || v.TrackedKeys != 1 {
		t.Fatal(v)
	}
}

func TestBalancedGrantsAndExpiry(t *testing.T) {
	a := &routing.Candidate{Provider: "general", ID: "a", Group: "g", Channel: "a1", Weight: 3, Strategy: "weighted_round_robin"}
	b := &routing.Candidate{Provider: "general", ID: "b", Group: "b2", Channel: "b1", Weight: 1, Strategy: "weighted_round_robin", TokenExpiry: time.Now().Add(time.Hour)}
	fallback := &routing.Candidate{Provider: "general", ID: "fallback", Priority: 1, Group: "g", Weight: 10, Strategy: "weighted_round_robin"}
	route := &routing.Route{Operation: "responses", Rule: "rule", Candidates: []*routing.Candidate{a, b, fallback}}
	key := &routing.Key{Groups: []string{"g"}, Channels: []string{"b1"}}
	state := routing.NewState()
	counts := map[*routing.Candidate]int{}
	for range 40 {
		counts[state.Pick(route, key, nil, routing.Preference{}).Candidate]++
	}
	if counts[a] != 30 || counts[b] != 10 {
		t.Fatalf("weighted picks a=%d b=%d", counts[a], counts[b])
	}
	preferred := routing.Preference{Candidate: b.Identity(), Required: true}
	if state.Pick(route, &routing.Key{}, nil, preferred) != nil || state.Pick(route, key, nil, preferred).Candidate != b {
		t.Fatal("preferred candidate ignored grant boundaries")
	}
	b.TokenExpiry = time.Now().Add(-time.Hour)
	if state.Pick(route, key, nil, preferred) != nil || state.Pick(route, key, map[routing.Identity]string{a.Identity(): "tried"}, routing.Preference{}).Candidate != fallback {
		t.Fatal("expired credential remained eligible")
	}
	preferred.Required = false
	if state.Pick(route, key, nil, preferred).Candidate != a {
		t.Fatal("expired affinity blocked active candidate")
	}
	preferred.Candidate = fallback.Identity()
	if state.Pick(route, key, nil, preferred).Candidate != a {
		t.Fatal("affinity overrode active tier")
	}
	preferred.Required = true
	if got := state.Pick(route, key, nil, preferred); got == nil || got.Candidate != fallback {
		t.Fatal("active tier displaced pinned route")
	}
	if state.Pick(route, &routing.Key{Channels: []string{"a1"}}, nil, preferred) != nil {
		t.Fatal("revoked fallback grant silently switched to primary")
	}
}

func TestExclusiveRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := routing.NewState()
		a := &routing.Candidate{Provider: "general", ID: "a", Group: "g", Weight: 1}
		r := &routing.Route{Operation: "responses", Rule: "rule", Candidates: []*routing.Candidate{a}}
		k := &routing.Key{Groups: []string{"g"}}
		snap := &routing.Snapshot{Routes: map[[2]string]*routing.Route{{"responses", "test"}: r}}
		cfg := &snap.Settings
		cfg.Health.Threshold = 2
		cfg.Health.Cooldown = 30
		pick := func() *routing.Lease { return s.Pick(r, k, nil, routing.Preference{}) }
		earlier := pick()
		pick().ConnectionFailed(cfg)
		if !s.Available(r, k, clientinfo.Client{Kind: clientinfo.Other}) {
			t.Fatal("early cooldown")
		}
		pick().ConnectionFailed(cfg)
		if pick() != nil || s.Stats(snap).Cooling != 1 {
			t.Fatal("expected cooldown")
		}
		time.Sleep(30 * time.Second)
		if !s.Available(r, k, clientinfo.Client{Kind: clientinfo.Other}) || !s.Available(r, k, clientinfo.Client{Kind: clientinfo.Other}) {
			t.Fatal("preflight claimed probe")
		}
		var group sync.WaitGroup
		winners := make(chan *routing.Lease, 32)
		for range cap(winners) {
			group.Go(func() {
				if l := pick(); l != nil {
					winners <- l
				}
			})
		}
		group.Wait()
		close(winners)
		if len(winners) != 1 || s.Stats(snap).HalfOpen != 1 || s.Available(r, k, clientinfo.Client{Kind: clientinfo.Other}) {
			t.Fatal("probe not exclusive", len(winners), s.Stats(snap))
		}
		probe := <-winners
		earlier.Headers()
		if pick() != nil {
			t.Fatal("stale result released another lease")
		}
		probe.Release()
		second := pick()
		if second == nil {
			t.Fatal("cancellation reopened cooldown")
		}
		probe.ConnectionFailed(cfg)
		if pick() != nil {
			t.Fatal("late release lost probe")
		}
		second.ConnectionFailed(cfg)
		if pick() != nil || s.Stats(snap).Cooling != 1 {
			t.Fatal("timeout did not reopen cooldown")
		}
		time.Sleep(30 * time.Second)
		pick().ConnectionFailed(cfg)
		if pick() != nil {
			t.Fatal("failed probe must immediately reopen cooldown")
		}
		time.Sleep(30 * time.Second)
		pick().Headers()
		if pick() == nil || s.Stats(snap).HalfOpen != 0 {
			t.Fatal("successful probe did not recover")
		}
	})
}

func TestWeightedModelsOnSameCapability(t *testing.T) {
	a := &routing.Candidate{Provider: "general", ID: "same", Model: "one", Group: "g", Strategy: "weighted_round_robin", Weight: 1}
	b := *a
	b.Model = "two"
	route := &routing.Route{Operation: "responses", Rule: "rule", Candidates: []*routing.Candidate{a, &b}}
	k := &routing.Key{Groups: []string{"g"}}
	s := routing.NewState()
	counts := map[string]int{}
	for range 20 {
		counts[s.Pick(route, k, nil, routing.Preference{}).Model]++
	}
	if counts["one"] != 10 || counts["two"] != 10 {
		t.Fatalf("weighted split: %v", counts)
	}
}

func TestPickUsesRegisteredStreamRequirement(t *testing.T) {
	route := &routing.Route{Operation: "responses", Candidates: []*routing.Candidate{
		{ID: "unregistered", Provider: "unknown", Group: "g", Weight: 1},
		{ID: "stream", Provider: "codex", Auth: "oauth", Group: "g", Weight: 1, Priority: 1},
		{ID: "fallback", Provider: "general", Group: "g", Weight: 1, Priority: 2},
	}}
	state := routing.NewState()
	key := &routing.Key{Groups: []string{"g"}}
	for _, tc := range []struct {
		operation string
		stream    bool
		want      string
	}{{"responses", false, "fallback"}, {"responses", true, "stream"}, {"web_search", true, "fallback"}, {"chat_completion", false, "fallback"}} {
		route.Operation = tc.operation
		pick := state.Pick(route, key, nil, routing.Preference{Stream: tc.stream})
		if pick == nil {
			t.Fatal("no eligible route")
		}
		pick.Release()
		if pick.ID != tc.want {
			t.Fatalf("stream=%t: got %s, want %s", tc.stream, pick.ID, tc.want)
		}
	}
}

func TestRotationReloadUnrelatedRule(t *testing.T) {
	db := authority(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE model_capability_tiers SET strategy='weighted_round_robin'`)
	exec(`INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) SELECT tier_id,operation,target_operation,capability_id,'another',1 FROM model_capability_candidates`)
	var rt routing.Runtime
	s := rt.State()
	rt.SetReconciler(s.Reconcile)
	pick := func(want string) {
		t.Helper()
		if err := rt.Reload(t.Context(), db, true); err != nil {
			t.Fatal(err)
		}
		snap := rt.Current()
		l := s.Pick(snap.Routes[[2]string{"responses", "parity-model"}], snap.Authenticate("local-parity-only"), nil, routing.Preference{})
		if l == nil || l.Model != want || l.Access == "" {
			t.Fatalf("expected %q with access identity", want)
		}
		l.Release()
	}
	pick("another")
	exec(`UPDATE model_capability_candidates SET weight=3 WHERE operation='chat_completion'`)
	exec(`UPDATE models SET updated_at=ag_now(),input_unit_price='2'`)
	pick("upstream-alias")
}

func TestDualRecoveryReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := routing.NewState()
		a := &routing.Candidate{Access: "shared", Provider: "general", ID: "a", Model: "one", Group: "g", Weight: 1}
		b := *a
		b.Model = "two"
		r := &routing.Route{Operation: "responses", Candidates: []*routing.Candidate{a, &b}}
		k := &routing.Key{Groups: []string{"g"}}
		snap := &routing.Snapshot{Routes: map[[2]string]*routing.Route{{"responses", "client"}: r}}
		cfg := &snap.Settings
		cfg.Health.Threshold, cfg.Health.Cooldown = 1, 30
		pick := func(c *routing.Candidate) *routing.Lease {
			return s.Pick(r, k, nil, routing.Preference{Required: true, Candidate: c.Identity()})
		}
		old, late, network, exec := pick(a), pick(a), pick(&b), pick(a)
		exec.ExecutionFailed(cfg)
		exec.Release()
		if pick(a) != nil || !s.Available(r, k, clientinfo.Client{Kind: clientinfo.Other}) {
			t.Fatal("execution scope crossed models")
		}
		network.ConnectionFailed(cfg)
		network.Release()
		if s.Available(r, k, clientinfo.Client{Kind: clientinfo.Other}) || s.Stats(snap).Cooling != 2 {
			t.Fatal("expected shared path and one execution breaker")
		}
		time.Sleep(30 * time.Second)
		if s.Pick(r, k, nil, routing.Preference{Required: true, Resume: true, Candidate: a.Identity()}) != nil {
			t.Fatal("resume reserved network probe")
		}
		var wg sync.WaitGroup
		winners := make(chan *routing.Lease, 32)
		for range cap(winners) {
			wg.Go(func() {
				s.Reconcile(snap)
				if l := pick(a); l != nil {
					winners <- l
				}
			})
		}
		wg.Wait()
		close(winners)
		if len(winners) != 1 || s.Stats(snap).HalfOpen != 2 {
			t.Fatalf("winners=%d stats=%+v", len(winners), s.Stats(snap))
		}
		l := <-winners
		if l.HalfOpen != "both" || l.PickReason != "strict" {
			t.Fatal(l.HalfOpen, l.PickReason)
		}
		var trace routing.SelectionTrace
		if s.Pick(r, k, nil, routing.Preference{Trace: &trace}) != nil || trace.Excluded["path_half_open"] != 2 || trace.EarliestRetryAt != nil {
			t.Fatal(trace)
		}
		old.Headers()
		old.Completed()
		old.Release()
		if pick(&b) != nil || pick(a) != nil {
			t.Fatal("stale success released probe")
		}
		l.Headers()
		l.Headers()
		l.ConnectionFailed(cfg)
		sibling := pick(&b)
		if sibling == nil || pick(a) != nil {
			t.Fatal("headers did not release just path")
		}
		sibling.Release()
		l.Release()
		l.Release()
		probe := pick(a)
		if probe == nil || probe.FreshConnection {
			t.Fatal("neutral release")
		}
		probe.ExecutionFailed(cfg)
		probe.Completed()
		probe.Release()
		if pick(a) != nil {
			t.Fatal("failed execution probe did not reopen")
		}
		time.Sleep(30 * time.Second)
		recovered := pick(a)
		recovered.Completed()
		recovered.Release()
		late.ConnectionFailed(cfg)
		late.ExecutionFailed(cfg)
		late.Release()
		fresh := pick(a)
		if fresh == nil || s.Stats(snap).HalfOpen != 0 {
			t.Fatal("late failure undid recovery")
		}
		fresh.Release()
	})
}
func TestOverlappingChanges(t *testing.T) {
	db := authority(t)
	var rt routing.Runtime
	if err := rt.Reload(t.Context(), db, true); err != nil {
		t.Fatal(err)
	}
	a, b := rt.BeginChange(), rt.BeginChange()
	rt.BeginChange()(routing.NotCommitted)
	if p := rt.Status(); p.Changing != 2 || p.Revision != 0 || p.Available || p.Unknown {
		t.Fatalf("aborted change affected concurrent writers: %+v", p)
	}
	a(routing.Committed)
	if rt.View() != nil || rt.Reload(t.Context(), db, true) == nil {
		t.Fatal("opened during commit")
	}
	b(routing.Unknown)
	rt.BeginChange()(routing.NotCommitted)
	if rt.Reload(t.Context(), db, true) == nil || rt.View() != nil || !rt.Status().Unknown {
		t.Fatal("reload cleared unknown commit")
	}
}

func TestRetiredSessionCannotReturn(t *testing.T) {
	db := authority(t)
	var rt routing.Runtime
	reload := func() *routing.Snapshot {
		t.Helper()
		if err := rt.Reload(t.Context(), db, true); err != nil {
			t.Fatal(err)
		}
		return rt.View()
	}
	first := reload()
	key := first.Authenticate("local-parity-only")
	c := first.Routes[[2]string{"responses", "parity-model"}].Candidates[0]
	session := routing.SessionFor(key, c)
	if !reload().Accepts(session) {
		t.Fatal("unchanged publication invalidated session")
	}
	for _, status := range []string{"disabled", "active"} {
		if _, err := db.Exec(`UPDATE api_keys SET status=$1,updated_at=ag_now()`, status); err != nil {
			t.Fatal(err)
		}
		if reload().Accepts(session) {
			t.Fatal("retired session revived")
		}
	}
}

func TestViewDuringReconciliation(t *testing.T) {
	db := authority(t)
	synctest.Test(t, func(t *testing.T) {
		var rt routing.Runtime
		if err := rt.Reload(t.Context(), db, true); err != nil {
			t.Fatal(err)
		}
		old := rt.View()
		ready, release := make(chan struct{}), make(chan struct{})
		rt.SetReconciler(func(s *routing.Snapshot) {
			if s != old {
				close(ready)
				<-release
			}
		})
		done := make(chan error, 1)
		go func() { done <- rt.Reload(t.Context(), db, true) }()
		<-ready
		read := make(chan *routing.Snapshot, 1)
		status := make(chan routing.Publication, 1)
		go func() { status <- rt.Status() }()
		go func() { read <- rt.View() }()
		synctest.Wait()
		if len(status) != 0 {
			t.Error("probe status returned during reconciliation")
		}
		if len(read) != 0 {
			t.Error("read returned during reconciliation")
		}
		if ok, retry := rt.Confirm(old); ok || !retry {
			t.Error("permit did not require a fresh check")
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if p := <-status; !p.Available || p.Generation != rt.Current().Generation {
			t.Errorf("stale probe status: %+v", p)
		}
		if got := <-read; got == nil || got == old || got != rt.Current() {
			t.Fatal("did not read published snapshot")
		}

		old = rt.Current()
		ready, release = make(chan struct{}), make(chan struct{})
		go func() { done <- rt.Reload(t.Context(), db, true) }()
		<-ready
		go func() { read <- rt.View() }()
		synctest.Wait()
		end := rt.BeginChange()
		if <-read != nil {
			t.Error("waiting reader missed a sensitive change")
		}
		close(release)
		if err := <-done; err != routing.ErrPending {
			t.Fatalf("overlapping publication: %v", err)
		}
		end(routing.NotCommitted)
		if rt.View() != old {
			t.Fatal("rollback did not preserve the previous view")
		}
	})
}

type cancelAfterCheck struct {
	context.Context
	afterCheck func()
}

func (c cancelAfterCheck) Err() error {
	err := c.Context.Err()
	c.afterCheck()
	return err
}

func TestRollbackBetweenPrecheckAndCommit(t *testing.T) {
	db := authority(t)
	db.SetMaxOpenConns(1)
	for i, name := range []string{"before gate", "after gate"} {
		t.Run(name, func(t *testing.T) {
			var rt routing.Runtime
			ctx, cancel := context.WithCancel(routing.WithRuntime(t.Context(), &rt))
			defer cancel()
			tx, err := routing.BeginWrite(ctx, db, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.Exec(`UPDATE api_keys SET status='disabled',updated_at=ag_now()`); err != nil {
				t.Fatal(err)
			}
			checks := 0
			afterCheck := func() {
				checks++
				if checks != i+1 {
					return
				}
				cancel()
				var status string
				if err := db.QueryRowContext(t.Context(), `SELECT status FROM api_keys`).Scan(&status); err != nil || status != "active" {
					t.Fatalf("rollback: %s %v", status, err)
				}
			}
			err = routing.Commit(cancelAfterCheck{ctx, afterCheck}, tx)
			if p := rt.Status(); err != context.Canceled || p.Changing != 0 || p.Unknown || p.Revision != 0 {
				t.Fatalf("commit: %v status: %+v", err, p)
			}
		})
	}
}

func TestCancelAfterLastCheckWithoutWaitingForRollback(t *testing.T) {
	db := authority(t)
	var rt routing.Runtime
	if err := rt.Reload(t.Context(), db, true); err != nil {
		t.Fatal(err)
	}
	for i := range 1000 {
		h := http.Header{}
		ctx, cancel := context.WithCancel(routing.WithOutcome(routing.WithRuntime(t.Context(), &rt), h))
		routing.Writing(ctx)
		tx, err := routing.BeginWrite(ctx, db, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, `UPDATE api_keys SET status='disabled',updated_at=ag_now()`); err != nil {
			cancel()
			t.Fatal(err)
		}
		checks := 0
		err = routing.Commit(cancelAfterCheck{ctx, func() {
			checks++
			if checks == 2 {
				cancel()
			}
		}}, tx)
		tx.Rollback()
		cancel()
		if p := rt.Status(); err != context.Canceled || h.Get("X-Configuration-Outcome") != "not_committed" || !p.Available || p.Changing != 0 || p.Unknown || p.Revision != 0 {
			t.Fatalf("iteration %d: %v %v %+v", i, err, h, p)
		}
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM api_keys`).Scan(&status); err != nil || status != "active" {
		t.Fatalf("key: %s %v", status, err)
	}
}

func TestOnlyPublishedSnapshotsReachResources(t *testing.T) {
	db := authority(t)
	var rt routing.Runtime
	reload := func() error { return rt.Reload(t.Context(), db, true) }
	if err := reload(); err != nil {
		t.Fatal(err)
	}
	old := rt.Current()
	var seen []*routing.Snapshot
	var finish func(routing.ChangeOutcome)
	rt.SetPublished(func(s *routing.Snapshot) func() {
		seen = append(seen, s)
		if s != rt.Current() {
			t.Error("resource switch preceded publication")
		}
		if s == old {
			return nil
		}
		if ok, retry := rt.Confirm(s); ok || !retry {
			t.Error("permit issued before resource switch")
		}
		return func() {
			if rt.View() != s {
				t.Error("cleanup before readers resumed")
			}
			rt.SetReconciler(func(*routing.Snapshot) {})
		}
	})
	rt.SetReconciler(func(s *routing.Snapshot) {
		if s != old {
			finish = rt.BeginChange()
		}
	})
	if err := reload(); err != routing.ErrPending {
		t.Fatal(err)
	}
	finish(routing.NotCommitted)
	if len(seen) != 1 || seen[0] != old || rt.View() != old {
		t.Fatalf("rollback reached resources: %d callbacks", len(seen))
	}
	if err := reload(); err != routing.ErrPending {
		t.Fatal(err)
	}
	finish(routing.Committed)
	if len(seen) != 1 || rt.View() != nil {
		t.Fatal("superseded view reached resources")
	}
	rt.SetReconciler(func(*routing.Snapshot) {})
	if err := reload(); err != nil || len(seen) != 2 || seen[1] != rt.View() {
		t.Fatalf("final view: %d callbacks, %v", len(seen), err)
	}
	rt.SetPublished(func(s *routing.Snapshot) func() {
		if s != seen[1] {
			rt.BeginChange()(routing.Unknown)
		}
		return nil
	})
	if err := reload(); err != nil || rt.View() != nil || !rt.Status().Unknown || reload() != routing.ErrUnknown {
		t.Fatalf("publication erased overlapping unknown: %+v, %v", rt.Status(), err)
	}
}

func TestBusyDoesNotStartWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := routing.NewState()
		s.SetAdmissionLimits(2, 1)
		s.SetInputLimit(1)
		keys := []*routing.Key{{ID: "full", RPM: 1}, {ID: "image", RPM: 1}, {ID: "input", RPM: 1}}
		use := func(k *routing.Key) {
			release, code, _ := s.Admit(k, "responses")
			if code != "" {
				t.Fatal(k.ID, code)
			}
			release()
		}
		for _, k := range keys {
			use(k)
		}
		time.Sleep(time.Minute)
		holder := &routing.Key{ID: "other"}
		in, image, code, _ := s.AdmitInput(holder, "images_generation", 1)
		if code != "" {
			t.Fatal(code)
		}
		text, code, _ := s.Admit(holder, "responses")
		if code != "" {
			t.Fatal(code)
		}
		if _, code, _ = s.Admit(keys[0], "responses-ws"); code != "gateway_busy" {
			t.Fatal(code)
		}
		text()
		if _, code, _ = s.Admit(keys[1], "images_edit"); code != "gateway_busy" {
			t.Fatal(code)
		}
		if _, _, code, _ = s.AdmitInput(keys[2], "responses", 1); code != "gateway_busy" {
			t.Fatal(code)
		}
		image()
		in.Release()
		time.Sleep(59 * time.Second)
		for _, k := range keys {
			use(k)
		}
		time.Sleep(time.Second)
		for _, k := range keys {
			release, code, after := s.Admit(k, "responses")
			if release != nil {
				release()
			}
			if code != "rate_limit_exceeded" || after != 59 {
				t.Errorf("key=%s code=%q retry-after=%d", k.ID, code, after)
			}
		}
	})
}
