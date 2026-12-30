package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func wsSubject(k *routing.Key) string { return k.ID + ":" + k.User }

func (s *Service) admitWS(r *http.Request, subject string, b []byte) (ws.Prepare, error) {
	start := time.Now().UTC()
	snap, key, e := s.authenticate(r)
	if e != nil {
		return nil, e
	}
	if wsSubject(key) != subject {
		return nil, problem("invalid_api_key")
	}
	if int64(len(b)) > snap.Settings.Limits.WS && snap.Settings.Limits.WS > 0 {
		return nil, problem("websocket_message_too_large")
	}
	_, release, e := s.admit(key, "responses-ws", 0)
	if e != nil {
		return nil, e
	}
	admittedAt := time.Now()
	client := clientinfo.FromHeader(r.Header, "responses-ws")
	headers := policy.Header(r.Header)
	in, err := policy.ParseInbound("responses-ws", b, headers, &client)
	if err == policy.ErrTier {
		in.Tier = "<invalid>"
	} else if err != nil {
		release()
		if err == policy.ErrModel {
			err = policy.ErrEmptyModel
		}
		return nil, invalidRequest(err)
	}
	req := &request{key: key, release: release, in: inbound{Request: in, headers: headers, client: client}}
	req.life.AdmittedMS = elapsed(start, admittedAt)
	return func(preferred ws.Route) (ws.Attempt, error) {
		return s.websocket(snap, req, r, preferred, start)
	}, nil
}

func (req *request) wsDenial(e *ws.Error) *ws.Error {
	if e == nil || req.in.Previous == "" {
		return e
	}
	switch e.Code {
	case "session_route_busy", "session_routing_unavailable", "session_identity_mapping_unavailable", "configuration_unavailable":
		e.PreserveContinuation = true
	case "accounting_unavailable":
		// Accounting may instead have failed while recording a permanent refusal before selection.
		e.PreserveContinuation = req.intent.ID != ""
	}
	return e
}

func (s *Service) websocket(snap *routing.Snapshot, req *request, r *http.Request, preferred ws.Route, start time.Time) (ws.Attempt, error) {
	ctx := r.Context()
	retry, e := s.prepare(snap, req, "responses-ws", r, preferred, start)
	if e != nil {
		if preferred.ClientModel == req.in.Model && preferred.SessionDigest == req.real.digest {
			req.wsDenial(e)
		}
		req.release()
		return ws.Attempt{}, e
	}
	if createSeed := ws.SessionSeed(ctx); createSeed != nil && req.in.Previous == "" && req.session != nil {
		*createSeed = req.session.digest
	}
	a, e := s.prepareWS(ctx, retry)
	if e != nil {
		if preferred.ClientModel == req.in.Model && preferred.SessionDigest == req.real.digest {
			req.wsDenial(e)
		}
		if retry.denial == nil {
			s.finish(retry.current, r)
			req.release()
			return a, e
		}
	}
	// Finish belongs to this create, even if a later dial selects another attempt.
	a.Finish = func(result ws.Result) {
		defer req.release()
		q := retry.current
		if q.stage == prepareFailed && q.ev.StatusCode != 0 {
			q.summarize(false)
			q.ev.StatusCode, q.ev.ErrorCode = result.Status, result.Code
			q.ev.DeliveryOutcome = result.DeliveryOutcome
			s.finish(q, r)
			return
		}
		q.timing = result.Timing
		q.source = "websocket"
		q.drain = result.Drain
		q.stage = result.Dispatch
		q.committed = result.Committed
		q.ev.DeliveryOutcome = result.DeliveryOutcome
		if result.UpstreamStatus != 0 {
			q.ev.UpstreamStatusCode = result.UpstreamStatus
		}
		q.ev.StatusCode = result.Status
		q.ev.ErrorCode = result.Code

		q.facts = result.Facts
		if result.Dispatch != transport.NotSent {
			handled := false
			if len(result.Terminal) > 0 && result.Facts.Terminal == "failed" {
				q.upstreamHeaders = frameHeaders(result.Terminal)
				handled = s.observeFailure(ctx, q, result.UpstreamStatus, result.Facts.FailureCode(), q.upstreamHeaders)
			}
			if !handled {
				q.executionFeedback(&snap.Settings, ctx.Err() == nil && s.shutdown.Err() == nil && q.phase != draining)
			}
		}
		s.finish(q, r)
	}
	if e != nil {
		return a, e
	}
	return a, nil
}

func (s *Service) prepareWS(ctx context.Context, retry *retryPlan) (ws.Attempt, *ws.Error) {
	for {
		a, err := s.wsAttempt(ctx, retry)
		q := retry.current
		q.prepared = time.Now()
		if err == nil {
			q.phase = dispatching
			q.stage = transport.NotSent
			return a, nil
		}
		var public *ws.Error
		if (q.in.Previous != "" || q.bound.locked) && errors.Is(err, provider.ErrUnavailable) {
			public = q.routeError("no_healthy_channel")
		} else if !errors.As(err, &public) {
			public = problem("upstream_unavailable")
		}
		q.ev.ErrorCode, q.ev.StatusCode = public.Code, public.Status
		if !errors.Is(err, provider.ErrUnavailable) || !retry.next(ctx) {
			if retry.denial != nil {
				public = retry.denial
				q.ev.ErrorCode, q.ev.StatusCode = public.Code, public.Status
			}
			return a, public
		}
	}
}

func (s *Service) wsAttempt(ctx context.Context, retry *retryPlan) (ws.Attempt, error) {
	var a ws.Attempt
	var err error
	q := retry.current
	c := q.candidate
	req, err := s.prepareUpstream(ctx, q)
	if err != nil {
		return a, err
	}
	defer req.Body.Close()
	a.Body, err = io.ReadAll(req.Body)
	if err != nil {
		return a, err
	}
	a.Dialer, err = s.client(c.Candidate)
	if err != nil {
		return a, err
	}
	a.Header = req.Header
	a.FilterClientMetadata = c.FilterClientMetadata
	a.URL = req.URL.String()
	a.Transform = c.Plan.EventJSON
	a.Route = ws.Route{ID: c.ID, Model: c.Model, Provider: c.Provider, Credential: c.Credential, ClientModel: q.in.Model, SessionDigest: q.real.digest}
	if q.identityMap != nil {
		a.Route.Mapping = q.identityMap.Handshake
		a.PostProcess = func(payload []byte) []byte {
			return q.identityMap.RestoreResponseJSON(ctx, payload)
		}
	}
	a.Observer = q.provider.Observer("responses-ws", true)
	if q.capture != nil {
		a.Observer.CaptureDiagnostics()
	}
	a.Session = routing.SessionFor(q.key, c.Candidate)
	if q.real.apiKey == "" && (c.UpstreamSessionHeader != "" || provider.UsesSessionSeed(q.provider, q.in.client.Client)) {
		a.Route.FormatWindow = q.window
	}
	identity, _ := json.Marshal([]any{c.Provider, c.Transport, c.Credential, c.Secret, c.Auth, c.Header, c.DataHash, c.Proxy, c.Settings, c.Compression, c.SessionIdentityMappingEnabled})
	a.Identity = fmt.Sprintf("%x", sha256.Sum256(identity))
	a.StreamTimeout = c.Idle
	a.OnDrain = func() { s.enterDrain(q) }
	a.ValidUntil = c.ValidUntil()
	lockedHandshake := func() *ws.Error {
		if q.bound.locked && q.in.Previous == "" && !s.Runtime.Stopped() {
			return problem("session_channel_unavailable")
		}
		return nil
	}
	a.DialResult = func(err error) *ws.Error {
		switch {
		case err == nil:
			c.Headers()
		case ctx.Err() != nil || s.shutdown != nil && s.shutdown.Err() != nil:
			return nil
		case err == ws.ErrConnect:
			q.pathFailed = true
			c.ConnectionFailed(retry.cfg)
		case errors.Is(err, transport.ErrUpstreamResponse), transport.Classify(err) == transport.Responded:
			c.ExecutionFailed(retry.cfg)
			return lockedHandshake()
		case isTimeout(err):
			c.ExecutionFailed(retry.cfg)
			return lockedHandshake()
		}
		return nil
	}
	a.FreshConnection = c.FreshConnection
	a.Rejected = func(res *http.Response) *ws.Error {
		q.ev.UpstreamStatusCode = res.StatusCode
		q.upstreamHeaders = res.Header.Clone()
		if ctx.Err() != nil || s.shutdown != nil && s.shutdown.Err() != nil {
			return nil
		}
		if res.StatusCode < 400 {
			c.ExecutionFailed(retry.cfg)
		} else {
			s.observeHTTP(ctx, q, res, retry.cfg)
		}
		return lockedHandshake()
	}
	a.PermitDial = func(ctx context.Context) *ws.Error { return s.permitDial(ctx, q) }
	a.Permit = func(ctx context.Context) *ws.Error {
		denied := s.permitDispatch(ctx, q)
		// Cancellation also exits permit with configuration_unavailable.
		if denied == nil || ctx.Err() != nil || s.shutdown.Err() != nil {
			return denied
		}
		return q.wsDenial(denied)
	}
	a.OnDispatch = func() { q.stage = transport.Uncertain }
	a.Observe = func(frame []byte) {
		if q == retry.current && q.phase == dispatching {
			q.phase = relaying
			q.stage = transport.Responded
		}
		q.capture.WebSocketFrame(frame)
	}
	a.Retry = func(reason error) (*ws.Attempt, *ws.Error) {
		if q != retry.current || q.stage != transport.NotSent || ctx.Err() != nil || s.shutdown != nil && s.shutdown.Err() != nil {
			return nil, nil
		}
		switch {
		case errors.Is(reason, provider.ErrUnavailable):
			q.stage = prepareFailed
		case reason != ws.ErrConnect && reason != ws.ErrNotSent:
			return nil, nil
		}
		if !retry.next(ctx) {
			if retry.denial == nil && (q.pathFailed || errors.Is(reason, provider.ErrUnavailable)) {
				return nil, lockedHandshake()
			}
			return nil, retry.denial
		}
		next, e := s.prepareWS(ctx, retry)
		if e != nil {
			return nil, retry.denial
		}
		return &next, nil
	}
	return a, nil
}

func frameHeaders(raw []byte) http.Header {
	var frame struct {
		Headers map[string]any `json:"headers"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&frame) != nil || len(frame.Headers) == 0 {
		return nil
	}
	h := make(http.Header)
	for k, v := range frame.Headers {
		switch value := v.(type) {
		case string:
			h.Set(k, value)
		case json.Number:
			if http.CanonicalHeaderKey(k) == "Retry-After" {
				h.Set(k, value.String())
			}
		}
	}
	return h
}
