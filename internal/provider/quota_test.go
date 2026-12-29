package provider_test

import (
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func TestQuotaValidation(t *testing.T) {
	amount := "-0.01"
	q := provider.QuotaSnapshot{ObservedAt: time.Now(), Balances: []provider.Balance{{ID: "pool", Kind: "purchased", Remaining: &amount, Unit: provider.Unit{Kind: "currency", Currency: "USD"}}}, Funding: []provider.FundingSource{{ID: "paid", Kind: "extra_credits", Availability: "unknown", BalanceIDs: []string{"pool"}}}}
	if q.Validate() == nil {
		t.Fatal("accepted debt without provider opt-in")
	}
	q.Balances[0].AllowsDebt = true
	if err := q.Validate(); err != nil {
		t.Fatal(err)
	}
	q.Balances[0].Unit.Currency = ""
	if q.Validate() == nil {
		t.Fatal("accepted currency without a code")
	}
	q.Balances[0].Unit = provider.Unit{Kind: "credit"}
	if q.Validate() == nil {
		t.Fatal("accepted unspecified credit unit")
	}
	q.Balances[0].Unit.CreditID = "workspace"
	q.Funding[0].BalanceIDs = []string{"missing"}
	if q.Validate() == nil {
		t.Fatal("accepted missing balance")
	}
	q.Funding[0].BalanceIDs = []string{"pool"}
	q.Balances = append(q.Balances, q.Balances[0])
	if q.Validate() == nil {
		t.Fatal("accepted duplicate balance")
	}
}
