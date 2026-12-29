package provider

import (
	"slices"
	"strings"
	"time"
)

// Quantities are decimal strings. Nil means unreported, not zero.
type QuotaSnapshot struct {
	ObservedAt time.Time       `json:"observed_at"`
	Limits     []Limit         `json:"limits,omitempty"`
	Balances   []Balance       `json:"balances,omitempty"`
	Benefits   []Benefit       `json:"benefits,omitempty"`
	Funding    []FundingSource `json:"funding,omitempty"`
}

type Scope struct {
	Kind             string   `json:"kind,omitempty"`
	Models           []string `json:"models,omitempty"`
	Operations       []string `json:"operations,omitempty"`
	MeteredLimitName string   `json:"metered_limit_name,omitempty"`
}

// Unmapped metered groups are observations, not account-wide constraints.
func (s Scope) Matches(model, operation string) bool {
	return (slices.Contains(s.Models, model) || len(s.Models) == 0 && s.MeteredLimitName == "") && (len(s.Operations) == 0 || slices.Contains(s.Operations, operation))
}

type Period struct {
	Kind            string     `json:"kind"`
	DurationSeconds *int64     `json:"duration_seconds,omitempty"`
	Start           *time.Time `json:"start,omitempty"`
	ResetAt         *time.Time `json:"reset_at,omitempty"`
}

type Unit struct {
	Kind     string `json:"kind"`
	Currency string `json:"currency,omitempty"`
	CreditID string `json:"credit_id,omitempty"`
}

type Limit struct {
	ID               string  `json:"id"`
	Scope            Scope   `json:"scope"`
	Label            string  `json:"label,omitempty"`
	Period           Period  `json:"period"`
	Used             *string `json:"used,omitempty"`
	Capacity         *string `json:"capacity,omitempty"`
	Remaining        *string `json:"remaining,omitempty"`
	UsedRatio        *string `json:"used_ratio,omitempty"`
	RemainingPercent *string `json:"remaining_percent,omitempty"`
	Unlimited        bool    `json:"unlimited,omitempty"`
	CostAmount       *string `json:"cost_amount,omitempty"`
	Unit             Unit    `json:"unit"`
	State            string  `json:"state"`
}

type Balance struct {
	ID         string     `json:"id"`
	Scope      Scope      `json:"scope"`
	Kind       string     `json:"kind"`
	Label      string     `json:"label,omitempty"`
	Unit       Unit       `json:"unit"`
	Remaining  *string    `json:"remaining,omitempty"`
	Unlimited  *bool      `json:"unlimited,omitempty"`
	HasCredits *bool      `json:"has_credits,omitempty"`
	AllowsDebt bool       `json:"allows_debt,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

type Benefit struct {
	ID             string     `json:"id"`
	Scope          Scope      `json:"scope"`
	Kind           string     `json:"kind"`
	AvailableCount *int64     `json:"available_count,omitempty"`
	Status         string     `json:"status"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}

type FundingSource struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Scope        Scope    `json:"scope"`
	LimitIDs     []string `json:"limit_ids,omitempty"`
	BalanceIDs   []string `json:"balance_ids,omitempty"`
	Availability string   `json:"availability"`
}

// Availability describes the reported amount, independently of freshness and expiry.
func (b Balance) Availability() string {
	if b.HasCredits != nil && !*b.HasCredits {
		return "exhausted"
	}
	if b.Remaining != nil {
		if !quantityOK(b.Remaining, true) {
			return "unknown"
		}
		if strings.HasPrefix(*b.Remaining, "-") || strings.Trim(*b.Remaining, "0.") == "" {
			return "exhausted"
		}
		return "available"
	}
	if b.Unlimited != nil && *b.Unlimited || b.HasCredits != nil && *b.HasCredits {
		return "available"
	}
	return "unknown"
}
