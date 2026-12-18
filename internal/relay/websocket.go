package relay

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func (s *Service) websocket(_ context.Context, r *http.Request, b []byte, preferred ws.Route) (ws.Attempt, error) {
	var a ws.Attempt
	start := time.Now().UTC()
	snap := s.Runtime.Current()
	if int64(len(b)) > snap.Settings.Limits.WS && snap.Settings.Limits.WS > 0 {
		return a, problem("websocket_message_too_large")
	}
	key, e := authenticate(snap, r)
	if e != nil {
		return a, e
	}
	release, e := s.admit(key)
	if e != nil {
		return a, e
	}
	in, err := policy.Parse("responses-ws", b, r.Header)
	if err == policy.ErrTier {
		in.Tier = "<invalid>"
	} else if err != nil {
		release()
		if err == policy.ErrModel {
			err = policy.ErrEmptyModel
		}
		return a, invalidRequest(err)
	}
	q, e := s.prepare(snap, key, "responses-ws", in, r.Header, routing.Identity(preferred), start)
	if e != nil {
		release()
		return a, e
	}
	retry := &retryPlan{service: s, q: q, cfg: &snap.Settings}
	a, err = s.wsAttempt(r, retry)
	if err != nil {
		s.finish(q)
		release()
		return a, err
	}
	a.Finish = func(result ws.Result) {
		defer release()
		q.ev.Outcome = result.Outcome
		q.ev.StatusCode = result.Status
		q.ev.ErrorCode = result.Code
		q.uncertain = result.Uncertain
		switch result.Code {
		case "upstream_websocket_handshake_failed":
			q.candidate.Headers()
		case "stream_idle_timeout":
			q.candidate.ProbeFailed(&snap.Settings)
		}
		if result.Observation != nil {
			q.facts = result.Observation.Facts
		} else if len(result.Terminal) > 0 {
			obs := upstream.NewObserver("responses", true)
			if q.capture != nil {
				obs.CaptureDiagnostics()
			}
			obs.Push([]byte("data: "))
			obs.Push(result.Terminal)
			obs.Push([]byte("\n\n"))
			q.facts = obs.Finish()
		}
		s.finish(q)
	}
	return a, nil
}

func (s *Service) wsAttempt(r *http.Request, retry *retryPlan) (ws.Attempt, error) {
	var a ws.Attempt
	var err error
	q := retry.q
	c := q.candidate
	q.out, err = q.in.ForModel(c.Model)
	if err == nil {
		q.out, err = c.Plan.RequestJSON(q.out)
	}
	a.Header = q.headers(r)
	a.Transform = c.Plan.EventJSON
	if err != nil || a.Header == nil {
		return a, failure(400, "invalid_request", "body", "Request transform could not be applied.")
	}
	a.Route = ws.Route(c.Identity())
	identity, _ := json.Marshal([]any{c.Revision, c.Credential, c.Secret, c.Account, c.Fedramp, c.Proxy, c.Settings, c.Compression})
	a.Identity = fmt.Sprintf("%x", sha256.Sum256(identity))
	a.URL = "ws" + strings.TrimPrefix(q.target(r), "http")
	a.Body = q.out
	a.Header.Del("Content-Type")
	a.StreamTimeout = c.Idle
	a.Client = s.client(c.Candidate)

	if c.Connector == "codex" {
		a.Dial = func(ctx context.Context) (ws.Upstream, error) {
			if s.Connector == nil {
				return nil, connector.ErrUnavailable
			}
			socket, err := s.Connector.Socket(ctx, retry.cfg.Limits.WS)
			if err != nil {
				return nil, connector.ErrUnavailable
			}
			return socket, nil
		}
		a.Begin = func(_ context.Context, u ws.Upstream) error {
			external := u.(*connector.Socket)
			cmd := q.command(r, retry.retries+1, a.Header)
			if q.session == nil {
				cmd.Metadata["affinity_hash"] = external.Session()
			}
			external.Begin(cmd)
			return nil
		}
	} else {
		a.Begin = func(context.Context, ws.Upstream) error { c.Headers(); return nil }
	}
	a.Observe = func(frame []byte) {
		q.capture.WebSocketFrame(frame)
		if q.ev.TTFTMS == nil {
			if c.Connector == "codex" {
				c.Headers()
			}
			ms := int(time.Since(q.ev.StartedAt).Milliseconds())
			q.ev.TTFTMS = &ms
		}
	}
	a.Retry = func(reason error) (ws.Attempt, bool) {
		if reason == connector.ErrConnect {
			c.ConnectionFailed(retry.cfg)
		}
		if !retry.next(reason == connector.ErrUnavailable) {
			return ws.Attempt{}, false
		}
		next, e := s.wsAttempt(r, retry)
		return next, e == nil
	}
	return a, nil
}
