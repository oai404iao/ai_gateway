package metering

import (
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func TestPricingApplyCodexUsesRequestedServiceTier(t *testing.T) {
	policy, err := billing.ParseAdvanced([]byte(`{"service_tiers":[{"id":"priority","multiplier":"2"}]}`))
	if err != nil {
		t.Fatalf("parse policy: %v", err)
	}
	p := Pricing{
		Policy:     policy,
		Base:       billing.Price{Unit: 1_000_000, Input: "1", Cached: "0", CacheWrite: "0", Output: "2"},
		Currency:   "USD",
		Effective:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Multiplier: "1",
	}

	// Codex channel: upstream returns "default", but requested tier "priority" must be used.
	codexEvent := &ledger.Event{
		ProviderKind:         "codex",
		RequestedServiceTier: "priority",
		StartedAt:            p.Effective,
	}
	if err := p.Apply(codexEvent, upstream.Facts{ServiceTier: "default"}, []byte(`{}`)); err != nil {
		t.Fatalf("codex apply: %v", err)
	}
	if codexEvent.ServiceTier != "priority" {
		t.Fatalf("codex ServiceTier = %q, want %q", codexEvent.ServiceTier, "priority")
	}
	if codexEvent.Price == nil || codexEvent.Price.InputUnitPrice != "2.000000000000" {
		t.Fatalf("codex InputUnitPrice = %+v, want 2.000000000000", codexEvent.Price)
	}

	// Non-Codex channel: observed upstream tier "default" still takes precedence.
	otherEvent := &ledger.Event{
		ProviderKind:         "openai",
		RequestedServiceTier: "priority",
		StartedAt:            p.Effective,
	}
	if err := p.Apply(otherEvent, upstream.Facts{ServiceTier: "default"}, []byte(`{}`)); err != nil {
		t.Fatalf("openai apply: %v", err)
	}
	if otherEvent.ServiceTier != "default" {
		t.Fatalf("openai ServiceTier = %q, want %q", otherEvent.ServiceTier, "default")
	}
	if otherEvent.Price == nil || otherEvent.Price.InputUnitPrice != "1.000000000000" {
		t.Fatalf("openai InputUnitPrice = %+v, want 1.000000000000", otherEvent.Price)
	}
}


func TestApplyNonTokenModes(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	base := func(mode, flat string) Pricing {
		return Pricing{
			Base:       billing.Price{Mode: mode, FlatUnitPrice: flat, Input: "0", Cached: "0", CacheWrite: "0", Output: "0", Unit: 1000000},
			Currency:   "USD",
			Effective:  now,
			Multiplier: "1",
		}
	}
	makeEvent := func() ledger.Event {
		return ledger.Event{
			ID: "req-1", UserID: "u-1", APIKeyID: "k-1", ModelID: "m-1",
			ClientModel: "test", Operation: "images_generation",
			Outcome: "succeeded", UpstreamOutcome: "completed", DeliveryOutcome: "delivered", UsageState: "missing",
			StartedAt: now, CompletedAt: now.Add(2500 * time.Millisecond), TotalDurationMS: 2500,
		}
	}

	// per_image: 2 images @ $0.04 = $0.08
	ev := makeEvent()
	if err := base(billing.ModePerImage, "0.04").Apply(&ev, upstream.Facts{ImageCount: 2}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := ev.Meter(); err != nil {
		t.Fatal(err)
	}
	if ev.BillableUnits != "2" || ev.BillableAmount != "0.08" {
		t.Fatalf("per_image: units=%q amount=%q", ev.BillableUnits, ev.BillableAmount)
	}

	// per_second: upstream duration takes precedence over TotalDurationMS
	ev = makeEvent()
	if err := base(billing.ModePerSecond, "0.001").Apply(&ev, upstream.Facts{DurationSeconds: "12.5"}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := ev.Meter(); err != nil {
		t.Fatal(err)
	}
	if ev.BillableUnits != "12.5" || ev.BillableAmount != "0.0125" {
		t.Fatalf("per_second upstream: units=%q amount=%q", ev.BillableUnits, ev.BillableAmount)
	}

	// per_second: falls back to TotalDurationMS / 1000 when upstream duration absent
	ev = makeEvent()
	if err := base(billing.ModePerSecond, "0.002").Apply(&ev, upstream.Facts{}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := ev.Meter(); err != nil {
		t.Fatal(err)
	}
	if ev.BillableUnits != "2.5" || ev.BillableAmount != "0.005" {
		t.Fatalf("per_second fallback: units=%q amount=%q", ev.BillableUnits, ev.BillableAmount)
	}

	// per_request: bills 1 unit on succeeded without usage JSON
	ev = makeEvent()
	if err := base(billing.ModePerRequest, "0.015").Apply(&ev, upstream.Facts{}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := ev.Meter(); err != nil {
		t.Fatal(err)
	}
	if ev.BillableUnits != "1" || ev.BillableAmount != "0.015" {
		t.Fatalf("per_request: units=%q amount=%q", ev.BillableUnits, ev.BillableAmount)
	}
}
