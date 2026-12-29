package routing

import (
	"math/big"
	"slices"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

type Decision struct {
	State       string     `json:"state"`
	FundingKind string     `json:"funding_kind"`
	Reason      string     `json:"reason"`
	RetryAt     *time.Time `json:"retry_at"`
	validUntil  time.Time
	exclusion   string
}

func (d Decision) allowed(bound bool) bool {
	return d.State == "available" || d.State == "draining" && bound
}

type budget struct {
	observedAt   time.Time
	modelBlocked bool
	freshUntil   time.Time
	sources      []source
	cash         map[string]credit
	windows      map[string]*time.Time
}

type source struct {
	Decision
	balances    []string
	capReported bool
}

type credit struct {
	amount    *big.Rat
	unlimited bool
	available bool
}

func (c credit) recoveredFrom(old credit) bool {
	return c.available && (!old.available || c.unlimited && !old.unlimited ||
		c.amount != nil && old.amount != nil && c.amount.Cmp(old.amount) > 0)
}

// An error without a window ID cannot distinguish multiple matching windows.
func (b *budget) recordWindow(kind string, at *time.Time) {
	if _, seen := b.windows[kind]; seen {
		at = nil
	}
	b.windows[kind] = at
}

func (d *Decision) require(state, reason string, reset *time.Time) {
	switch state {
	case "exhausted":
		if d.State != "exhausted" || reset != nil && (d.RetryAt == nil || reset.After(*d.RetryAt)) {
			d.State, d.Reason, d.RetryAt = state, reason, reset
		}
	case "unknown":
		if d.State != "exhausted" {
			d.State, d.Reason = state, reason
		}
	case "draining":
		if d.State == "available" || d.Reason == "threshold" && reason != "threshold" {
			d.State, d.Reason = state, reason
		}
	}
}

func limitState(l provider.Limit, threshold int) string {
	state := l.State
	check := func(used, capacity *big.Rat) {
		if used.Cmp(capacity) >= 0 {
			state = "exhausted"
			return
		}
		if threshold > 0 && state == "available" && used.Quo(used, capacity).Cmp(big.NewRat(int64(threshold), 100)) >= 0 {
			state = "draining"
		}
	}
	number := func(s *string) *big.Rat { n, _ := new(big.Rat).SetString(*s); return n }
	if l.Remaining != nil && number(l.Remaining).Sign() == 0 {
		return "exhausted"
	}
	if l.RemainingPercent != nil {
		check(new(big.Rat).Sub(big.NewRat(100, 1), number(l.RemainingPercent)), big.NewRat(100, 1))
	}
	if l.UsedRatio != nil {
		check(number(l.UsedRatio), big.NewRat(1, 1))
	}
	if l.Capacity != nil && l.Used != nil {
		check(number(l.Used), number(l.Capacity))
	}
	return state
}

// Resolve scopes and decimal quantities outside the picker lock.
func newBudget(p provider.Provider, q provider.QuotaSnapshot, fresh time.Time, allow bool, threshold int, model, operation string) *budget {
	if _, reads := p.(provider.QuotaReader); !reads {
		return nil
	}
	b := &budget{freshUntil: fresh, observedAt: q.ObservedAt, windows: make(map[string]*time.Time), cash: make(map[string]credit)}
	for _, f := range q.Funding {
		if !f.Scope.Matches(model, operation) {
			continue
		}
		d := source{Decision: Decision{State: f.Availability, FundingKind: f.Kind, Reason: "funding", validUntil: fresh}}
		for _, l := range q.Limits {
			if !slices.Contains(f.LimitIDs, l.ID) || !l.Scope.Matches(model, operation) {
				continue
			}
			state := limitState(l, threshold)
			reason := "limit"
			if state == "draining" && l.State == "available" {
				reason = "threshold"
			}
			d.require(state, reason, l.Period.ResetAt)
			switch {
			case len(l.Scope.Models) > 0:
				b.recordWindow("model", l.Period.ResetAt)
				b.modelBlocked = b.modelBlocked || state == "exhausted" || state == "unknown"
			case f.Kind == "extra_credits":
				b.recordWindow("spend_cap", l.Period.ResetAt)
				d.capReported = true
			default:
				b.recordWindow("subscription", l.Period.ResetAt)
			}
		}
		for _, v := range q.Balances {
			if !slices.Contains(f.BalanceIDs, v.ID) || !v.Scope.Matches(model, operation) {
				continue
			}
			state := v.Availability()
			if f.Kind == "extra_credits" {
				cash := credit{available: state == "available", unlimited: v.Unlimited != nil && *v.Unlimited}
				if v.Remaining != nil {
					cash.amount, _ = new(big.Rat).SetString(*v.Remaining)
				}
				b.cash[v.ID] = cash
				d.balances = append(d.balances, v.ID)
			}
			d.require(state, "balance", nil)
			if v.ExpiresAt != nil && v.ExpiresAt.Before(d.validUntil) {
				d.validUntil = *v.ExpiresAt
			}
		}
		if f.Kind == "extra_credits" {
			if !allow {
				continue
			}
			if len(d.balances) == 0 {
				d.require("unknown", "balance", nil)
			}
		}
		b.sources = append(b.sources, d)
	}
	return b
}

func (b *budget) decide(now time.Time, bound bool) Decision {
	return b.resolve(now, bound, Decision{})
}

func (b *budget) resolve(now time.Time, bound bool, plan Decision, blocks ...cooldown) Decision {
	if b == nil {
		if plan.State != "" {
			return plan
		}
		if credits := creditBlock(blocks, nil, now, nil, bound); credits.State != "" {
			return credits
		}
		return Decision{State: "available", Reason: "unmetered"}
	}
	if !now.Before(b.freshUntil) {
		return Decision{State: "unknown", Reason: "quota_unknown"}
	}
	var sub, cash Decision
	for _, src := range b.sources {
		d := src.Decision
		if !now.Before(d.validUntil) {
			d.State, d.Reason, d.RetryAt = "exhausted", "balance_expired", nil
		}
		best := &sub
		if d.FundingKind == "extra_credits" {
			best = &cash
			if block := creditBlock(blocks, b, now, &src, bound); block.State != "" {
				d = block
			}
		}
		if best.prefer(d) {
			*best = d
		}
	}
	if (sub.State == "available" || sub.State == "draining") && plan.State != "" {
		sub = plan
	}
	switch sub.State {
	case "available", "unknown":
		return sub
	case "draining":
		if !bound && sub.Reason == "threshold" && cash.State == "available" {
			sub.State, sub.Reason = "available", "credits_backup"
			if cash.validUntil.Before(sub.validUntil) {
				sub.validUntil = cash.validUntil
			}
		}
		return sub
	}
	if cash.Reason == "credits_path_rejected" || sub.prefer(cash) {
		return cash
	}
	if sub.State != "" {
		return sub
	}
	return Decision{State: "unknown", Reason: "no_permitted_source"}
}

func (d Decision) prefer(other Decision) bool {
	switch {
	case other.State == "", d.State == "available":
		return false
	case d.State == "draining" && other.State == "draining":
		return d.Reason != "threshold" && other.Reason == "threshold"
	case d.State == "", other.State == "available", other.State == "draining":
		return true
	case d.State == "draining":
		return false
	case other.State == "unknown":
		return true
	case d.State == "unknown":
		return false
	default:
		return other.RetryAt != nil && (d.RetryAt == nil || other.RetryAt.Before(*d.RetryAt))
	}
}
