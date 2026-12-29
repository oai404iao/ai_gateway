package relay

import (
	"encoding/json"
	"log/slog"

	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func (s *Service) undispatched(ev ledger.Event, req *request, failure *ws.Error) *ws.Error {
	if s.Runtime.Stopped() {
		return ws.ShuttingDown()
	}
	public := failure
	if ev.ModelRuleID == "" && ev.Operation == "responses-ws" && failure.Code == "model_not_found" {
		public = problem("model_not_found")
	}
	ev.UpstreamOutcome = "not_started"
	resolve(&ev)
	ev.StatusCode, ev.ErrorCode = failure.Status, failure.Code
	if err := s.Ledger.Admit(s.accepting, s.DB, s.SQLite, ev); err != nil {
		if s.Runtime.Stopped() {
			return ws.ShuttingDown()
		}
		slog.Error("undispatched accounting unavailable", "id", ev.ID, "code", ev.ErrorCode)
		if failure.Code == "session_channel_unavailable" {
			return problem("accounting_unavailable")
		}
		return public
	}
	body, _ := json.Marshal(failure.Body())
	observer := upstream.NewObserver(ev.Operation, false)
	observer.SetStatus(failure.Status)
	observer.Push(body)
	ev.ErrorSummary = observer.Finish().ErrorSummary
	if err := ev.Meter(); err != nil {
		slog.Error("undispatched metering failed", "id", ev.ID)
		return public
	}
	s.recordTerminal(ev, req)
	life := req.life
	life.BindingFailure(failure.Code)
	if life.RoutingStop == "" {
		life.RoutingStop = failure.Code
	}
	if err := s.Diagnostics.RecordLifecycle(ev, nil, nil, upstream.Facts{}, life); err != nil {
		slog.Warn("diagnostic record failed", "id", ev.ID)
	}
	return public
}

func (s *Service) recordTerminal(ev ledger.Event, req *request) {
	_ = s.Ledger.Finish(s.Lifetime, s.DB, s.SQLite, ev)
	s.Logs.TryEnqueue(requestlog.NewEntry(ev, requestlog.Client{
		Kind: req.life.ClientKind, SessionSource: req.life.SessionSource, SessionID: req.in.client.SessionID,
	}))
	s.ProxyLog.Info("proxy_request_completed", "id", ev.ID, "operation", ev.Operation, "outcome", ev.Outcome, "status", ev.StatusCode, "duration_ms", ev.TotalDurationMS)
}
