package probe

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
)

func TestProbeUsageQuality(t *testing.T) {
	for _, tc := range []struct{ name, usage, multiplier, state string }{
		{"invalid-counter", `{"input_tokens":4,"output_tokens":"bad"}`, "1", "partial"},
		{"pricing-failure", `{"input_tokens":4,"output_tokens":1}`, "bad", "final"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := attempt{
				provider: codex.Provider{}, op: "responses", head: time.Second, idle: time.Second, multiplier: tc.multiplier, effective: time.Now(),
				price: billing.Price{Input: "1", Cached: "1", CacheWrite: "1", Output: "1", Unit: 1000},
				event: ledger.Event{ID: "id", UserID: "user", APIKeyID: "key", ModelID: "model", StartedAt: time.Now()},
				dispatch: func(context.Context) (*http.Response, error) {
					body := `data: {"type":"response.completed","response":{"id":"resp","usage":` + tc.usage + `}}` + "\n\n"
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				},
			}
			f, err := a.send(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := a.complete(f); err != nil {
				t.Fatal(err)
			}
			e := a.event
			if e.Outcome != "succeeded" || e.DeliveryOutcome != "delivered" || e.UpstreamOutcome != "completed" || e.UsageState != tc.state || e.Usage == nil || e.Usage.InputTokens != 4 || e.CalculatedAmount != "" || e.BillableAmount != "" {
				t.Fatalf("probe: %+v", e)
			}
		})
	}
}
