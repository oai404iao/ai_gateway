package provider

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	decimal      = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	ratio        = regexp.MustCompile(`^(0(\.[0-9]+)?|1(\.0+)?)$`)
	percent      = regexp.MustCompile(`^([0-9]{1,2}(\.[0-9]+)?|100(\.0+)?)$`)
	currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)
)

func quantityOK(v *string, debt bool) bool {
	return v == nil || decimal.MatchString(*v) && (debt || !strings.HasPrefix(*v, "-"))
}

func (u Unit) valid() bool {
	switch u.Kind {
	case "currency":
		return currencyCode.MatchString(u.Currency) && u.CreditID == ""
	case "credit":
		return strings.TrimSpace(u.CreditID) != "" && u.Currency == ""
	case "request", "token", "ratio", "unknown":
		return u.Currency == "" && u.CreditID == ""
	}
	return false
}

func validTime(t *time.Time) bool {
	return t == nil || !t.IsZero() && t.UTC().Year() > 0 && t.UTC().Year() <= 9999
}

func (p Period) valid() bool {
	return slices.Contains([]string{"rolling", "calendar", "billing_cycle", "fixed", "unknown"}, p.Kind) &&
		(p.DurationSeconds == nil || *p.DurationSeconds > 0) && validTime(p.Start) && validTime(p.ResetAt) &&
		(p.Start == nil || p.ResetAt == nil || p.ResetAt.After(*p.Start))
}

func validState(s string) bool {
	return s == "available" || s == "draining" || s == "exhausted" || s == "unknown"
}

type quotaIDs map[string]bool

func (ids quotaIDs) register(id string, s Scope) bool {
	if strings.TrimSpace(id) == "" || ids[id] || s.Kind != "" && s.Kind != "account" && s.Kind != "workspace" {
		return false
	}
	for _, names := range [][]string{s.Models, s.Operations} {
		for _, name := range names {
			if strings.TrimSpace(name) == "" {
				return false
			}
		}
	}
	ids[id] = true
	return true
}
func (ids quotaIDs) containsAll(refs []string) bool {
	for _, id := range refs {
		if !ids[id] {
			return false
		}
	}
	return true
}

func (q QuotaSnapshot) Validate() error {
	if !validTime(&q.ObservedAt) {
		return errors.New("invalid quota observation time")
	}
	limits, balances, benefits, funding := quotaIDs{}, quotaIDs{}, quotaIDs{}, quotaIDs{}
	for _, l := range q.Limits {
		if !limits.register(l.ID, l.Scope) || !l.Unit.valid() || !l.Period.valid() || !validState(l.State) ||
			l.RemainingPercent != nil && !percent.MatchString(*l.RemainingPercent) || l.Unlimited && l.Capacity != nil || !quantityOK(l.Used, false) || !quantityOK(l.Capacity, false) || !quantityOK(l.Remaining, false) || l.UsedRatio != nil && !ratio.MatchString(*l.UsedRatio) {
			return errors.New("invalid quota limit")
		}
	}
	for _, b := range q.Balances {
		if !balances.register(b.ID, b.Scope) || !b.Unit.valid() || !quantityOK(b.Remaining, b.AllowsDebt) || !validTime(b.ExpiresAt) ||
			!slices.Contains([]string{"included", "purchased", "promotional", "workspace", "unknown"}, b.Kind) {
			return errors.New("invalid quota balance")
		}
	}
	for _, b := range q.Benefits {
		if !slices.Contains([]string{"available", "redeeming", "redeemed", "expired", "unknown"}, b.Status) || !benefits.register(b.ID, b.Scope) || strings.TrimSpace(b.Kind) == "" || b.AvailableCount != nil && *b.AvailableCount < 0 || !validTime(b.ExpiresAt) {
			return errors.New("invalid quota benefit")
		}
	}
	for _, f := range q.Funding {
		if !funding.register(f.ID, f.Scope) || !validState(f.Availability) || !limits.containsAll(f.LimitIDs) || !balances.containsAll(f.BalanceIDs) ||
			!slices.Contains([]string{"subscription", "extra_credits"}, f.Kind) {
			return errors.New("invalid quota funding source")
		}
	}
	return nil
}
