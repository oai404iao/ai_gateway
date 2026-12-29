package relay

import (
	"log/slog"
	"net/http"

	"github.com/oai404iao/ai_gateway/internal/metering"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

func (q *attempt) complete() error {
	e := &q.ev
	c := q.candidate
	r := q.route
	e.ProviderKind, e.AllowExtraCredits, e.ExpectedFundingSource = c.Provider, &c.AllowExtraCredits, c.Decision.FundingKind
	observed := provider.ObserveFunding(q.provider, q.upstreamHeaders, q.facts)
	e.ActualFundingSource, e.CreditsCost, e.CreditsUnit = observed.Source, observed.CreditsCost, observed.CreditsUnit
	e.UpstreamModel = c.Model
	e.ChannelGroupID = c.Group
	e.ChannelID = c.ID
	e.UpstreamCredentialID = c.Credential
	e.UpstreamOutcome = q.upstreamOutcome()
	e.UsageState = q.facts.UsageState
	resolve(e)
	e.ResponseModel = q.facts.Model
	e.ErrorCode, e.ErrorSummary = q.logError()

	out := q.out
	if len(out) == 0 {
		out = []byte(`{}`)
	}
	pricing := metering.Pricing{
		Policy: r.Policy, Base: r.Price, Currency: r.Currency, Effective: r.Effective, Multiplier: c.Multiplier,
	}
	if err := pricing.Apply(e, q.facts, out); err != nil {
		return err
	}
	return e.Meter()
}

func (s *Service) finish(q *attempt, r *http.Request) {
	if q.phase >= finalizing {
		return
	}
	incomplete := q.stage == transport.Responded && q.ev.UpstreamStatusCode < 400 && q.facts.Terminal == ""
	if q.phase == draining {
		s.leaveDrain(q.drain.Reason)
	} else if s.shutdown.Err() != nil && (q.ev.DeliveryOutcome != "delivered" || incomplete) {
		s.forced.Add(1)
		q.ev.DeliveryOutcome = "disconnected"
		q.ev.ErrorCode = "server_shutting_down"
		q.stopReason = "shutdown"
		s.ProxyLog.Info("proxy_request_forced_shutdown", "id", q.ev.ID, "protocol", q.ev.Protocol)
	}
	q.phase = finalizing
	defer func() { q.releaseAttempt(); s.routed.Add(-1); q.phase = finished }()
	q.projectLifecycle()
	defer func() {
		q.capture.Request(r, q.in.declaredTrailers)
		requestBody := q.out
		if len(requestBody) == 0 {
			requestBody = q.in.Body
		}
		if err := s.Diagnostics.RecordLifecycle(q.ev, q.capture, requestBody, q.facts, q.life); err != nil {
			slog.Warn("diagnostic record failed", "id", q.ev.ID)
		}
		q.capture = nil
	}()
	if err := q.complete(); err != nil {
		slog.Error("request_price_unavailable", "id", q.ev.ID)
		q.ev.Price = nil
		if err := q.ev.Meter(); err != nil {
			slog.Error("accounting_reconciliation_required", "id", q.ev.ID)
			return
		}
	}
	q.summarize(false)
	s.ProxyLog.Debug("proxy_dispatch_finished", "id", q.ev.ID, "attempt", q.number, "plan_generation", q.life.PlanGeneration, "checked_generation", q.checked, "stop_reason", q.stopReason)
	s.recordTerminal(q.ev, q.request)
	if q.ev.Outcome == "failed" && q.session != nil && q.session.rejected {
		s.bindings.forget(q.session)
	}
	if q.ev.Outcome == "succeeded" && q.session != nil {
		if q.ev.Operation == "responses-ws" && q.in.Previous != "" && q.session.hit != nil && !q.session.hit.matches(q.candidate.Candidate) {
			return
		}
		s.bindings.remember(q.session, q.candidate.Candidate, q.spec().Affinity != provider.PreferredAffinity)
	}
}
