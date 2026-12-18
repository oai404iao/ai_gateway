package relay

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func (s *Service) undispatched(ev ledger.Event, failure *ws.Error) *ws.Error {
	public := failure
	if ev.ModelRuleID == "" {
		ev.Outcome = "rejected"
		if ev.Operation == "responses-ws" {
			public = problem("model_not_found")
		}
	}
	ev.CompletedAt = time.Now().UTC()
	ev.TotalDurationMS = int(ev.CompletedAt.Sub(ev.StartedAt).Milliseconds())
	ev.StatusCode, ev.ErrorCode = failure.Status, failure.Code
	intent, _ := json.Marshal(ev)
	if err := s.Journal.Admit(ev.ID, intent); err != nil {
		slog.Error("undispatched request log unavailable", "id", ev.ID, "code", ev.ErrorCode)
		return public
	}
	body, _ := json.Marshal(failure.Body())
	observer := upstream.NewObserver(ev.Operation, false)
	observer.SetStatus(failure.Status)
	observer.Push(body)
	ev.ErrorSummary = observer.Finish().ErrorSummary
	s.recordTerminal(ev)
	return public
}

func (s *Service) recordTerminal(ev ledger.Event) {
	payload, err := json.Marshal(ev)
	if err != nil || s.Journal.Finish(ev.ID, payload) != nil {
		slog.Error("request_log_reconciliation_required", "id", ev.ID)
		return
	}
	s.ProxyLog.Info("proxy_request_completed", "id", ev.ID, "operation", ev.Operation, "outcome", ev.Outcome, "status", ev.StatusCode, "duration_ms", ev.TotalDurationMS)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
