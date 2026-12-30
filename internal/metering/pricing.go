package metering

import (
	"fmt"
	"strconv"
	"strings"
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

func formatDurationMS(ms int64) string {
	if ms <= 0 {
		return ""
	}
	sec := ms / 1000
	rem := ms % 1000
	if rem == 0 {
		return strconv.FormatInt(sec, 10)
	}
	return strings.TrimRight(fmt.Sprintf("%d.%03d", sec, rem), "0")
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
		BillingMode: price.Mode, FlatUnitPrice: price.FlatUnitPrice,
		InputUnitPrice: price.Input, CachedInputUnitPrice: price.Cached,
		CacheWriteUnitPrice: price.CacheWrite, OutputUnitPrice: price.Output,
	}
	switch billing.NormalizeMode(price.Mode) {
	case billing.ModePerRequest:
		e.BillableUnits = "1"
	case billing.ModePerImage:
		if f.ImageCount > 0 {
			e.BillableUnits = strconv.FormatInt(f.ImageCount, 10)
		}
	case billing.ModePerSecond:
		// When the provider omits media duration, this mode intentionally bills
		// elapsed request time, including upstream wait and transfer time.
		if f.DurationSeconds != "" {
			e.BillableUnits = f.DurationSeconds
		} else if e.TotalDurationMS > 0 {
			e.BillableUnits = formatDurationMS(int64(e.TotalDurationMS))
		} else if !e.CompletedAt.IsZero() && !e.StartedAt.IsZero() && e.CompletedAt.After(e.StartedAt) {
			e.BillableUnits = formatDurationMS(e.CompletedAt.Sub(e.StartedAt).Milliseconds())
		}
	}
	return nil
}
