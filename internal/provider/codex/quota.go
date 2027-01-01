package codex

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

type usageWindow struct {
	Used    *int   `json:"used_percent"`
	Seconds int32  `json:"limit_window_seconds"`
	Reset   *int64 `json:"reset_at"`
}

type usageRate struct {
	Allowed   *bool        `json:"allowed"`
	Limited   *bool        `json:"limit_reached"`
	Primary   *usageWindow `json:"primary_window"`
	Secondary *usageWindow `json:"secondary_window"`
}

func (r *usageRate) availability() string {
	if r == nil {
		return "unknown"
	}
	if r.Allowed != nil && !*r.Allowed || r.Limited != nil && *r.Limited {
		return "exhausted"
	}
	if r.Allowed == nil || r.Limited == nil {
		return "unknown"
	}
	return "available"
}

type additionalRate struct {
	Name    string     `json:"limit_name"`
	Feature string     `json:"metered_feature"`
	Meter   string     `json:"metered_limit_name"`
	Rate    *usageRate `json:"rate_limit"`
}

func (r *usageRate) limits(prefix, label string, scope provider.Scope) ([]provider.Limit, error) {
	if r == nil {
		return nil, nil
	}
	var limits []provider.Limit
	for i, w := range []*usageWindow{r.Primary, r.Secondary} {
		if w == nil {
			continue
		}
		if w.Used == nil || *w.Used < 0 || *w.Used > 100 || w.Seconds <= 0 || w.Reset == nil {
			return nil, errMaintenance
		}
		ratio := fmt.Sprintf("%d.%02d", *w.Used/100, *w.Used%100)
		seconds := int64(w.Seconds)
		reset := time.Unix(*w.Reset, 0).UTC()
		start := reset.Add(-time.Duration(seconds) * time.Second)
		state := "available"
		if *w.Used == 100 {
			state = "exhausted"
		}
		id := []string{"primary", "secondary"}[i]
		limits = append(limits, provider.Limit{ID: prefix + id, Label: strings.TrimSpace(label + " " + id),
			Scope: scope, State: state, UsedRatio: &ratio, Unit: provider.Unit{Kind: "ratio"},
			Period: provider.Period{Kind: "rolling", DurationSeconds: &seconds, Start: &start, ResetAt: &reset},
		})
	}
	return limits, nil
}

func (Provider) Usage(ctx context.Context, s http.RoundTripper, a provider.Account) (provider.QuotaSnapshot, error) {
	var response struct {
		Rate    *usageRate    `json:"rate_limit"`
		Spend   *spendControl `json:"spend_control"`
		Reached struct {
			Type string `json:"type"`
		} `json:"rate_limit_reached_type"`
		Additional []additionalRate `json:"additional_rate_limits"`
		Credits    *struct {
			Has       *bool   `json:"has_credits"`
			Unlimited *bool   `json:"unlimited"`
			Balance   *string `json:"balance"`
		} `json:"credits"`
		Reset *struct {
			Available *int64 `json:"available_count"`
		} `json:"rate_limit_reset_credits"`
	}
	observed := time.Now().UTC()
	if err := accountRequest(ctx, s, a, "/wham/usage", nil, &response); err != nil {
		return provider.QuotaSnapshot{}, err
	}
	account := provider.Scope{Kind: "account"}
	limits, err := response.Rate.limits("", "", account)
	if err != nil {
		return provider.QuotaSnapshot{}, err
	}
	q := provider.QuotaSnapshot{ObservedAt: observed, Limits: limits}
	source := provider.FundingSource{ID: "subscription", Kind: "subscription", Scope: account, Availability: response.Rate.availability()}
	for _, extra := range response.Additional {
		key := cmp.Or(extra.Feature, extra.Meter, extra.Name)
		if strings.TrimSpace(key) == "" {
			return provider.QuotaSnapshot{}, errMaintenance
		}
		scope := provider.Scope{Kind: "account", MeteredLimitName: cmp.Or(extra.Meter, key)}
		const spark = "gpt-5.3-codex-spark"
		if key == "codex_spark" || strings.EqualFold(key, spark) || strings.EqualFold(extra.Name, spark) {
			scope.Models = []string{spark}
		}
		prefix := "additional:" + key + ":"
		windows, err := extra.Rate.limits(prefix, extra.Name, scope)
		if err != nil {
			return provider.QuotaSnapshot{}, err
		}
		q.Limits = append(q.Limits, windows...)
		// A group can be denied without any individual window being full.
		state := extra.Rate.availability()
		full := slices.ContainsFunc(windows, func(l provider.Limit) bool { return l.State == "exhausted" })
		if len(windows) == 0 || state != "available" && !full {
			q.Limits = append(q.Limits, provider.Limit{ID: prefix + "status",
				Scope: scope, Label: extra.Name, State: state,
				Unit: provider.Unit{Kind: "ratio"}, Period: provider.Period{Kind: "unknown"},
			})
		}
	}
	for _, l := range q.Limits {
		source.LimitIDs = append(source.LimitIDs, l.ID)
	}
	if response.Rate != nil || len(q.Limits) > 0 {
		q.Funding = []provider.FundingSource{source}
	}
	if response.Credits != nil || response.Spend != nil {
		extra := provider.FundingSource{ID: "extra_credits", Kind: "extra_credits", Scope: account, Availability: "unknown"}
		if c := response.Credits; c != nil {
			bal := normalizeDecimal(c.Balance)
			b := provider.Balance{ID: "credits", Scope: account, Kind: "unknown", Unit: codexCredit, Remaining: bal, HasCredits: c.Has, Unlimited: c.Unlimited}
			b.AllowsDebt = bal != nil && strings.HasPrefix(*bal, "-")
			q.Balances = []provider.Balance{b}
			extra.BalanceIDs = []string{b.ID}
			extra.Availability = b.Availability()
		}
		if response.Spend != nil {
			l := response.Spend.limit(account)
			q.Limits = append(q.Limits, l)
			extra.LimitIDs = []string{l.ID}
		}
		switch response.Reached.Type {
		case "workspace_owner_credits_depleted", "workspace_member_credits_depleted", "workspace_owner_usage_limit_reached", "workspace_member_usage_limit_reached":
			extra.Availability = "exhausted"
		}
		q.Funding = append(q.Funding, extra)
	}
	if r := response.Reset; r != nil {
		status := "unknown"
		if r.Available != nil && *r.Available > 0 {
			status = "available"
		}
		q.Benefits = []provider.Benefit{{ID: "quota_reset", Scope: account, Kind: "quota_reset", Status: status, AvailableCount: r.Available}}
	}
	if len(q.Funding) == 0 && len(q.Benefits) == 0 || q.Validate() != nil {
		return provider.QuotaSnapshot{}, errMaintenance
	}
	return q, nil
}

var codexCredit = provider.Unit{Kind: "credit", CreditID: "codex"}

type spendControl struct {
	Reached    *bool `json:"reached"`
	Individual *struct {
		Unit             *string `json:"unit"`
		Limit            *string `json:"limit"`
		Used             *string `json:"used"`
		Remaining        *string `json:"remaining"`
		RemainingPercent *int    `json:"remaining_percent"`
		Reset            *int64  `json:"reset_at"`
		Resets           *int64  `json:"resets_at"`
	} `json:"individual_limit"`
}

func (s spendControl) limit(scope provider.Scope) provider.Limit {
	l := provider.Limit{ID: "spend_control", Scope: scope, Unit: provider.Unit{Kind: "unknown"}, Period: provider.Period{Kind: "unknown"}, State: "unknown"}
	if s.Reached != nil {
		l.State = "available"
		if *s.Reached {
			l.State = "exhausted"
		}
	}
	i := s.Individual
	if i == nil {
		return l
	}
	switch {
	case i.Unit == nil || *i.Unit == "credit":
		l.Unit = codexCredit
	case *i.Unit == "usd":
		l.Unit = provider.Unit{Kind: "currency", Currency: "USD"}
	}
	if reset := cmp.Or(i.Reset, i.Resets); reset != nil {
		t := time.Unix(*reset, 0).UTC()
		l.Period.ResetAt = &t
	}
	l.Used = normalizeDecimal(i.Used)
	l.Unlimited = i.Limit != nil && *i.Limit == "unlimited"
	if !l.Unlimited {
		l.Capacity = normalizeDecimal(i.Limit)
		l.Remaining = normalizeDecimal(i.Remaining)
	}
	if i.RemainingPercent != nil {
		p := strconv.Itoa(*i.RemainingPercent)
		l.RemainingPercent = &p
	}
	switch {
	case l.Remaining != nil && strings.Trim(*l.Remaining, "0.") == "", i.RemainingPercent != nil && *i.RemainingPercent == 0, l.Capacity != nil && atCapacity(l.Used, *l.Capacity):
		l.State = "exhausted"
	case l.State == "unknown" && (l.Unlimited || l.Used != nil && l.Capacity != nil || i.RemainingPercent != nil):
		l.State = "available"
	}
	return l
}

// Compare non-negative decimal strings without rounding either side.
func atCapacity(used *string, capacity string) bool {
	if used == nil {
		return strings.Trim(capacity, "0.") == ""
	}
	a, b, _ := strings.Cut(*used, ".")
	c, d, _ := strings.Cut(capacity, ".")
	a, c = strings.TrimLeft(a, "0"), strings.TrimLeft(c, "0")
	if len(a) != len(c) {
		return len(a) > len(c)
	}
	return a > c || a == c && strings.TrimRight(b, "0") >= strings.TrimRight(d, "0")
}

// normalizeDecimal converts scientific-notation decimals (e.g. "0E-10") to plain
// decimal strings so downstream validation and string-based zero checks succeed.
func normalizeDecimal(v *string) *string {
	if v == nil {
		return nil
	}
	s := *v
	idx := strings.IndexAny(s, "eE")
	if idx < 0 {
		return v
	}
	coeff, expStr := s[:idx], s[idx+1:]
	exp, err := strconv.Atoi(expStr)
	if err != nil || exp < -1000 || exp > 1000 {
		return v
	}
	neg := strings.HasPrefix(coeff, "-")
	if neg {
		coeff = coeff[1:]
	}
	intPart, fracPart, hasDot := strings.Cut(coeff, ".")
	if hasDot && strings.Contains(fracPart, ".") || (intPart == "" && fracPart == "") {
		return v
	}
	raw := intPart + fracPart
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return v
		}
	}
	if strings.Trim(raw, "0") == "" {
		return new("0")
	}
	point := len(intPart) + exp
	var out string
	switch {
	case point <= 0:
		out = "0." + strings.Repeat("0", -point) + raw
	case point >= len(raw):
		out = raw + strings.Repeat("0", point-len(raw))
	default:
		out = raw[:point] + "." + raw[point:]
	}
	if strings.Contains(out, ".") {
		out = strings.TrimRight(out, "0")
		out = strings.TrimRight(out, ".")
		intP, fracP, hasD := strings.Cut(out, ".")
		intP = strings.TrimLeft(intP, "0")
		if intP == "" {
			intP = "0"
		}
		if hasD {
			out = intP + "." + fracP
		} else {
			out = intP
		}
	} else {
		out = strings.TrimLeft(out, "0")
		if out == "" {
			out = "0"
		}
	}
	if neg && out != "0" {
		out = "-" + out
	}
	return &out
}
