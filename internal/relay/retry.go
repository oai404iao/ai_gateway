package relay

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

type retryPlan struct {
	service      *Service
	current      *attempt
	lastResponse *attempt
	denial       *ws.Error
	cfg          *routing.Settings
	tried        map[routing.Identity]string
	retries      int
}

const prepareFailed transport.State = -1

func (p *retryPlan) start(req *request, c *routing.Lease, number int) bool {
	leave, ok := p.service.sessions.acquire(req.real, c.Channel)
	if !ok {
		c.Release()
		return false
	}
	req.phase = preparing
	req.life.UpstreamSessionMode = "not_prepared"
	p.current = &attempt{request: req, number: number, started: time.Now(),
		candidate: c, leaveSession: leave, stage: prepareFailed, ev: req.intent,
		capture: p.service.Diagnostics.Begin(p.cfg.Diagnostics, req.intent.Operation)}
	p.current.ev.TargetOperation = cmp.Or(c.TargetOperation, req.intent.Operation)
	p.current.ev.Dispatch = "http_full"
	if req.intent.Operation == "responses-ws" {
		p.current.ev.Dispatch = "websocket"
	}
	return true
}

func (q *attempt) releaseAttempt() {
	q.candidate.Release()
	q.leaveChannel()
}

func (q *attempt) leaveChannel() {
	if q.leaveSession != nil {
		q.leaveSession()
		q.leaveSession = nil
	}
}

func (q *attempt) spec() provider.OperationSpec {
	spec, _ := q.route.Providers().Operation(q.candidate.Provider, q.ev.TargetOperation)
	return spec
}

type retryAction uint8

const (
	stopRetry retryAction = iota
	reselectCandidate
	retryWithBudget
)

func (q *attempt) bridgeStopReason() string {
	switch {
	case q.createStarted:
		return "create_started"
	case q.bridge != nil && q.bridge.Rejected != nil:
		return "ws_handshake"
	}
	return ""
}

func (q *attempt) retryEligibility(cfg *routing.Settings, used int, shutdown, cancelled bool) (retryAction, string) {
	switch {
	case shutdown:
		return stopRetry, "shutdown"
	case cancelled:
		return stopRetry, "cancelled"
	case q.committed:
		return stopRetry, "committed"
	case q.phase >= draining:
		return stopRetry, "draining"
	case q.in.Previous != "":
		return stopRetry, "continuation"
	}
	spec := q.spec()
	if q.session != nil && q.session.hit != nil {
		hit := q.session.hit
		if hit.strict || hit.candidate == q.candidate.Identity() && spec.Affinity != provider.PreferredAffinity {
			return stopRetry, "strict_binding"
		}
	}
	var action retryAction
	switch q.stage {
	case prepareFailed:
		action = reselectCandidate
	case transport.Responded:
		status := q.ev.UpstreamStatusCode
		switch {
		case q.ev.Operation == "responses-ws":
			return stopRetry, "ws_handshake"
		case status < 400:
			return stopRetry, "response_started"
		case !slices.Contains(cfg.Retry.Status, status):
			return stopRetry, "status_not_configured"
		}
		fallthrough
	case transport.NotSent:
		switch {
		case spec.Retry != provider.BeforeCommitOnly:
			return stopRetry, "provider_policy"
		case q.in.edit != nil || len(q.in.Body) == 0:
			return stopRetry, "body_not_replayable"
		case !cfg.Retry.Enabled:
			return stopRetry, "disabled"
		case used >= cfg.Retry.Max:
			return stopRetry, "budget_exhausted"
		}
		action = retryWithBudget
	default:
		return stopRetry, "unknown_dispatch"
	}
	if (q.ev.Operation == "responses" || q.ev.Operation == "responses-ws") && hasContinuation(q.in.Body) {
		return stopRetry, "continuation"
	}
	return action, ""
}

func (p *retryPlan) next(ctx context.Context) bool {
	q := p.current
	stop := func(reason string) bool { q.stopReason = reason; return false }
	if reason := q.bridgeStopReason(); reason != "" {
		return stop(reason)
	}
	q.unavailable = q.stage == prepareFailed
	s := p.service
	shutdown := s.Runtime != nil && s.Runtime.Stopped() || s.shutdown != nil && s.shutdown.Err() != nil
	cancelled := !shutdown && ctx.Err() != nil
	action, reason := q.retryEligibility(p.cfg, p.retries, shutdown, cancelled)
	if action == stopRetry {
		return stop(reason)
	}
	c := q.candidate
	if p.tried == nil {
		p.tried = make(map[routing.Identity]string)
	}
	p.tried[c.Identity()] = "tried"
	if q.pathFailed || q.resource != "" {
		for _, other := range q.route.Candidates {
			if p.tried[other.Identity()] != "" {
				continue
			}
			if q.pathFailed && c.SamePath(other) {
				p.tried[other.Identity()] = "same_path"
			} else if c.SameResource(other, q.resource) {
				p.tried[other.Identity()] = "same_resource"
			}
		}
	}
	c.Release()
	deny := func(e *ws.Error) bool {
		if q.stage != transport.Responded {
			p.denial = e
			q.capture = nil
		}
		return stop(e.Code)
	}
	if s.Runtime != nil {
		snap := s.Runtime.View()
		key, current, reason := s.State.Authority(snap, q.key, q.route, q.in.Tier)
		if s.Runtime.Stopped() {
			return stop("shutdown")
		}
		if reason != "" {
			return deny(q.routeError(reason))
		}
		for _, candidate := range q.route.Candidates {
			if _, reason := current.Target(key, candidate, q.in.client.Client); reason != "" {
				p.tried[candidate.Identity()] = reason
			}
		}
	}
	bound, e := q.real.read(ctx, s.DB)
	if e != nil {
		return deny(e)
	}
	q.bound = bound
	next := s.State.Pick(q.route, q.key, p.tried, q.preference())
	if next == nil {
		return stop("no_alternative")
	}
	q.leaveChannel()
	if action == retryWithBudget {
		p.retries++
	}
	s.ProxyLog.Info("proxy_request_retry", "id", q.ev.ID, "operation", q.ev.Operation, "attempt", q.number+1, "prepare_failed", action == reselectCandidate)
	if !p.start(q.request, next, q.number+1) {
		return deny(problem("session_route_busy"))
	}
	if q.stage == transport.Responded && (p.lastResponse == nil || p.lastResponse.sampledResponse == nil) {
		p.lastResponse = q
	}
	q.summarize(true)
	return true
}

func hasContinuation(body []byte) bool {
	var input struct {
		Previous json.RawMessage `json:"previous_response_id"`
	}
	return json.Unmarshal(body, &input) != nil || len(input.Previous) != 0 && string(input.Previous) != "null"
}
