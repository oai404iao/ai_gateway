package routing

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/general"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
)

func TestScopedWindows(t *testing.T) {
	now := time.Date(2026, 1, 4, 12, 0, 0, 0, time.UTC)
	firstUse := now.Add(-4 * time.Hour)
	hour := firstUse.Add(5 * time.Hour)
	week := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	month := time.Date(2026, 1, 18, 4, 0, 0, 0, time.UTC)
	scope := provider.Scope{Kind: "workspace"}
	q := provider.QuotaSnapshot{Limits: []provider.Limit{
		{ID: "5h", Scope: scope, Period: provider.Period{Kind: "rolling", Start: &firstUse, DurationSeconds: new(int64(18000)), ResetAt: &hour}, State: "exhausted"},
		{ID: "utc-week", Scope: scope, Period: provider.Period{Kind: "calendar", ResetAt: &week}, State: "exhausted"},
		{ID: "month", Scope: scope, Period: provider.Period{Kind: "billing_cycle", ResetAt: &month}, State: "available"},
	}, Funding: []provider.FundingSource{{ID: "go", Kind: "subscription", Availability: "available", LimitIDs: []string{"5h", "utc-week", "month"}}}}
	decide := func(model, op string) Decision {
		return newBudget(providertest.Provider{}, q, month, false, 95, model, op).decide(now, false)
	}
	d := decide("opus", "responses")
	if d.State != "exhausted" || d.RetryAt == nil || !d.RetryAt.Equal(week) {
		t.Fatal(d)
	}
	q.Limits[0].State = "available"
	q.Limits[1].Scope = provider.Scope{MeteredLimitName: "premium", Models: []string{"opus"}, Operations: []string{"responses"}}
	if decide("opus", "responses").State != "exhausted" || decide("opus", "responses-ws").State != "available" || decide("sonnet", "responses").State != "available" {
		t.Fatal("model group or operation leaked")
	}
	q.Limits[2].UsedRatio = new("0.95")
	if decide("sonnet", "responses").State != "draining" {
		t.Fatal("global window ignored")
	}
}

func TestChannelCredits(t *testing.T) {
	now := time.Now()
	fresh := now.Add(time.Hour)
	q := provider.QuotaSnapshot{Funding: []provider.FundingSource{
		{ID: "cash", Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"cash"}, LimitIDs: []string{"cap"}},
		{ID: "plan", Kind: "subscription", Availability: "available"}},
		Limits: []provider.Limit{{ID: "cap", State: "available"}}, Balances: []provider.Balance{{ID: "cash", Remaining: new("0.00000000000000001")}}}
	decide := func(allow, bound bool) Decision {
		return newBudget(providertest.Provider{}, q, fresh, allow, 95, "wire", "responses").decide(now, bound)
	}
	for _, allow := range []bool{false, true} {
		if d := decide(allow, false); d.FundingKind != "subscription" || !d.allowed(false) {
			t.Fatal(d)
		}
	}
	q.Funding[1].Availability = "draining"
	if decide(true, false).allowed(false) || !decide(false, true).allowed(true) {
		t.Fatal("draining bypassed")
	}
	q.Funding[1].Availability = "exhausted"
	if decide(false, false).allowed(false) {
		t.Fatal("unauthorized fallback")
	}
	for _, tc := range []struct {
		balance provider.Balance
		ok      bool
	}{
		{q.Balances[0], true}, {provider.Balance{Unlimited: new(true)}, true}, {provider.Balance{HasCredits: new(true)}, true},
		{provider.Balance{}, false}, {provider.Balance{Remaining: new("0"), Unlimited: new(true)}, false}, {provider.Balance{Remaining: new("1"), HasCredits: new(false)}, false}, {provider.Balance{Remaining: new("2"), ExpiresAt: &now}, false},
	} {
		q.Balances[0] = tc.balance
		q.Balances[0].ID = "cash"
		if d := decide(true, false); d.allowed(false) != tc.ok || tc.ok && d.FundingKind != "extra_credits" {
			t.Fatal(tc, d)
		}
	}
	q.Balances[0].ExpiresAt = nil
	q.Limits[0].RemainingPercent = new("0")
	if decide(true, false).allowed(false) {
		t.Fatal("cap ignored")
	}
	fresh = now
	if d := decide(true, false); d.State != "unknown" {
		t.Fatal(d)
	}
}

func TestUnmeteredKey(t *testing.T) {
	d := newBudget(general.Provider{}, provider.QuotaSnapshot{}, time.Time{}, false, 0, "wire", "responses").decide(time.Now(), false)
	if d.State != "available" || d.FundingKind != "" {
		t.Fatal(d)
	}
}

func TestChannelDecisionScope(t *testing.T) {
	now := time.Now()
	until := now.Add(time.Minute)
	q := provider.QuotaSnapshot{Balances: []provider.Balance{{ID: "cash", HasCredits: new(true)}}, Funding: []provider.FundingSource{{Kind: "subscription", Availability: "available"}, {Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"cash"}}}}
	c := func(channel, cred, model string, allow bool) *Candidate {
		return &Candidate{Channel: channel, Credential: cred, Model: model, Operation: "responses", AllowExtraCredits: allow, budget: newBudget(providertest.Provider{}, q, until, allow, 95, model, "responses")}
	}
	a := c("a", "one", "wire", false)
	b := c("b", "one", "wire", true)
	peer := c("peer", "two", "wire", true)
	other := c("other", "one", "other", true)
	var rt Runtime
	rt.publish(&Snapshot{Routes: map[[2]string]*Route{{"responses", "alias"}: {Operation: "responses", Candidates: []*Candidate{a, b, peer, other}}}})
	expect := func(channel, state, source string) {
		t.Helper()
		d := rt.ChannelDecisions(channel)
		if len(d) != 1 || d[0].State != state || d[0].FundingKind != source {
			t.Fatalf("%s: %+v", channel, d)
		}
	}
	expect("a", "available", "subscription")
	expect("b", "available", "subscription")
	rt.State().block(a, "subscription", until, time.Time{})
	expect("a", "cooling", "subscription")
	expect("b", "available", "extra_credits")
	expect("peer", "available", "subscription")
	rt.State().block(b, "model", until, time.Time{})
	expect("b", "cooling", "")
	expect("other", "available", "extra_credits")
	rt.State().block(other, "spend_cap", until, time.Time{})
	expect("other", "cooling", "subscription")
	expect("peer", "available", "subscription")
	if rt.State().Stats(rt.Current()).Cooling != 0 {
		t.Fatal("quota recorded as network failure")
	}
}

func TestFreshObservationSupersedesOnlyReportedCooldowns(t *testing.T) {
	var rt Runtime
	until := time.Now().Add(time.Hour)
	q := provider.QuotaSnapshot{ObservedAt: time.Now().Add(-time.Minute), Funding: []provider.FundingSource{{Kind: "subscription", Availability: "available"}, {Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"cash"}}}, Balances: []provider.Balance{{ID: "cash", Remaining: new("1")}}}
	c := &Candidate{Credential: "one", Operation: "responses", Model: "wire", Auth: "oauth", AllowExtraCredits: true}
	assess := func(want string) {
		t.Helper()
		d := rt.ProbeDecision(c, providertest.Provider{}, q, until, 95)
		if d.Reason != want {
			t.Fatalf("want %s, got %+v", want, d)
		}
	}
	assess("funding")
	rt.State().block(c, "subscription", until, time.Time{})
	rt.State().block(c, "spend_cap", until, time.Time{})
	assess("subscription")
	q.ObservedAt = time.Now().Add(time.Second)
	assess("funding")
	q.Funding[0].Availability = "exhausted"
	assess("spend_cap")
	q.Limits = []provider.Limit{{ID: "cap", State: "available"}}
	q.Funding[1].LimitIDs = []string{"cap"}
	assess("funding")
	rt.State().block(c, "model", until, time.Time{})
	q.ObservedAt = q.ObservedAt.Add(time.Second)
	assess("model")
	q.Limits = append(q.Limits, provider.Limit{ID: "wire-cap", State: "available", Scope: provider.Scope{Models: []string{"wire"}}})
	q.Funding[0].LimitIDs = []string{"wire-cap"}
	assess("funding")
	rt.State().block(c, "rate_limit", until, time.Time{})
	q.ObservedAt = q.ObservedAt.Add(time.Second)
	assess("rate_limit")
}

func TestDrainingWithCreditsBackup(t *testing.T) {
	now := time.Now()
	q := backupQuota()
	d := newBudget(providertest.Provider{}, q, now.Add(time.Hour), true, 95, "wire", "responses").decide(now, false)
	if !d.allowed(false) || d.FundingKind != "subscription" || d.Reason != "credits_backup" {
		t.Fatal(d)
	}
}

func backupQuota() provider.QuotaSnapshot {
	return provider.QuotaSnapshot{ObservedAt: time.Now(), Funding: []provider.FundingSource{
		{Kind: "subscription", Availability: "available", LimitIDs: []string{"plan"}},
		{Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"cash"}},
	}, Limits: []provider.Limit{{ID: "plan", State: "available", UsedRatio: new("0.96")}}, Balances: []provider.Balance{{ID: "cash", Remaining: new("1")}}}
}

func TestDrainingBackupRequirements(t *testing.T) {
	now := time.Now()
	q := backupQuota()
	expect := func(allow, bound bool, state, kind, reason string) {
		t.Helper()
		d := newBudget(providertest.Provider{}, q, now.Add(time.Hour), allow, 95, "wire", "responses").decide(now, bound)
		if d.State != state || d.FundingKind != kind || d.Reason != reason {
			t.Fatalf("want %s/%s/%s, got %+v", state, kind, reason, d)
		}
	}
	expect(false, false, "draining", "subscription", "threshold")
	expect(true, true, "draining", "subscription", "threshold")
	q.Balances[0].ExpiresAt = &now
	expect(true, false, "draining", "subscription", "threshold")
	q.Balances[0].ExpiresAt = nil
	q.Balances[0].Scope.Models = []string{"other"}
	expect(true, false, "draining", "subscription", "threshold")
	q.Balances[0].Scope = provider.Scope{Operations: []string{"responses-ws"}}
	expect(true, false, "draining", "subscription", "threshold")
	q.Balances[0].Scope = provider.Scope{}
	q.Funding[1].LimitIDs = []string{"cap"}
	q.Limits = append(q.Limits, provider.Limit{ID: "cap", State: "available", UsedRatio: new("0.99")})
	expect(true, false, "draining", "subscription", "threshold")
	q.Limits[1].State = "exhausted"
	expect(true, false, "draining", "subscription", "threshold")
	q.Limits[1].State = "available"
	q.Limits[1].UsedRatio = nil
	q.Balances[0].Remaining = new("0")
	expect(true, false, "draining", "subscription", "threshold")
	q.Limits[0].UsedRatio = new("0.50")
	expect(false, false, "available", "subscription", "funding")
	q.Limits[0].UsedRatio = new("1")
	expect(true, false, "exhausted", "subscription", "limit")
	q.Balances[0].Remaining = nil
	q.Balances[0].Unlimited = new(true)
	expect(true, false, "available", "extra_credits", "funding")
	expect(false, false, "exhausted", "subscription", "limit")
	q.Balances[0].ExpiresAt = &now
	expect(true, false, "exhausted", "subscription", "limit")
}

func TestDrainingBackupExpiresBeforeDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, c := quotaRuntime()
		q := backupQuota()
		expiry := time.Now().Add(time.Minute)
		q.Balances[0].ExpiresAt = &expiry
		rt.ProbeDecision(c, providertest.Provider{}, q, time.Now().Add(time.Hour), 95)
		route := rt.Current().Routes[[2]string{"responses", "alias"}]
		key := &Key{Groups: []string{"g"}}
		l := rt.State().Pick(route, key, nil, Preference{Stream: true})
		if l == nil || !l.Valid() || l.Decision.Reason != "credits_backup" {
			t.Fatal(l)
		}
		time.Sleep(time.Minute)
		if l.Valid() {
			t.Fatal("expired backup usable")
		}
		l.Release()
		if rt.State().Pick(route, key, nil, Preference{Stream: true}) != nil {
			t.Fatal("new session bypassed threshold")
		}
		bound := rt.State().Pick(route, key, nil, Preference{Stream: true, Candidate: c.Identity()})
		if bound == nil || !bound.Valid() || bound.Decision.FundingKind != "subscription" || bound.Decision.Reason != "threshold" {
			t.Fatal(bound)
		}
		bound.Release()
	})
}

func TestQuotaSourcePreference(t *testing.T) {
	now := time.Now()
	q := backupQuota()
	decide := func() Decision {
		return newBudget(providertest.Provider{}, q, now.Add(time.Hour), true, 95, "wire", "responses").decide(now, false)
	}
	q.Funding = append(q.Funding, provider.FundingSource{Kind: "subscription", Availability: "available"})
	if d := decide(); d.Reason != "funding" || d.FundingKind != "subscription" {
		t.Fatal(d)
	}
	q.Funding = q.Funding[:2]
	q.Funding[0].Availability = "unknown"
	if d := decide(); d.State != "unknown" {
		t.Fatal(d)
	}
	q.Funding = q.Funding[1:]
	if d := decide(); d.FundingKind != "extra_credits" || !d.allowed(false) {
		t.Fatal(d)
	}
	q.Balances[0].ExpiresAt = &now
	if d := decide(); d.Reason != "balance_expired" || d.allowed(false) {
		t.Fatal(d)
	}
}
