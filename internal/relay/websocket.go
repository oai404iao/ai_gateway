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
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func (s *Service) websocket(_ context.Context, r *http.Request, b []byte, preferred string) (ws.Attempt, error) {
	var a ws.Attempt
	start := time.Now().UTC()
	snap := s.Runtime.Current()
	if int64(len(b)) > snap.Settings.Limits.WS && snap.Settings.Limits.WS > 0 {
		return a, problem(413, "websocket_message_too_large")
	}
	key, e := authenticate(snap, r)
	if e != nil {
		return a, e
	}
	release, code := s.State.Admit(key)
	if code != "" {
		return a, problem(429, code)
	}
	in, err := policy.Parse("responses-ws", b, r.Header)
	if err != nil {
		release()
		return a, problem(400, "invalid_body")
	}
	q, e := s.prepare(snap, key, "responses-ws", in, r.Header, preferred, start)
	if e != nil {
		release()
		return a, e
	}
	c := q.candidate
	q.out, err = in.ForModel(c.Model)
	if err == nil {
		q.out, err = c.Plan.RequestJSON(q.out)
	}
	a.Header = q.headers(r)
	a.Transform = c.Plan.EventJSON
	if err != nil || a.Header == nil || c.Connector == "codex" && s.Connector == nil {
		s.finish(q)
		release()
		return a, problem(503, "websocket_unavailable")
	}
	a.RouteID = c.ID
	identity, _ := json.Marshal([]any{c.Revision, c.Credential, c.Secret, c.Account, c.Fedramp, c.Proxy, c.Settings, c.Compression})
	a.Identity = fmt.Sprintf("%x", sha256.Sum256(identity))
	a.URL = "ws" + strings.TrimPrefix(q.target(r), "http")
	a.Body = q.out
	a.Header.Del("Content-Type")
	a.StreamTimeout = c.Idle
	a.Client = s.client(c)

	if c.Connector == "codex" {
		a.Dial = func(ctx context.Context) (ws.Upstream, error) {
			return s.Connector.Socket(ctx, snap.Settings.Limits.WS)
		}
		a.Begin = func(_ context.Context, u ws.Upstream) error {
			external := u.(*connector.Socket)
			cmd := q.command(r, 1, a.Header)
			if q.session == nil {
				cmd.Metadata["affinity_hash"] = external.Session()
			}
			external.Begin(cmd)
			return nil
		}
	}
	a.Observe = func(_ []byte) {
		if q.ev.TTFTMS == nil {
			ms := int(time.Since(start).Milliseconds())
			q.ev.TTFTMS = &ms
		}
	}
	a.Finish = func(result ws.Result) {
		defer release()
		q.ev.Outcome = result.Outcome
		q.ev.StatusCode = result.Status
		q.ev.ErrorCode = result.Code
		q.uncertain = result.Uncertain
		if result.Observation != nil {
			q.facts = result.Observation.Facts
		} else if len(result.Terminal) > 0 {
			obs := upstream.NewObserver("responses", true)
			obs.Push([]byte("data: "))
			obs.Push(result.Terminal)
			obs.Push([]byte("\n\n"))
			q.facts = obs.Finish()
		}
		s.finish(q)
	}
	return a, nil
}
