package routing

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/general"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
)

type classifiedProvider struct{ providertest.Provider }

func (classifiedProvider) ClassifyError(_ int, kind string, _ http.Header) string { return kind }

func quotaRuntime() (*Runtime, *Candidate) {
	c := &Candidate{ID: "c", Credential: "one", Auth: "oauth", Provider: "codex", Model: "wire", Operation: "responses", AllowExtraCredits: true, Group: "g", Weight: 1}
	rt := new(Runtime)
	snap := &Snapshot{Routes: map[[2]string]*Route{{"responses", "alias"}: {Operation: c.Operation, Candidates: []*Candidate{c}}}}
	snap.Settings.Health.Cooldown = 60
	rt.publish(snap)
	return rt, c
}

func TestRepeatedQuotaFailureStopsCredits(t *testing.T) {
	rt, c := quotaRuntime()
	q := backupQuota()
	q.Limits[0].UsedRatio = new("0.50")
	rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95)
	pick := func() *Lease {
		return rt.State().Pick(rt.Current().Routes[[2]string{"responses", "alias"}], &Key{Groups: []string{"g"}}, nil, Preference{Stream: true})
	}
	for _, want := range []string{"subscription", "extra_credits"} {
		l := pick()
		if l == nil || l.Decision.FundingKind != want {
			t.Fatalf("want %s, got %+v", want, l)
		}
		rt.ObserveFailure(t.Context(), nil, false, l.Candidate, l.Decision, classifiedProvider{}, 429, "quota", nil)
		l.Release()
	}
	if l := pick(); l != nil {
		t.Fatalf("third request got %+v", l.Decision)
	}
}

func TestCreditsFallbackRejected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, c := quotaRuntime()
		q := backupQuota()
		q.Limits[0].UsedRatio = new("1")
		assess := func() Decision { return rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95) }
		d := assess()
		if d.FundingKind != "extra_credits" || !d.allowed(false) {
			t.Fatal(d)
		}
		rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, "subscription", nil)
		time.Sleep(time.Second)
		q.ObservedAt = time.Now()
		q.Balances[0].Remaining = new("10")
		if d = assess(); d.Reason != "credits_path_rejected" || d.allowed(false) {
			t.Fatal(d)
		}
		time.Sleep(59 * time.Second)
		if d = assess(); d.FundingKind != "extra_credits" || !d.allowed(false) {
			t.Fatal(d)
		}
	})
}

func TestExplicitCreditsExhausted(t *testing.T) {
	rt, c := quotaRuntime()
	q := backupQuota()
	q.Limits[0].UsedRatio = new("0.50")
	assess := func() Decision { return rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95) }
	rt.ObserveFailure(t.Context(), nil, false, c, assess(), classifiedProvider{}, 429, "credits", nil)
	if d := assess(); d.FundingKind != "subscription" || !d.allowed(false) {
		t.Fatal(d)
	}
	q.Limits[0].UsedRatio = new("0.96")
	if d := assess(); d.Reason != "threshold" || d.allowed(false) {
		t.Fatal(d)
	}
	q.Limits[0].UsedRatio = new("1")
	q.Balances[0].Remaining = new("10")
	if d := assess(); d.Reason != "credits" {
		t.Fatal(d)
	}
	q.ObservedAt = time.Now().Add(time.Second)
	q.Balances[0].Remaining = new("1.00")
	if d := assess(); d.Reason != "credits" {
		t.Fatal(d)
	}
	q.Balances[0].Remaining = new("1.01")
	if d := assess(); d.FundingKind != "extra_credits" || !d.allowed(false) {
		t.Fatal(d)
	}
}

func TestQuotaCooldownHonorsRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, c := quotaRuntime()
		c.AllowExtraCredits = false
		q := backupQuota()
		q.Limits[0].UsedRatio = new("0.50")
		reset := time.Now().Add(10 * time.Minute)
		q.Limits[0].Period.ResetAt = &reset
		assess := func() Decision { return rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95) }
		d := assess()
		rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, "quota", http.Header{"Retry-After": {"120"}})
		time.Sleep(time.Minute)
		q.ObservedAt = time.Now()
		if d = assess(); d.Reason != "subscription" || d.RetryAt == nil || time.Until(*d.RetryAt) != time.Minute {
			t.Fatal(d)
		}
		time.Sleep(time.Minute)
		if d = assess(); !d.allowed(false) {
			t.Fatal(d)
		}
		rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, "quota", nil)
		if d = assess(); d.RetryAt == nil || !d.RetryAt.Equal(reset) {
			t.Fatal(d)
		}
		time.Sleep(time.Second)
		q.ObservedAt = time.Now()
		if d = assess(); !d.allowed(false) {
			t.Fatal(d)
		}
	})
}

func TestUnmeteredProviderPassiveCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, c := quotaRuntime()
		q := backupQuota()
		q.Limits[0].UsedRatio = new("1")
		q.Balances[0].Remaining = new("0")
		assess := func() Decision { return rt.ProbeDecision(c, general.Provider{}, q, time.Now().Add(time.Hour), 95) }
		for _, auth := range []string{"oauth", "bearer"} {
			c.Auth = auth
			if d := assess(); d.Reason != "unmetered" || !d.allowed(false) || d.FundingKind != "" {
				t.Fatal(auth, d)
			}
		}
		rt.ObserveFailure(t.Context(), nil, false, c, assess(), classifiedProvider{}, 429, "quota", nil)
		if d := assess(); d.Reason != "upstream_quota" || d.allowed(false) {
			t.Fatal(d)
		}
		time.Sleep(time.Minute)
		if d := assess(); !d.allowed(false) {
			t.Fatal(d)
		}
	})
}

func TestQuotaReaderRequiresFreshSnapshot(t *testing.T) {
	rt, c := quotaRuntime()
	for _, fresh := range []time.Time{{}, time.Now().Add(-time.Minute)} {
		d := rt.ProbeDecision(c, providertest.Provider{}, backupQuota(), fresh, 95)
		if d.State != "unknown" || d.Reason != "quota_unknown" {
			t.Fatal(d)
		}
	}
}

func TestExpiredBalanceCannotClearAnotherSourceRejection(t *testing.T) {
	rt, c := quotaRuntime()
	q := backupQuota()
	q.Limits[0].UsedRatio = new("1")
	q.Funding = append(q.Funding, provider.FundingSource{Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"bonus"}})
	q.Balances = append(q.Balances, provider.Balance{ID: "bonus", Remaining: new("1")})
	d := rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95)
	rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, "credits", nil)
	q.ObservedAt = time.Now().Add(time.Second)
	q.Balances[1].ExpiresAt = new(time.Now())
	q.Balances[1].Remaining = new("2")
	if d = rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95); d.Reason != "credits" {
		t.Fatal(d)
	}
}

func TestAmbiguousQuotaWindowsUseDefaultCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, c := quotaRuntime()
		c.AllowExtraCredits = false
		q := backupQuota()
		q.Limits[0].UsedRatio = new("0.5")
		q.Limits[0].Period.ResetAt = new(time.Now().Add(time.Hour))
		q.Limits = append(q.Limits, provider.Limit{ID: "week", State: "available", Period: provider.Period{ResetAt: new(time.Now().Add(24 * time.Hour))}})
		q.Funding[0].LimitIDs = append(q.Funding[0].LimitIDs, "week")
		d := rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95)
		rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, "subscription", nil)
		if d = rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95); d.RetryAt == nil || time.Until(*d.RetryAt) != time.Minute {
			t.Fatal(d)
		}
	})
}

func TestModelRejectionRequiresAllMatchingWindowsRecovered(t *testing.T) {
	rt, c := quotaRuntime()
	q := backupQuota()
	d := rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95)
	rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, "model", nil)
	q.ObservedAt = time.Now().Add(time.Second)
	q.Limits[0].Scope.Models = []string{c.Model}
	q.Limits = append(q.Limits, provider.Limit{ID: "week", State: "exhausted", Scope: q.Limits[0].Scope})
	q.Funding[0].LimitIDs = append(q.Funding[0].LimitIDs, "week")
	if d = rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95); d.Reason != "model" {
		t.Fatal(d)
	}
}

func TestCreditsRecoveryUsesBalanceAtRejection(t *testing.T) {
	for _, kind := range []string{"credits", "quota"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt, c := quotaRuntime()
				publish := func(amount, used string) *Candidate {
					time.Sleep(time.Second)
					next := *c
					q := backupQuota()
					q.Limits[0].UsedRatio = new(used)
					q.Balances[0].Remaining = new(amount)
					next.budget = newBudget(classifiedProvider{}, q, time.Now().Add(time.Hour), true, 95, next.Model, next.Operation)
					snap := *rt.Current()
					snap.Routes = map[[2]string]*Route{{"responses", "alias"}: {Operation: next.Operation, Candidates: []*Candidate{&next}}}
					rt.publish(&snap)
					return &next
				}
				sent := publish("1", "1")
				lease := rt.State().Pick(rt.Current().Routes[[2]string{"responses", "alias"}], &Key{Groups: []string{"g"}}, nil, Preference{Stream: true})
				if lease == nil || lease.Candidate != sent || lease.Decision.FundingKind != "extra_credits" {
					t.Fatal(lease)
				}
				publish("2", "0.50")
				rt.ObserveFailure(t.Context(), nil, false, lease.Candidate, lease.Decision, classifiedProvider{}, 429, kind, nil)
				lease.Release()
				publish("2.00", "1")
				if d := rt.ChannelDecisions(c.Channel)[0]; d.Reason != "credits" || d.State != "cooling" {
					t.Fatal(d)
				}
				publish("3", "1")
				if d := rt.ChannelDecisions(c.Channel)[0]; d.FundingKind != "extra_credits" || d.State != "available" {
					t.Fatal(d)
				}
			})
		})
	}
}

func TestDrainingBalanceRecoveryStaysWithItsSource(t *testing.T) {
	rt, c := quotaRuntime()
	q := backupQuota()
	expiry := time.Now().Add(time.Minute)
	q.Balances = append(q.Balances, provider.Balance{ID: "bonus", Remaining: new("1"), ExpiresAt: &expiry})
	q.Limits = append(q.Limits, provider.Limit{ID: "cap", State: "available", UsedRatio: new("0.99")})
	q.Funding = append(q.Funding, provider.FundingSource{Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"bonus"}, LimitIDs: []string{"cap"}})
	assess := func() Decision { return rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95) }
	d := assess()
	if d.Reason != "credits_backup" {
		t.Fatal(d)
	}
	rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, "credits", nil)
	q.ObservedAt = time.Now().Add(time.Second)
	q.Balances[1].Remaining = new("2")
	if d = assess(); d.Reason != "threshold" || d.allowed(false) {
		t.Fatal(d)
	}
	q.Limits[0].UsedRatio = new("1")
	if d = assess(); d.allowed(false) {
		t.Fatal(d)
	}
	bound := rt.State().Pick(rt.Current().Routes[[2]string{"responses", "alias"}], &Key{Groups: []string{"g"}}, nil, Preference{Stream: true, Candidate: c.Identity()})
	if bound == nil || bound.Decision.State != "draining" || !bound.Decision.validUntil.Equal(expiry) {
		t.Fatal(bound)
	}
	bound.Release()
	q.Limits[0].UsedRatio = new("0.96")
	q.Limits[1].UsedRatio = new("0.50")
	if d = assess(); d.Reason != "credits_backup" || !d.validUntil.Equal(expiry) {
		t.Fatal(d)
	}
}

func TestRecoveredCreditsUseNewRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, c := quotaRuntime()
		q := backupQuota()
		q.Limits[0].UsedRatio = new("1")
		assess := func() Decision { return rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95) }
		rt.ObserveFailure(t.Context(), nil, false, c, assess(), classifiedProvider{}, 429, "credits", nil)
		time.Sleep(time.Second)
		q.ObservedAt = time.Now()
		q.Balances[0].Remaining = new("2")
		d := assess()
		if !d.allowed(false) || d.FundingKind != "extra_credits" {
			t.Fatal(d)
		}
		rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, "credits", http.Header{"Retry-After": {"1"}})
		if d = assess(); d.Reason != "credits" || d.RetryAt == nil || time.Until(*d.RetryAt) != time.Second {
			t.Fatal(d)
		}
		time.Sleep(time.Second)
		if d = assess(); !d.allowed(false) {
			t.Fatal(d)
		}
	})
}

func TestBoundCreditsUseNewRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, c := quotaRuntime()
		q := backupQuota()
		q.Limits[0].UsedRatio = new("1")
		q.Limits = append(q.Limits, provider.Limit{ID: "cap", State: "available", UsedRatio: new("0.50")})
		q.Funding[1].LimitIDs = []string{"cap"}
		assess := func() Decision { return rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95) }
		rt.ObserveFailure(t.Context(), nil, false, c, assess(), classifiedProvider{}, 429, "credits", nil)
		time.Sleep(time.Second)
		q.ObservedAt = time.Now()
		q.Balances[0].Remaining = new("2")
		q.Limits[1].UsedRatio = new("0.99")
		if d := assess(); d.allowed(false) {
			t.Fatal(d)
		}
		pick := func() *Lease {
			return rt.State().Pick(rt.Current().Routes[[2]string{"responses", "alias"}], &Key{Groups: []string{"g"}}, nil, Preference{Stream: true, Candidate: c.Identity()})
		}
		l := pick()
		if l == nil || l.Decision.State != "draining" || l.Decision.FundingKind != "extra_credits" {
			t.Fatal(l)
		}
		rt.ObserveFailure(t.Context(), nil, false, c, l.Decision, classifiedProvider{}, 429, "credits", http.Header{"Retry-After": {"1"}})
		l.Release()
		if d := assess(); d.RetryAt == nil || time.Until(*d.RetryAt) != time.Second {
			t.Fatal(d)
		}
		time.Sleep(time.Second)
		if d := assess(); d.allowed(false) {
			t.Fatal(d)
		}
		if l = pick(); l == nil {
			t.Fatal("bound session blocked after Retry-After")
		}
		l.Release()
	})
}

func TestRenewedRejectionPreservesMandatoryDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, c := quotaRuntime()
		q := backupQuota()
		q.Limits[0].UsedRatio = new("1")
		assess := func() Decision { return rt.ProbeDecision(c, classifiedProvider{}, q, time.Now().Add(time.Hour), 95) }
		d := assess()
		reject := func(kind, seconds string) {
			rt.ObserveFailure(t.Context(), nil, false, c, d, classifiedProvider{}, 429, kind, http.Header{"Retry-After": {seconds}})
		}
		reject("credits", "10")
		reject("credits", "1")
		if got := assess(); got.RetryAt == nil || time.Until(*got.RetryAt) != 10*time.Second {
			t.Fatal(got)
		}
		reject("subscription", "")
		reject("subscription", "1")
		if got := assess(); got.Reason != "credits_path_rejected" || got.RetryAt == nil || time.Until(*got.RetryAt) != time.Minute {
			t.Fatal(got)
		}
	})
}
func TestCooldownAccountScope(t *testing.T) {
	old := Candidate{Credential: "shared", Auth: "bearer", Secret: "original", Operation: "responses", Model: "m"}
	next := old
	next.CredentialRevision = "new"
	if !next.SameResource(&old, "rate_limit") {
		t.Fatal("metadata edit cleared cooldown")
	}
	next.Secret = "replacement"
	if next.SameResource(&old, "rate_limit") {
		t.Fatal("replacement inherited cooldown")
	}
	old.Auth = "oauth"
	next.Auth = "oauth"
	if !next.SameResource(&old, "rate_limit") {
		t.Fatal("token refresh cleared account cooldown")
	}
	next.Provider = "another"
	if next.SameResource(&old, "rate_limit") {
		t.Fatal("different provider inherited cooldown")
	}
}

func (r *Runtime) publish(s *Snapshot) {
	if r.reconcile != nil {
		r.reconcile(s)
	}
	r.active.Store(s)
}
