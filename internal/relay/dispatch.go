package relay

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/sessionheader"
	"github.com/oai404iao/ai_gateway/internal/sessionmap"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func (s *Service) httpAttempt(w http.ResponseWriter, r *http.Request, retry *retryPlan) bool {
	q := retry.current
	c := q.candidate
	deadline, _ := r.Context().Deadline()
	ctx, cancel := context.WithDeadline(context.WithoutCancel(r.Context()), deadline)
	defer cancel()
	shutdown := context.AfterFunc(s.shutdown, cancel)
	defer shutdown()
	stopClient := context.AfterFunc(r.Context(), cancel)
	defer stopClient()
	if r.Context().Err() != nil || s.shutdown.Err() != nil {
		q.ev.DeliveryOutcome = "disconnected"
		q.ev.StatusCode = 499
		return false
	}
	res, stage, err := s.dispatch(ctx, q)
	q.stage = stage
	if res != nil {
		defer res.Body.Close()
		q.ev.UpstreamStatusCode = res.StatusCode
		c.Headers()
	}
	if r.Context().Err() != nil || s.shutdown.Err() != nil {
		q.ev.DeliveryOutcome = "disconnected"
		q.ev.StatusCode = 499
		return false
	}
	switch {
	case stage == transport.NotSent && errors.Is(err, transport.ErrConnection):
		q.pathFailed = true
		c.ConnectionFailed(retry.cfg)
	case err != nil && stage == transport.Uncertain && errors.Is(err, transport.ErrUpstreamResponse):
		c.ExecutionFailed(retry.cfg)
	case err != nil && stage == transport.Responded:
		c.ExecutionFailed(retry.cfg)
	case err == nil && res.StatusCode >= 400:
		timer := time.AfterFunc(c.Idle, cancel)
		s.observeHTTP(r.Context(), q, res, retry.cfg)
		timer.Stop()
		if s.shutdown.Err() != nil {
			q.ev.DeliveryOutcome, q.ev.StatusCode = "disconnected", 499
			return false
		}
	}
	if (stage != prepareFailed || errors.Is(err, provider.ErrUnavailable)) && retry.next(r.Context()) {
		return true
	}
	if retry.denial != nil {
		err = retry.denial
	} else if q.bound.locked && (q.pathFailed || errors.Is(err, provider.ErrUnavailable)) && !s.Runtime.Stopped() {
		err = problem("session_channel_unavailable")
	}
	var local *ws.Error
	denied := errors.As(err, &local)
	notSent := stage == transport.NotSent || stage == prepareFailed
	if prior := retry.lastResponse; prior != nil && (denied || notSent && prior.sampledResponse != nil) {
		q.ev.ErrorCode = "upstream_unavailable"
		if denied {
			q.ev.ErrorCode = local.Code
		}
		q.summarize(false)
		q.releaseAttempt()
		q = prior
		retry.current = q
		if q.sampledResponse != nil {
			res, err = q.sampledResponse, nil
		}
	}
	if err != nil {
		p := dispatchError(err, ctx.Err() != nil)
		if denied {
			p = local
		}
		q.ev.ErrorCode, q.ev.StatusCode = p.Code, p.Status
		writeErr := p.WriteHTTP(w)
		if denied || errors.Is(err, body.ErrStorage) {
			q.ev.DeliveryOutcome = "delivered"
			if writeErr != nil {
				q.ev.DeliveryOutcome = "write_failed"
			}
		}
		return false
	}
	q.phase = relaying
	s.copyResponse(w, r, res, q, ctx, cancel, stopClient, retry.cfg)
	return false
}
func (s *Service) prepareUpstream(ctx context.Context, q *attempt) (*http.Request, error) {
	c := q.candidate
	entry, ok := q.route.Providers().Lookup(c.Provider)
	p := entry.Provider()
	if !ok {
		return nil, provider.ErrUnavailable
	}
	q.provider = p
	h := q.in.headers.Clone()
	invalid := failure(400, "invalid_request", "body", "Request transform could not be applied.")
	if q.in.edit == nil {
		var err error
		if q.in.Model == c.Model {
			q.out = bytes.Clone(q.in.Body)
		} else {
			q.out, err = q.in.ForModel(c.Model)
		}
		if err != nil {
			return nil, invalid
		}
	}
	scope := sessionheader.Scope{KeyID: q.key.ID, Digest: q.real.digest, Window: q.window}
	upstreamPath := q.in.path
	if q.ev.Operation == "gemini_generate_content" {
		if prefix, _, action, ok := parseGeminiTarget(q.in.path); ok {
			upstreamPath = prefix + c.Model + ":" + action
		}
	}
	in := provider.Input{
		ID: q.ev.ID, Base: c.Base, Path: upstreamPath, Query: q.in.query, Operation: q.ev.Operation,
		Credential:  provider.Credential{ID: c.Credential, Kind: c.Auth, Token: c.Secret, Header: c.Header, Data: c.Data},
		Compression: c.Compression, Headers: h, Settings: c.Settings,
		Client: q.in.client.Client, Stream: q.in.Stream, Body: q.out,
		FilterClientMetadata: c.FilterClientMetadata, TierFromHeader: q.in.TierFromHeader,
	}
	if provider.UsesSessionSeed(p, in.Client) {
		in.SessionSeed = new(scope.Seed(uuid.MustParse(c.Channel)))
	}
	if in.PrepareTransform(p, c.Plan) != nil {
		return nil, invalid
	}
	if q.in.edit == nil {
		q.out = in.Body
	}
	if c.Credential != "" && c.SessionIdentityMappingEnabled {
		rewritten, mapping, err := sessionmap.RewriteRequest(ctx, sessionmap.NewStore(s.DB), c.Credential, in.Operation, in.Headers, in.Body, q.in.client.SessionID)
		if err != nil {
			return nil, problem("session_identity_mapping_unavailable")
		}
		in.Body = rewritten
		q.identityMap = mapping
		in.MappedCacheKey = mapping.MappedCacheKey()
		mapped := mapping.Session(q.in.client.SessionID)
		if mapped == "" {
			mapped = q.resumedMappedSessionID
		}
		if mapped != "" {
			in.MappedSessionID = mapped
			scope.MappedSessionID = mapped
			q.mappedSessionID = mapped
		}
	}
	if in.ApplyRequestHeaders(c.Plan, c.UpstreamUserAgent) != nil {
		return nil, invalid
	}
	if in.Operation == "responses-ws" {
		in.Affinity = ws.SessionSeed(ctx)
	} else if q.session != nil {
		in.Affinity = &q.session.digest
	}
	if q.in.edit != nil {
		upload, t, err := q.in.edit.OpenForChannel(c.Model, c.FilterClientMetadata)
		if err != nil {
			return nil, err
		}
		in.Upload = upload
		in.NewEditFile = q.in.edit.NewOutput
		h.Set("Content-Type", t)
	} else {
		checked, err := policy.Parse(in.Operation, in.Body, h)
		modelOK := checked.Model == c.Model || (in.Operation == "gemini_generate_content" && checked.Model == "")
		streamOK := checked.Stream == q.in.Stream || in.Operation == "gemini_generate_content"
		if err != nil || !modelOK || !streamOK || checked.Tier != q.in.Tier || checked.Previous != q.in.Previous {
			return nil, invalid
		}
	}
	if !c.Valid() {
		if in.Upload != nil {
			in.Upload.Close()
		}
		return nil, provider.ErrUnavailable
	}
	req, err := p.Prepare(ctx, in)
	if err != nil {
		return nil, err
	}
	if provider.Validate(req, c.Base) != nil || req.Body == nil || (req.Method == http.MethodGet) != (in.Operation == "responses-ws") {
		if req != nil && req.Body != nil {
			req.Body.Close()
		}
		return nil, provider.ErrInvalid
	}
	if !c.Valid() {
		req.Body.Close()
		return nil, provider.ErrUnavailable
	}
	if err := scope.Inject(req, c.Candidate, p); err != nil {
		req.Body.Close()
		return nil, err
	}
	switch {
	case c.UpstreamSessionHeader == "":
		q.life.UpstreamSessionMode = "none"
	case q.real.apiKey != "":
		q.life.UpstreamSessionMode = "real"
	default:
		q.life.UpstreamSessionMode = "format"
	}
	return req, nil
}
func (s *Service) dispatch(ctx context.Context, q *attempt) (*http.Response, transport.State, error) {
	tr, err := s.client(q.candidate.Candidate)
	var req *http.Request
	if err == nil {
		req, err = s.prepareUpstream(ctx, q)
	}
	q.prepared = time.Now()
	if err != nil {
		return nil, prepareFailed, err
	}
	if ctx.Err() != nil {
		req.Body.Close()
		return nil, prepareFailed, ctx.Err()
	}
	q.phase = dispatching
	if q.candidate.FreshConnection {
		req = req.WithContext(transport.WithFreshConnection(req.Context()))
	}
	req = req.WithContext(transport.WithSendExpiry(req.Context(), q.candidate.ValidUntil()))
	if p := s.permitDispatch(ctx, q); p != nil {
		req.Body.Close()
		return nil, prepareFailed, p
	}
	res, err := tr.RoundTripTimed(req, &q.timing.Dispatched, &q.timing.FirstByte)
	if err != nil {
		if errors.Is(err, transport.ErrExpired) {
			return nil, prepareFailed, provider.ErrUnavailable
		}
		return nil, transport.Classify(err), err
	}
	q.headersAt = time.Now()
	return res, transport.Responded, nil
}
