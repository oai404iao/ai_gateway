package relay

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

type continuationAttempt struct {
	turn           *provider.PreparedTurn
	bridge         *ws.BridgeTurn
	createStarted  bool
	recorder       *continuation.Recorder
	raw, delivered *upstream.Presentation
}

func (s *Service) prepareContinuation(ctx context.Context, q *attempt, p provider.Provider, in provider.Input) (*http.Request, error) {
	adapter, ok := p.(provider.ResponsesBridge)
	mode := q.candidate.ResponsesContinuation
	if !ok || mode != "observe" && mode != "auto" || in.Operation != "responses" || !in.Stream ||
		q.in.Previous != "" || q.real.apiKey == "" || q.in.client.Conflict ||
		!continuation.ValidJSON(q.in.received) || !continuation.ValidJSON(in.Body) {
		return p.Prepare(ctx, in)
	}
	for _, value := range q.in.headers.Values("X-Codex-Turn-Metadata") {
		meta := bytes.TrimSpace([]byte(value))
		if len(meta) == 0 || meta[0] != '{' || !continuation.ValidJSON(meta) {
			return p.Prepare(ctx, in)
		}
	}
	turn, err := adapter.PrepareTurn(ctx, in)
	if err != nil {
		return nil, err
	}
	q.turn = turn
	return turn.HTTP, nil
}

// Provider filtering can erase branch identity. Partition only the bridge pool,
// without changing the session binding or forwarding these client hints.
func bridgeSession(session [32]byte, headers http.Header) [32]byte {
	parts := []string{string(session[:])}
	for _, name := range []string{"Thread-Id", "Thread_Id", "X-Codex-Window-Id", "X-Codex-Parent-Thread-Id", "X-OpenAI-Subagent", "X-Opencode-Parent-Session-Id", "X-Parent-Session-Id"} {
		for _, value := range headers.Values(name) {
			parts = append(parts, name, value)
		}
	}
	return continuation.Scope(parts...)
}

func (s *Service) tryContinuation(ctx context.Context, q *attempt, tr *transport.Transport, clientHeaders http.Header) error {
	profile := continuation.Strict
	switch {
	case q.ev.Operation == "chat_completion":
		profile = continuation.Chat
	case q.in.client.Kind == clientinfo.Pi:
		profile = continuation.Pi
	}
	c := q.candidate
	b, err := s.sockets.Bridge(ctx, ws.BridgeRequest{
		Turn: q.turn, Mode: c.ResponsesContinuation, Profile: profile, Key: q.key, Candidate: c.Candidate,
		Client: string(q.in.client.Kind), ClientModel: q.in.Model, SessionDigest: bridgeSession(q.real.digest, clientHeaders),
		Dialer: tr, FreshConnection: c.FreshConnection, ValidUntil: c.ValidUntil(),
		PermitDial: func(ctx context.Context) *ws.Error { return s.permitDial(ctx, q) },
		Permit:     func(ctx context.Context) *ws.Error { return s.permitDispatch(ctx, q) },
		OnDispatch: func() { q.createStarted = true; q.timing.Dispatched = time.Now() },
	})
	q.bridge = b
	if q.createStarted {
		q.ev.Dispatch = "ws_full"
		if b.Parent != "" {
			q.ev.Dispatch = "ws_delta"
		}
	}
	if b != nil {
		s.ProxyLog.Debug("responses_continuation", "id", q.ev.ID, "capability", c.ID, "transport", c.Transport, "client", q.in.client.Kind, "model", c.Model, "mode", c.ResponsesContinuation, "dispatch", q.ev.Dispatch, "reason", b.Reason)
	}
	return err
}

// Reuse the delivery parser for both HTTP byte streams. Neither tap may alter delivery.
func proofTap(feed func([]byte)) *upstream.Presentation {
	p := upstream.NewPresentation(io.Discard, true)
	p.SkipStrip = true
	p.PostProcess = func(data []byte) []byte { feed(data); return data }
	return p
}

func (q *attempt) beginProof(ctx context.Context) {
	b := q.bridge
	r := continuation.NewRecorder(b.Full, b.Parent, false)
	if q.identityMap != nil {
		r.Restore(func(data []byte) []byte { return q.identityMap.RestoreResponseJSON(ctx, data) })
	}
	q.recorder = r
	if !b.WS {
		q.raw = proofTap(func(data []byte) { r.Raw(data) })
	}
	q.delivered = proofTap(r.Delivered)
}

func (q *attempt) publishProof(client context.Context, p *upstream.Presentation) {
	if q.recorder == nil || q.facts.Terminal != "completed" || client.Err() != nil || q.facts.OversizedSSEFrame || p != nil && !p.Replayable() {
		return
	}
	if q.raw != nil {
		_ = q.raw.Finish()
	}
	_ = q.delivered.Finish()
	proof, id, reason := q.recorder.Finish(true)
	if reason == "" {
		q.bridge.Publish(proof, id)
	}
}
