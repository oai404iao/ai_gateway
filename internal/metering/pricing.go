package metering

import (
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

type Pricing struct {
	Policy     billing.Advanced
	Base       billing.Price
	Currency   string
	Effective  time.Time
	Multiplier string
}

// Apply retains observed usage and tier even when the effective price is unknown.
func (p Pricing) Apply(e *ledger.Event, f upstream.Facts, body []byte) error {
	observed := f.ServiceTier
	// Codex always reports "default" in upstream responses; bill and record the requested tier.
	if e.ProviderKind == "codex" {
		observed = ""
	}
	e.ServiceTier = billing.EffectiveTier(observed, e.RequestedServiceTier)
	var input int64
	if f.Usage != nil && !f.UsageInvalid {
		e.Usage = new(ledger.Usage(*f.Usage))
		input = e.Usage.InputTokens
	}
	price, peak, err := p.Policy.Effective(p.Base, input, e.StartedAt, body, e.ServiceTier, p.Multiplier)
	if err != nil {
		return err
	}
	e.PeakPricing = peak
	e.Price = &ledger.Price{
		Currency: p.Currency, UnitTokens: price.Unit, EffectiveAt: p.Effective,
		InputUnitPrice: price.Input, CachedInputUnitPrice: price.Cached,
		CacheWriteUnitPrice: price.CacheWrite, OutputUnitPrice: price.Output,
	}
	return nil
}
