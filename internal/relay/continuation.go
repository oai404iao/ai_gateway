package relay

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"

	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/urp"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

type continuationAttempt struct {
	turn           *provider.PreparedTurn
	bridge         *ws.BridgeTurn
	createStarted  bool
	proofFailure   continuation.Reason
	recorder       *continuation.Recorder
	raw, delivered *upstream.Presentation
}

func (s *Service) prepareContinuation(ctx context.Context, q *attempt, p provider.Provider, in provider.Input, losses []urp.Loss) (*http.Request, error) {
	mode := q.candidate.ResponsesContinuation
	if mode != "observe" && mode != "auto" || in.Operation != "responses" {
		return p.Prepare(ctx, in)
	}
	skip := func(reason string) (*http.Request, error) {
		s.sockets.RecordBridgeSkip(reason)
		s.bridgeDecision(q, reason)
		return p.Prepare(ctx, in)
	}
	adapter, ok := p.(provider.ResponsesBridge)
	switch {
	case !ok:
		return skip("unsupported")
	case !in.Stream:
		return skip("non_stream")
	case q.in.Previous != "":
		return skip("explicit_parent")
	case q.in.client.Conflict:
		return skip("client_conflict")
	case q.real.apiKey == "":
		return skip("no_session")
	case urp.HasSyntheticCallID(losses):
		return skip("synthetic_call_id")
	case !continuation.ValidJSON(q.in.received) || !continuation.ValidJSON(in.Body):
		return skip("invalid_json")
	}
	for _, value := range q.in.headers.Values("X-Codex-Turn-Metadata") {
		meta := bytes.TrimSpace([]byte(value))
		if len(meta) == 0 || meta[0] != '{' || !continuation.ValidJSON(meta) {
			return skip("invalid_turn_metadata")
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
	c := q.candidate
	b, err := s.sockets.Bridge(ctx, ws.BridgeRequest{
		Turn: q.turn, Mode: c.ResponsesContinuation, Profile: q.in.profile, Key: q.key, Candidate: c.Candidate,
		Client: string(q.in.client.Kind), ClientModel: q.in.Model, SessionDigest: bridgeSession(q.real.digest, clientHeaders),
		Dialer: tr, FreshConnection: c.FreshConnection, ValidUntil: c.ValidUntil(),
		PermitDial: func(ctx context.Context) *ws.Error { return s.permitDial(ctx, q) },
		Permit:     func(ctx context.Context) *ws.Error { return s.permitDispatch(ctx, q) },
		OnDispatch: func() { q.createStarted = true; q.timing.Dispatched = time.Now() },
		OnSkip:     func(reason string) { s.bridgeDecision(q, reason) },
	})
	q.bridge = b
	if q.createStarted {
		q.ev.Dispatch = "ws_full"
		if b.Parent != "" {
			q.ev.Dispatch = "ws_delta"
		}
	}
	if b != nil {
		s.bridgeDecision(q, b.Reason)
	}
	return err
}

func (s *Service) bridgeDecision(q *attempt, reason string) {
	q.ev.BridgeReason = reason
	c := q.candidate
	s.ProxyLog.Debug("responses_continuation", "id", q.ev.ID, "capability", c.ID, "transport", c.Transport, "client", q.in.client.Kind, "model", c.Model, "mode", c.ResponsesContinuation, "dispatch", q.ev.Dispatch, "reason", reason)
}

func (s *Service) finishContinuation(q *attempt) {
	if q.ev.DeliveryOutcome == "disconnected" && q.proofFailure == "" {
		q.proofFailure = "cancelled"
	}
	q.bridge.DiscardReason(q.proofFailure)
	if reason := q.bridge.FinishReason; reason != "" {
		q.ev.BridgeFinishReason = reason
		s.ProxyLog.Debug("responses_continuation_finished", "id", q.ev.ID, "dispatch", q.ev.Dispatch, "reason", q.ev.BridgeReason, "finish_reason", reason)
	}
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
	// Codex can omit the parent on its exclusive, single-flight WS connection.
	allowMissingEcho := b.WS && b.Parent != "" && q.candidate.Provider == "codex" && q.candidate.ResponsesContinuation == "auto"
	r := continuation.NewRecorder(b.Full, b.Parent, allowMissingEcho)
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
	switch {
	case q.recorder == nil:
		return
	case client.Err() != nil:
		q.proofFailure = "cancelled"
		return
	case q.facts.OversizedSSEFrame:
		q.proofFailure = "oversized_sse_frame"
		return
	case q.facts.Terminal != "completed":
		q.proofFailure = "terminal_invalid"
		return
	}
	if q.raw != nil {
		_ = q.raw.Finish()
	}
	_ = q.delivered.Finish()
	proof, id, reason := q.recorder.Finish(true)
	if reason != "" {
		q.proofFailure = reason
		return
	}
	if p != nil && !p.Replayable() {
		q.proofFailure = "not_replayable"
		return
	}
	q.bridge.Publish(proof, id)
}
