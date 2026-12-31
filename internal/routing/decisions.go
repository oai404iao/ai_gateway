package routing

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func (r *Runtime) State() *State {
	if s := r.state.Load(); s != nil {
		return s
	}
	r.state.CompareAndSwap(nil, NewState())
	return r.state.Load()
}

type ChannelDecision struct {
	Model     string `json:"model"`
	Operation string `json:"operation"`
	Decision
}

func (r *Runtime) ChannelDecisions(channelID string) []ChannelDecision {
	out := []ChannelDecision{}
	snap := r.Current()
	if snap == nil {
		return out
	}
	s := r.State()
	s.mu.Lock()
	now := time.Now()
	seen := map[[2]string]bool{}
	for _, route := range snap.Routes {
		for _, c := range route.Candidates {
			k := [2]string{c.UpstreamOperation(), c.Model}
			if c.Channel != channelID || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, ChannelDecision{c.Model, c.UpstreamOperation(), s.decision(c, now, false)})
		}
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b ChannelDecision) int {
		return cmp.Or(cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.Model, b.Model))
	})
	return out
}

type cooldown struct {
	Decision
	since, mandatoryUntil time.Time
	cash                  map[string]credit
}

// Only a fresh observation made after the rejection can supersede that resource's cooldown.
func (d cooldown) superseded(b *budget, now time.Time, src *source, bound bool) bool {
	if now.Before(d.mandatoryUntil) || b == nil || !now.Before(b.freshUntil) || !b.observedAt.After(d.since) {
		return false
	}
	switch d.Reason {
	case "model":
		_, reported := b.windows["model"]
		return reported && !b.modelBlocked
	case "subscription":
		return slices.ContainsFunc(b.sources, func(plan source) bool {
			return plan.FundingKind == "subscription" && plan.allowed(true) && now.Before(plan.validUntil)
		})
	case "credits", "spend_cap":
		recovered := func(cash source) bool {
			if cash.FundingKind != "extra_credits" || !cash.allowed(bound) || !now.Before(cash.validUntil) {
				return false
			}
			if d.Reason == "spend_cap" {
				return cash.capReported
			}
			return slices.ContainsFunc(cash.balances, func(id string) bool {
				old, known := d.cash[id]
				return known && b.cash[id].recoveredFrom(old)
			})
		}
		if src != nil {
			return recovered(*src)
		}
		// When merging refusals, a recovered route starts a new cooldown.
		return slices.ContainsFunc(b.sources, recovered)
	default:
		return false
	}
}

func creditBlock(blocks []cooldown, b *budget, now time.Time, src *source, bound bool) Decision {
	var active Decision
	for _, d := range blocks {
		if d.RetryAt == nil || !now.Before(*d.RetryAt) || d.superseded(b, now, src, bound) {
			continue
		}
		if d.Reason == "credits_path_rejected" || active.RetryAt == nil || d.RetryAt.After(*active.RetryAt) {
			active = d.Decision
		}
	}
	return active
}

type AccountKey struct {
	provider, credential, auth, account, user string
	secret                                    [32]byte
}

func (c *Candidate) AccountKey() AccountKey {
	k := AccountKey{provider: c.Provider, credential: cmp.Or(c.Credential, c.ID), auth: c.Auth}
	if c.Auth == "oauth" {
		k.account, k.user = c.OAuthAccount, c.OAuthUser
	} else if c.Secret != "" {
		k.secret = sha256.Sum256([]byte(c.Secret))
	}
	return k
}

type block struct {
	AccountKey
	model, operation, revision, kind string
}

func (c *Candidate) block(kind string) block {
	k := block{AccountKey: c.AccountKey(), kind: kind}
	switch kind {
	case "rate_limit":
		k.operation = c.UpstreamOperation()
		k.model = c.Model
	case "model":
		k.model = c.Model
	case "auth":
		k.revision = c.CredentialRevision
	}
	return k
}

func (s *State) decision(c *Candidate, now time.Time, bound bool) Decision {
	return s.decisionFor(c, now, bound, nil)
}
func (s *State) decisionFor(c *Candidate, now time.Time, bound bool, owner *Lease) Decision {
	if c.scriptUnavailable {
		return Decision{State: "unavailable", Reason: "script_load"}
	}
	if !c.TokenExpiry.IsZero() && !now.Before(c.TokenExpiry) {
		return Decision{State: "expired", Reason: "auth"}
	}
	for dim, key := range c.keys() {
		h := s.breakers[key]
		if h != nil && (h.probe != nil && h.probe != owner || now.Before(h.until)) {
			until := h.until
			reason := dimensions[dim] + "_cooling"
			if h.probe != nil {
				reason = dimensions[dim] + "_half_open"
			}
			return Decision{State: "cooling", Reason: "health", RetryAt: &until, exclusion: reason}
		}
	}
	if len(s.cooldowns) == 0 {
		return c.budget.decide(now, bound)
	}
	active := func(kind string) Decision {
		d := s.cooldowns[c.block(kind)]
		if d.RetryAt != nil && now.Before(*d.RetryAt) && !d.superseded(c.budget, now, nil, false) {
			return d.Decision
		}
		return Decision{}
	}
	for _, kind := range []string{"auth", "model", "rate_limit", "upstream_quota"} {
		if d := active(kind); d.State != "" {
			return d
		}
	}
	return c.budget.resolve(now, bound, active("subscription"),
		s.cooldowns[c.block("credits")], s.cooldowns[c.block("spend_cap")], s.cooldowns[c.block("credits_path_rejected")])
}

func (l *Lease) ValidUntil() time.Time {
	until := l.Decision.validUntil
	if until.IsZero() || !l.TokenExpiry.IsZero() && l.TokenExpiry.Before(until) {
		return l.TokenExpiry
	}
	return until
}

func (l *Lease) Valid() bool {
	until := l.ValidUntil()
	return until.IsZero() || time.Now().Before(until)
}

func (r *Runtime) ProbeDecision(c *Candidate, p provider.Provider, q provider.QuotaSnapshot, fresh time.Time, threshold int) Decision {
	c.budget = newBudget(p, q, fresh, c.AllowExtraCredits, threshold, c.Model, c.UpstreamOperation())
	s := r.State()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.decision(c, time.Now(), false)
}

func (s *State) block(c *Candidate, kind string, until, mandatory time.Time) {
	d := Decision{State: "cooling", Reason: kind, RetryAt: &until}
	switch kind {
	case "credits", "spend_cap", "credits_path_rejected":
		d.FundingKind = "extra_credits"
	case "subscription":
		d.FundingKind = kind
	case "auth", "rate_limit", "model", "upstream_quota":
	default:
		return
	}
	key := c.block(kind)
	now := time.Now()
	old := s.cooldowns[key]
	// Retry-After replaces an estimate, never a mandatory wait or a rejected path.
	if mandatory.IsZero() || kind == "credits_path_rejected" {
		if old.RetryAt != nil && old.RetryAt.After(until) && !old.superseded(c.budget, now, nil, false) {
			until = *old.RetryAt
		}
	}
	if old.mandatoryUntil.After(mandatory) {
		mandatory = old.mandatoryUntil
	}
	if mandatory.After(until) {
		until = mandatory
	}
	if c.budget != nil && c.budget.observedAt.After(now) {
		now = c.budget.observedAt
	}
	entry := cooldown{Decision: d, since: now, mandatoryUntil: mandatory}
	if kind == "credits" && c.budget != nil {
		entry.cash = c.budget.cash
	}
	s.cooldowns[key] = entry
}

func (r *Runtime) rejectToken(ctx context.Context, db *sql.DB, sqlite bool, c *Candidate) {
	ctx, cancel := CompletionContext(ctx, 5*time.Second)
	defer cancel()
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	// PostgreSQL rechecks the target row after a lock wait, but the revision subquery can still see the old snapshot.
	_, err := ExecChange(WithRuntime(ctx, r), db, sqlite, `UPDATE oauth_credentials SET reauth_required=TRUE,updated_at=`+now+` WHERE credential_id=$1 AND access_token=$2 AND refresh_generation=$3 AND NOT reauth_required AND refresh_state='idle' AND deleted_at IS NULL
 AND EXISTS (SELECT 1 FROM upstream_credentials WHERE id=$1 AND revision=$4 AND deleted_at IS NULL)`, c.Credential, c.Secret, c.RefreshGeneration, c.CredentialRevision)
	if err != nil {
		slog.Warn("cannot publish upstream authentication rejection", "credential", c.Credential)
	}
}

// A refresh published while the request was in flight predates the rejection.
func (snap *Snapshot) creditBaseline(sent *Candidate) *Candidate {
	for _, route := range snap.Routes {
		for _, current := range route.Candidates {
			if current.UpstreamOperation() != sent.UpstreamOperation() || current.Model != sent.Model || current.block("credits") != sent.block("credits") || current.budget == nil {
				continue
			}
			if sent.budget == nil || current.budget.observedAt.After(sent.budget.observedAt) {
				return current
			}
		}
	}
	return sent
}

func (r *Runtime) ObserveFailure(ctx context.Context, db *sql.DB, sqlite bool, c *Candidate, decision Decision, p provider.Provider, status int, code string, h http.Header) bool {
	kind, _ := r.ObserveRejection(ctx, db, sqlite, c, decision, p, status, code, h)
	return kind != ""
}

func (r *Runtime) ObserveRejection(ctx context.Context, db *sql.DB, sqlite bool, c *Candidate, decision Decision, p provider.Provider, status int, code string, h http.Header) (string, *time.Time) {
	kind := provider.ClassifyError(p, status, code, h)
	if kind == "" {
		return "", nil
	}
	now := time.Now()
	var retry time.Time
	if raw := h.Get("Retry-After"); raw != "" {
		if seconds, err := strconv.ParseUint(raw, 10, 31); err == nil && seconds > 0 {
			retry = now.Add(time.Duration(seconds) * time.Second)
		} else if date, err := http.ParseTime(raw); err == nil && date.After(now) {
			retry = date
		}
	}
	generic := kind == "quota"
	if generic {
		switch decision.FundingKind {
		case "subscription", "extra_credits":
			kind = "subscription"
		default:
			kind = "upstream_quota"
		}
	}
	defaultUntil := retry
	if defaultUntil.IsZero() {
		defaultUntil = now.Add(time.Duration(max(1, r.Current().Settings.Health.Cooldown)) * time.Second)
	}
	until := defaultUntil
	if b := c.budget; retry.IsZero() && b != nil && now.Before(b.freshUntil) {
		if reset := b.windows[kind]; reset != nil && reset.After(now) {
			until = *reset
		}
	}
	creditsFallback := kind == "subscription" && decision.FundingKind == "extra_credits"
	baseline := c
	if kind == "credits" || generic && creditsFallback {
		baseline = r.Current().creditBaseline(c)
	}
	s := r.State()
	s.mu.Lock()
	s.block(baseline, kind, until, retry)
	if generic && creditsFallback {
		s.block(baseline, "credits", defaultUntil, retry)
	} else if creditsFallback {
		s.block(c, "credits_path_rejected", until, retry)
	}
	deadline := s.cooldowns[baseline.block(kind)].RetryAt
	s.mu.Unlock()
	if kind == "auth" && c.Auth == "oauth" {
		r.rejectToken(ctx, db, sqlite, c)
	}
	return kind, deadline
}

func (c *Candidate) SameResource(other *Candidate, kind string) bool {
	return kind != "" && c.block(kind) == other.block(kind)
}
