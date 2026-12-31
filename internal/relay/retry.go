package relay

import (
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
	p.current.ev.TargetOperation = p.current.targetOperation()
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
	spec, _ := q.route.Providers().Operation(q.candidate.Provider, q.targetOperation())
	return spec
}

func (p *retryPlan) next(ctx context.Context) bool {
	q := p.current
	if q.createStarted {
		q.stopReason = "create_started"
		return false
	}
	if q.bridge != nil && q.bridge.Rejected != nil {
		q.stopReason = "ws_handshake"
		return false
	}
	stage := q.stage
	c := q.candidate
	stop := func(reason string) bool { q.stopReason = reason; return false }
	q.unavailable = stage == prepareFailed
	switch {
	case p.service.Runtime != nil && p.service.Runtime.Stopped(), p.service.shutdown != nil && p.service.shutdown.Err() != nil:
		return stop("shutdown")
	case ctx.Err() != nil:
		return stop("cancelled")
	case q.committed:
		return stop("committed")
	case q.phase >= draining:
		return stop("draining")
	case q.in.Previous != "":
		return stop("continuation")
	}
	spec := q.spec()
	if q.session != nil && q.session.hit != nil && (q.session.hit.strict || q.session.hit.candidate == c.Identity() && spec.Affinity != provider.PreferredAffinity) {
		return stop("strict_binding")
	}
	switch stage {
	case prepareFailed:
	case transport.Responded:
		status := q.ev.UpstreamStatusCode
		if q.ev.Operation == "responses-ws" {
			return stop("ws_handshake")
		}
		if status < 400 {
			return stop("response_started")
		}
		if !slices.Contains(p.cfg.Retry.Status, status) {
			return stop("status_not_configured")
		}
		fallthrough
	case transport.NotSent:
		switch {
		case spec.Retry != provider.BeforeCommitOnly:
			return stop("provider_policy")
		case q.in.edit != nil || len(q.in.Body) == 0:
			return stop("body_not_replayable")
		case !p.cfg.Retry.Enabled:
			return stop("disabled")
		case p.retries >= p.cfg.Retry.Max:
			return stop("budget_exhausted")
		}
	default:
		return stop("unknown_dispatch")
	}
	if (q.ev.Operation == "responses" || q.ev.Operation == "responses-ws") && hasContinuation(q.in.Body) {
		return stop("continuation")
	}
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
		if stage != transport.Responded {
			p.denial = e
			q.capture = nil
		}
		return stop(e.Code)
	}
	if p.service.Runtime != nil {
		snap := p.service.Runtime.View()
		key, current, reason := p.service.State.Authority(snap, q.key, q.route, q.in.Tier)
		if p.service.Runtime.Stopped() {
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
	bound, e := q.real.read(ctx, p.service.DB)
	if e != nil {
		return deny(e)
	}
	q.bound = bound
	next := p.service.State.Pick(q.route, q.key, p.tried, q.preference())
	if next == nil {
		return stop("no_alternative")
	}
	q.leaveChannel()
	if stage != prepareFailed {
		p.retries++
	}
	p.service.ProxyLog.Info("proxy_request_retry", "id", q.ev.ID, "operation", q.ev.Operation, "attempt", q.number+1, "prepare_failed", stage == prepareFailed)
	if !p.start(q.request, next, q.number+1) {
		return deny(problem("session_route_busy"))
	}
	if stage == transport.Responded && (p.lastResponse == nil || p.lastResponse.sampledResponse == nil) {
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
