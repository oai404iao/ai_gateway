package ledger

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/protocol"
)

type Event struct {
	ID, UserID, APIKeyID                                                  string
	Source, Format, Operation, Protocol                                   string
	TargetOperation, Dispatch                                             string `json:"-"`
	BridgeReason, BridgeFinishReason                                      string `json:"-"`
	ClientModel, UpstreamModel, ResponseModel                             string
	ModelRuleID, ChannelGroupID, ChannelID, ModelID, UpstreamCredentialID string
	Outcome, ErrorCode, ErrorSummary                                      string
	ReasoningEffort, RequestedServiceTier, ServiceTier                    string
	StartedAt, CompletedAt                                                time.Time
	StatusCode, TotalDurationMS                                           int
	TTFTMS                                                                *int
	Usage                                                                 *Usage
	Price                                                                 *Price
	PeakPricing                                                           bool
	BillableUnits                                                         string `json:",omitempty"`
	BillableAmount                                                        string
	UpstreamOutcome                                                       string `json:",omitempty"`
	DeliveryOutcome                                                       string `json:",omitempty"`
	UsageState                                                            string `json:",omitempty"`
	UpstreamStatusCode                                                    int    `json:",omitempty"`
	CalculatedAmount                                                      string `json:",omitempty"`
	BillingVersion                                                        int
	frozen                                                                [32]byte
	ProviderKind                                                          string `json:",omitempty"`
	AllowExtraCredits                                                     *bool  `json:",omitempty"`
	ExpectedFundingSource                                                 string `json:",omitempty"`
	ActualFundingSource                                                   string `json:",omitempty"`
	CreditsCost                                                           string `json:",omitempty"`
	CreditsUnit                                                           string `json:",omitempty"`
}

type Usage struct {
	InputTokens, CachedInputTokens, CacheWriteTokens, OutputTokens, ReasoningTokens int64
}

type Price struct {
	Currency, InputUnitPrice, CachedInputUnitPrice, CacheWriteUnitPrice, OutputUnitPrice string
	BillingMode, FlatUnitPrice                                                           string
	UnitTokens                                                                           int64
	EffectiveAt                                                                          time.Time
}

var decimalPattern = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
var errDecimal = errors.New("ledger: invalid decimal or precision overflow")

func decimal(s string, scale int) (string, error) {
	if len(s) > 64 || !decimalPattern.MatchString(s) {
		return "", errDecimal
	}
	whole, frac, _ := strings.Cut(strings.TrimPrefix(s, "-"), ".")
	whole = strings.TrimLeft(whole, "0")
	frac = strings.TrimRight(frac, "0")
	if len(whole) > 24-scale || len(frac) > scale {
		return "", errDecimal
	}
	if whole == "" {
		whole = "0"
	}
	if frac != "" {
		whole += "." + frac
	}
	if strings.HasPrefix(s, "-") && whole != "0" {
		whole = "-" + whole
	}
	return whole, nil
}

func adjust(current, cost string, debit bool) (string, error) {
	a, ok := new(big.Rat).SetString(current)
	if !ok {
		return "", errDecimal
	}
	b, ok := new(big.Rat).SetString(cost)
	if !ok {
		return "", errDecimal
	}
	if debit {
		a.Sub(a, b)
	} else {
		a.Add(a, b)
	}
	return decimal(a.FloatString(8), 8)
}

func (e *Event) normalize() error {
	if e.StartedAt.IsZero() || e.CompletedAt.Before(e.StartedAt) || e.ID == "" || e.UserID == "" || e.APIKeyID == "" {
		return errors.New("ledger: missing identity or invalid event times")
	}
	if e.Source == "" {
		e.Source = "client"
	}
	if e.Protocol == "" {
		e.Protocol = "non_stream"
		if e.Operation == "responses-ws" {
			e.Protocol = "websocket"
		}
	}
	if e.Format == "" {
		e.Format = string(protocol.ForOperation(e.Operation))
	}
	if e.BillingVersion != billingVersion {
		return errors.New("unsupported billing version")
	}
	if e.BillableUnits != "" {
		n, err := decimal(e.BillableUnits, 6)
		if err != nil || strings.HasPrefix(n, "-") {
			return errors.New("ledger: invalid billable units")
		}
		e.BillableUnits = n
	}
	if e.Price != nil {
		p := *e.Price
		if p.EffectiveAt.IsZero() {
			return errors.New("ledger: missing price effective time")
		}
		p.BillingMode = billing.NormalizeMode(p.BillingMode)
		if !billing.ValidMode(p.BillingMode) {
			return errors.New("ledger: invalid billing mode")
		}
		if p.FlatUnitPrice == "" {
			p.FlatUnitPrice = "0"
		}
		for _, v := range []*string{&p.FlatUnitPrice, &p.InputUnitPrice, &p.CachedInputUnitPrice, &p.CacheWriteUnitPrice, &p.OutputUnitPrice} {
			n, err := decimal(*v, 12)
			if err != nil {
				return err
			}
			*v = n
		}
		e.Price = &p
	}
	return nil
}

// Meter uses the request's frozen Gateway price, not the provider's reported cost.
func (e *Event) Meter() error {
	if err := e.measure(); err != nil {
		return err
	}
	if err := e.normalize(); err != nil {
		return err
	}
	if e.Outcome == "succeeded" && e.BillableAmount == "" {
		slog.Error("accounting_amount_unknown", "id", e.ID, "usage_state", e.UsageState, "priced_model", e.Price != nil)
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	e.frozen = sha256.Sum256(payload)
	return nil
}
func (e *Event) measure() error {
	e.BillingVersion = billingVersion
	e.CalculatedAmount, e.BillableAmount = "", ""
	switch e.Outcome {
	case "failed", "cancelled":
		e.BillableAmount = "0"
	case "succeeded":
		if e.DeliveryOutcome != "delivered" || (e.UpstreamOutcome != "completed" && e.UpstreamOutcome != "interrupted") {
			return errors.New("ledger: inconsistent success")
		}
	case "rejected":
	default:
		return errors.New("ledger: invalid outcome")
	}
	var usage billing.Usage
	switch e.UsageState {
	case "missing", "invalid":
		e.Usage = nil
	case "final", "partial":
		u := e.Usage
		if u == nil {
			return errors.New("ledger: missing usage counters")
		}
		usage = billing.Usage{Input: u.InputTokens, Cached: u.CachedInputTokens, CacheWrite: u.CacheWriteTokens, Output: u.OutputTokens, Reasoning: u.ReasoningTokens}
		if usage.Validate() != nil {
			usage = billing.Usage{}
			e.Usage = nil
			e.UsageState = "invalid"
		}
	default:
		return errors.New("ledger: invalid usage state")
	}
	p := e.Price
	if p == nil || e.ModelID == "" || e.Outcome == "rejected" {
		return nil
	}
	mode := billing.NormalizeMode(p.BillingMode)
	if mode == billing.ModeToken {
		if e.UsageState != "final" {
			return nil
		}
	} else {
		if mode == billing.ModePerRequest && e.BillableUnits == "" {
			e.BillableUnits = "1"
		}
		if e.BillableUnits == "" {
			return nil
		}
		if mode == billing.ModePerSecond {
			seconds, err := billing.NormalizeSeconds(e.BillableUnits)
			if err != nil {
				slog.Error("request_duration_invalid", "id", e.ID)
				e.BillableUnits = ""
				return nil
			}
			e.BillableUnits = seconds
		}
		usage.BillableUnits = e.BillableUnits
	}
	price := billing.Price{
		Mode: mode, FlatUnitPrice: p.FlatUnitPrice,
		Input: p.InputUnitPrice, Cached: p.CachedInputUnitPrice, CacheWrite: p.CacheWriteUnitPrice,
		Output: p.OutputUnitPrice, Unit: p.UnitTokens,
	}
	amount, err := billing.Calculate(price, usage)
	// A valid counter can exceed the monetary precision. Keep the facts for reconciliation.
	if errors.Is(err, billing.ErrOverflow) {
		slog.Error("request_amount_overflow", "id", e.ID)
		return nil
	}
	if err != nil {
		return err
	}
	e.CalculatedAmount, err = decimal(amount, 8)
	if err != nil {
		return err
	}
	if e.Outcome == "succeeded" {
		e.BillableAmount = e.CalculatedAmount
	}
	return nil
}
