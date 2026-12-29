package relay

import (
	"cmp"
	"time"

	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type phase uint8

const (
	admitted phase = iota
	preparing
	dispatching
	relaying
	draining
	finalizing
	finished
)

func (q *attempt) upstreamOutcome() string {
	switch {
	case q.stage == prepareFailed || q.stage == transport.NotSent:
		return "not_started"
	case q.ev.UpstreamStatusCode >= 300:
		return "failed"
	case q.facts.Terminal != "":
		return q.facts.Terminal
	case q.stage == transport.Uncertain:
		return "unknown"
	default:
		return "incomplete"
	}
}

// The ledger event is the frozen request result. Only the final attempt contributes facts.
func resolve(e *ledger.Event) {
	e.CompletedAt = time.Now().UTC()
	e.TotalDurationMS = int(e.CompletedAt.Sub(e.StartedAt).Milliseconds())
	e.DeliveryOutcome = cmp.Or(e.DeliveryOutcome, "not_committed")
	e.UsageState = cmp.Or(e.UsageState, "missing")
	switch {
	case e.ModelRuleID == "" && e.UpstreamOutcome == "not_started":
		e.Outcome = "rejected"
	case e.DeliveryOutcome == "disconnected":
		e.Outcome = "cancelled"
	case e.DeliveryOutcome == "delivered" && (e.UpstreamOutcome == "completed" || e.UpstreamOutcome == "interrupted"):
		e.Outcome = "succeeded"
	default:
		e.Outcome = "failed"
	}
}
