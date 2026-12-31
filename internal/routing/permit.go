package routing

import (
	"time"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
)

func (s *State) Authority(snap *Snapshot, original *Key, plan *Route, tier string) (*Key, *Route, string) {
	if snap == nil {
		return nil, nil, "configuration_unavailable"
	}
	k := snap.Resolve(original)
	if k == nil {
		return nil, nil, "invalid_api_key"
	}
	if k.Quota != nil && (original.Quota == nil || original.Quota.Cmp(k.Quota) > 0 || s.QuotaExhausted(k)) {
		return nil, nil, "insufficient_quota"
	}
	route := snap.Routes[[2]string{plan.Operation, plan.Model}]
	if route == nil || route.ModelID != plan.ModelID || route.Rule != plan.Rule {
		return nil, nil, "model_not_found"
	}
	if _, err := route.Policy.ValidateTier(tier); err != nil {
		return nil, nil, "permission_denied"
	}
	return k, route, ""
}
func (r *Route) Target(k *Key, c *Candidate, client clientinfo.Client) (*Candidate, string) {
	for _, v := range r.Candidates {
		if v.Identity() != c.Identity() {
			continue
		}
		if reason := k.Exclusion(v, client); reason != "" {
			return nil, reason
		}
		if v.since == c.since && v.sameTarget(c) {
			return v, ""
		}
	}
	return nil, "unauthorized"
}
func (l *Lease) Funding(c *Candidate, k *Key) (time.Time, string) {
	s := l.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if k.Quota != nil && s.used[k.ID] != nil && s.used[k.ID].Cmp(k.Quota) >= 0 {
		return time.Time{}, "insufficient_quota"
	}
	bound := l.PickReason == "resume" || l.PickReason == "strict" || l.PickReason == "affinity"
	d := s.decisionFor(c, time.Now(), bound, l)
	if !d.allowed(bound) || d.FundingKind != l.Decision.FundingKind {
		return time.Time{}, "no_healthy_channel"
	}
	return d.validUntil, ""
}
func (r *Runtime) Confirm(s *Snapshot, deadlines ...time.Time) (bool, bool) {
	r.gate.Lock()
	defer r.gate.Unlock()
	if s == nil || r.switching != nil || r.view() != s {
		return false, true
	}
	now := time.Now()
	for _, d := range deadlines {
		if !d.IsZero() && !now.Before(d) {
			return false, false
		}
	}
	return true, false
}

func (v *Candidate) sameTarget(c *Candidate) bool {
	return v.Identity() == c.Identity() &&
		v.Operation == c.Operation &&
		v.TargetOperation == c.TargetOperation &&
		v.ChannelPolicy == c.ChannelPolicy &&
		v.Provider == c.Provider &&
		v.Channel == c.Channel &&
		v.Group == c.Group &&
		v.Access == c.Access &&
		v.Credential == c.Credential &&
		v.CredentialRevision == c.CredentialRevision &&
		v.OAuthAccount == c.OAuthAccount && v.OAuthUser == c.OAuthUser && v.Secret == c.Secret &&
		v.Auth == c.Auth &&
		v.Header == c.Header &&
		v.Base == c.Base &&
		v.Transport == c.Transport &&
		v.proxyHash == c.proxyHash &&
		v.executionHash == c.executionHash &&
		v.AllowExtraCredits == c.AllowExtraCredits &&
		v.quotaThreshold == c.quotaThreshold
}
