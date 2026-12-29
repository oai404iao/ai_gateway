package relay

import (
	"context"

	"github.com/oai404iao/ai_gateway/internal/ws"
)

func (s *Service) permitDial(ctx context.Context, q *attempt) *ws.Error {
	current, e := q.real.read(ctx, s.DB)
	if denied := s.permit(ctx, q); denied != nil {
		return denied
	}
	if e != nil {
		return e
	}
	return current.conflict(q.candidate.Channel, q.bound.revision)
}

func (s *Service) permitDispatch(ctx context.Context, q *attempt) *ws.Error {
	if q.real.apiKey != "" {
		if e := s.permit(ctx, q); e != nil {
			return e
		}
		c := q.candidate
		bound, e := q.real.confirm(ctx, s.DB, c.Channel, c.LockSession, q.bound.revision)
		if e != nil {
			q.stopReason = e.Code
			q.capture = nil
			return e
		}
		switch {
		case bound.locked:
			q.life.BindingDecision = "locked"
		case bound.revision == 1:
			q.life.BindingDecision = "bound"
		case q.bound.channel != "" && q.bound.channel != bound.channel:
			q.life.BindingDecision = "migrated"
		default:
			q.life.BindingDecision = "retained"
		}
		q.bound = bound
		s.ProxyLog.Debug("proxy_session_confirmed", "id", q.ev.ID, "attempt", q.number, "locked", bound.locked)
	}
	return s.permit(ctx, q)
}

func (q *attempt) routeError(code string) *ws.Error {
	if code == "model_not_found" || code == "no_healthy_channel" {
		if q.bound.locked {
			return problem("session_channel_unavailable")
		}
		if q.ev.Operation == "responses-ws" && q.in.Previous != "" {
			return problem("previous_response_not_found")
		}
	}
	return problem(code)
}

func (s *Service) permit(ctx context.Context, q *attempt) *ws.Error {
	deny := func(code string) *ws.Error {
		if s.Runtime.Stopped() {
			q.stopReason = "shutdown"
			q.capture = nil
			return ws.ShuttingDown()
		}
		q.stopReason = code
		q.capture = nil
		return q.routeError(code)
	}
	for ctx.Err() == nil && s.shutdown.Err() == nil {
		snap := s.Runtime.View()
		if snap != nil {
			q.checked = snap.Generation
		}
		k, route, reason := s.State.Authority(snap, q.key, q.route, q.in.Tier)
		if reason != "" {
			return deny(reason)
		}
		c, reason := route.Target(k, q.candidate.Candidate, q.in.client.Client)
		if c == nil {
			q.life.Exclude(reason, nil)
			if q.bound.locked && q.ev.Operation == "responses-ws" && q.in.Previous != "" && s.State.CanPick(route, k, q.preference()) {
				return deny("previous_response_not_found")
			}
			return deny("model_not_found")
		}
		until, reason := q.candidate.Funding(c, k)
		if reason != "" {
			return deny(reason)
		}
		if ctx.Err() != nil || s.shutdown.Err() != nil {
			break
		}
		if !s.Ledger.CanDispatch() {
			return deny("accounting_unavailable")
		}
		if ok, again := s.Runtime.Confirm(snap, k.Expires, c.TokenExpiry, q.candidate.ValidUntil(), until); again {
			continue
		} else if !ok {
			if !k.Expires.IsZero() && snap.Resolve(k) == nil {
				return deny("invalid_api_key")
			}
			return deny("no_healthy_channel")
		}
		return nil
	}
	return deny("configuration_unavailable")
}
