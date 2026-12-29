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
