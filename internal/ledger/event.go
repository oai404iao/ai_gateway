package ledger

import (
	"errors"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
)

type Event struct {
	ID, UserID, APIKeyID                                                  string
	Source, Format, Operation, Protocol                                   string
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
	CostAmount                                                            string
}

type Usage struct {
	InputTokens, CachedInputTokens, CacheWriteTokens, OutputTokens, ReasoningTokens int64
}

type Price struct {
	Currency, InputUnitPrice, CachedInputUnitPrice, CacheWriteUnitPrice, OutputUnitPrice string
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
		switch e.Operation {
		case "chat_completion":
			e.Format = "open_ai_chat_completions"
		case "responses", "responses-ws", "web_search":
			e.Format = "open_ai_responses"
		case "images_generation", "images_edit":
			e.Format = "open_ai_images"
		}
	}
	if e.Outcome == "failed" || e.Outcome == "cancelled" {
		e.CostAmount = "0"
	} else if e.CostAmount != "" {
		if e.Price == nil || e.ModelID == "" || e.Usage == nil {
			return errors.New("ledger: charge without model, price or usage")
		}
		amount, err := decimal(e.CostAmount, 8)
		if err != nil {
			return err
		}
		e.CostAmount = amount
	}
	if e.Price != nil {
		p := *e.Price
		if p.EffectiveAt.IsZero() {
			return errors.New("ledger: missing price effective time")
		}
		for _, v := range []*string{&p.InputUnitPrice, &p.CachedInputUnitPrice, &p.CacheWriteUnitPrice, &p.OutputUnitPrice} {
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

func (e Event) rate() any {
	if e.Usage == nil || e.Usage.OutputTokens <= 0 || e.TTFTMS == nil {
		return nil
	}
	rate, err := billing.OutputRate(e.Usage.OutputTokens, int64(e.TotalDurationMS), int64(*e.TTFTMS))
	if err != nil {
		return nil
	}
	return strings.TrimRight(strings.TrimRight(rate, "0"), ".")
}
