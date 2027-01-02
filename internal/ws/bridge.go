package ws

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type BridgeRequest struct {
	Turn                *provider.PreparedTurn
	Mode                string
	Profile             continuation.Profile
	Key                 *routing.Key
	Candidate           *routing.Candidate
	Client, ClientModel string
	SessionDigest       [32]byte
	Dialer              transport.Dialer
	FreshConnection     bool
	ValidUntil          time.Time
	PermitDial, Permit  func(context.Context) *Error
	OnDispatch          func()
	OnSkip              func(string)
}

type BridgeTurn struct {
	Full                continuation.Effective
	Parent              string
	Header              http.Header
	WS                  bool
	Permitted           bool // HTTP fallback must not confirm the session binding twice.
	Rejected            *http.Response
	Reason              string
	FinishReason        string
	h                   *Handler
	ctx                 context.Context
	cancel              context.CancelFunc
	entry               *bridgeEntry
	done, started, lost bool
	observe             bool
	path                [32]byte
}

func (h *Handler) Bridge(ctx context.Context, a BridgeRequest) (*BridgeTurn, error) {
	if a.Mode != "observe" && a.Mode != "auto" {
		return nil, nil
	}
	skip := func(reason string) (*BridgeTurn, error) {
		h.RecordBridgeSkip(reason)
		if a.OnSkip != nil {
			a.OnSkip(reason)
		}
		return nil, nil
	}
	if a.SessionDigest == [32]byte{} {
		return skip("no_session")
	}
	req, err := a.Turn.Upgrade(ctx)
	if err != nil {
		return skip("unsupported")
	}
	full, reason := continuation.Parse(a.Turn.Body, a.Profile)
	if reason != "" {
		return skip(string(reason))
	}
	c := a.Candidate
	path := fingerprint(c.ID, c.Channel, c.Access, c.Provider, c.Credential, c.Transport, c.Proxy, req.URL.String())
	scope := bridgeScope{
		session: routing.BridgeSessionFor(a.Key, c),
		digest: fingerprint(path, a.Key.User, a.Key.ID, a.SessionDigest, a.Client, a.ClientModel,
			c.Operation, c.Model, c.CredentialRevision, c.OAuthAccount, c.DataHash, c.Settings,
			req.Header, a.Turn.Stable, a.Profile, a.Mode),
	}
	h.mu.Lock()
	seed := h.newEntry(scope, a.ValidUntil)
	if !h.bridgeValid(seed) {
		h.mu.Unlock()
		return skip("pool_unavailable")
	}
	if a.Mode == "auto" && len(h.idle) >= h.config.MaxIdle {
		h.mu.Unlock()
		return skip("pool_full")
	}
	b := &BridgeTurn{Full: full, h: h, ctx: ctx, observe: a.Mode == "observe", entry: seed, path: path}
	stats := &h.bridges.stats
	stats.EligibleTotal++
	stats.InFlight++
	if b.observe {
		stats.ObserveTotal++
	}
	limit := h.config.MaxMessageBytes
	h.mu.Unlock()
	return b, b.choose(a, req, limit)
}

func (b *BridgeTurn) choose(a BridgeRequest, req *http.Request, limit int64) error {
	h, scope := b.h, b.entry.scope
	var hit *bridgeEntry
	match := continuation.Decision{Index: -1, Reason: "fresh_connection"}
	if !a.FreshConnection {
		hit, match = h.checkout(scope, b.Full, b.observe)
	}
	b.Reason = string(match.Reason)
	if hit != nil {
		b.entry = hit
		b.Reason = match.Kind
	}
	if b.observe {
		if hit != nil {
			h.mu.Lock()
			h.bridges.stats.WouldDeltaTotal++
			h.mu.Unlock()
		}
		return nil
	}
	if hit != nil {
		b.Parent = hit.socket.parent
		hit.socket.parent = ""
	} else if paused := h.paused(b.path, scope.digest); paused != "" {
		return b.fallback(paused)
	}
	suffix := b.Full.Suffix(match.From)
	if int64(len(suffix)) > limit {
		return b.fallback("oversize")
	}
	frame, err := a.Turn.Create(b.Parent, suffix)
	if err != nil {
		return b.fallback("unsupported")
	}
	if int64(len(frame)) > limit {
		return b.fallback("oversize")
	}
	if hit == nil {
		if err := b.dial(a, req, limit); err != nil || b.entry.socket == nil {
			return err
		}
	}
	s := b.entry.socket
	if int64(len(frame)) > s.limit {
		return b.fallback("oversize")
	}
	h.mu.Lock()
	usable := s.pending == 0 && h.bridgeValid(b.entry)
	h.mu.Unlock()
	if !usable {
		return b.fallback("expired")
	}
	if a.Permit == nil || a.OnDispatch == nil {
		return provider.ErrUnavailable
	}
	if denied := a.Permit(b.ctx); denied != nil {
		return denied
	}
	b.Permitted = true
	if err := b.ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	if s.pending != 0 || !h.bridgeValid(b.entry) || !a.ValidUntil.IsZero() && !time.Now().Before(a.ValidUntil) {
		h.mu.Unlock()
		return b.fallback("expired")
	}
	s.sentAt = time.Now()
	b.WS, b.started = true, true
	if b.Parent == "" {
		h.bridges.stats.WSFullTotal++
	} else {
		h.bridges.stats.WSDeltaTotal++
	}
	h.bridges.stats.reason(b.Reason)
	h.mu.Unlock()
	// The WS writer retains its context; keep the HTTP request out of the idle pool.
	write, cancel := context.WithCancel(h.ctx)
	defer cancel()
	stop := context.AfterFunc(b.ctx, cancel)
	defer stop()
	a.OnDispatch()
	return s.write(write, frame)
}

func (b *BridgeTurn) dial(a BridgeRequest, req *http.Request, limit int64) error {
	h := b.h
	if a.Dialer == nil || a.PermitDial == nil {
		return provider.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(b.ctx, h.config.DialTimeout)
	b.cancel = cancel
	if denied := a.PermitDial(ctx); denied != nil {
		return denied
	}
	h.mu.Lock()
	valid := h.bridgeValid(b.entry)
	if valid {
		h.bridges.stats.WSUpgradeTotal++
	}
	h.mu.Unlock()
	if !valid {
		cancel()
		return b.fallback("expired")
	}
	if a.FreshConnection {
		ctx = transport.WithFreshConnection(ctx)
	}
	ctx = transport.WithSendExpiry(ctx, a.ValidUntil)
	conn, res, err := a.Dialer.Dial(ctx, req.URL.String(), req.Header)
	if err != nil {
		if res != nil {
			switch res.StatusCode {
			case http.StatusUpgradeRequired, http.StatusMethodNotAllowed, http.StatusNotImplemented:
				h.pause(b.path, "unsupported")
			default:
				if res.StatusCode >= 300 {
					b.Rejected = res
					b.Reason = "upgrade_rejected"
					h.RecordBridgeSkip(b.Reason)
					return nil
				}
			}
			if res.Body != nil {
				res.Body.Close()
			}
		}
		cancel()
		if b.ctx.Err() != nil {
			return b.ctx.Err()
		}
		if errors.Is(err, transport.ErrExpired) {
			return provider.ErrUnavailable
		}
		return b.fallback("dial_failed")
	}
	cancel()
	b.Header = res.Header.Clone()
	maxBytes, _ := strconv.ParseInt(b.Header.Get("x-codex-websocket-max-message-bytes"), 10, 64)
	if maxBytes <= 0 {
		maxBytes = limit
	}
	conn.SetReadLimit(limit)
	s := &bridgeSocket{limit: min(limit, maxBytes)}
	b.entry.socket = s
	h.readBridge(b.entry, conn, limit)
	return nil
}

func (b *BridgeTurn) fallback(reason string) error {
	b.Reason = reason
	if s := b.entry.socket; s != nil {
		s.close()
		b.entry.socket = nil
		b.Parent = ""
		b.Header = nil
	}
	b.h.mu.Lock()
	b.h.bridges.stats.WSPrewriteFallbackTotal++
	b.h.mu.Unlock()
	return nil
}

func (b *BridgeTurn) Read(ctx context.Context) ([]byte, error) {
	if b == nil || b.done || !b.WS {
		return nil, io.EOF
	}
	s := b.entry.socket
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case f, ok := <-s.frames:
		if !ok {
			return nil, io.EOF
		}
		b.h.mu.Lock()
		s.pending--
		b.h.mu.Unlock()
		if f.err != nil {
			return nil, f.err
		}
		if f.firstByte.Before(s.sentAt) {
			return nil, errors.New("websocket data before create")
		}
		return f.data, nil
	}
}

func (b *BridgeTurn) Drain() {
	if b != nil && !b.done && b.WS {
		b.entry.socket.reader.draining.Store(true)
	}
}
func (b *BridgeTurn) Lost() {
	if b == nil || b.done || b.lost {
		return
	}
	b.lost = true
	b.FinishReason = "parent_lost"
	b.h.mu.Lock()
	b.h.bridges.stats.WSLostTotal++
	b.h.bridges.stats.reason("parent_lost")
	b.h.mu.Unlock()
	b.h.pause(b.entry.scope.digest, "parent_lost")
}

func (b *BridgeTurn) Publish(p continuation.Proof, id string) bool {
	return b.finish(&p, id, "")
}
func (b *BridgeTurn) Discard() { b.DiscardReason("output_unproven") }

func (b *BridgeTurn) DiscardReason(reason continuation.Reason) { b.finish(nil, "", string(reason)) }
func (b *BridgeTurn) finish(proof *continuation.Proof, id, reason string) bool {
	if b == nil {
		return false
	}
	h := b.h
	h.mu.Lock()
	if b.done {
		h.mu.Unlock()
		return false
	}
	b.done = true
	h.bridges.stats.InFlight--
	ok, closeSocket := false, b.entry.socket
	if b.started && (b.WS || b.observe) && !b.lost {
		switch {
		case proof == nil:
			reason = cmp.Or(reason, "delivery_incomplete")
		case b.ctx.Err() != nil:
			reason = "cancelled"
		case proof.Shape != b.Full.Shape || proof.Base != b.Full.Base || proof.Inputs != b.Full.Inputs || proof.Outputs <= 0:
			reason = "proof_invalid"
		}
		if reason == "" {
			reason, closeSocket = h.park(b.entry, *proof, id)
			ok = reason == ""
		} else if reason != "output_unproven" {
			h.bridges.stats.reason("output_unproven")
		}
		b.FinishReason = reason
		if reason != "" {
			h.bridges.stats.reason(reason)
		}
	}
	h.mu.Unlock()
	if b.cancel != nil {
		b.cancel()
	}
	if closeSocket != nil {
		closeSocket.close()
	}
	return ok
}
