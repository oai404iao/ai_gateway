package ws

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/sessionmap"
	"github.com/oai404iao/ai_gateway/internal/transport"
	facts "github.com/oai404iao/ai_gateway/internal/upstream"
)

type Route struct {
	ID, Model, Provider, Credential, ClientModel string
	Mapping                                      sessionmap.Handshake
	SessionDigest                                [32]byte
	FormatWindow                                 int64
}

// Prepare runs once per admitted create, after any continuation checkout.
type Prepare func(Route) (Attempt, error)

type Config struct {
	NewInput                         func() *routing.Input
	DownstreamIdle                   time.Duration
	CancelDrainTimeout               time.Duration
	Authenticate                     func(r *http.Request, upgrade bool) (string, error)
	Admit                            func(r *http.Request, subject string, data []byte) (Prepare, error)
	MaxIdle                          int
	MaxSessions                      int
	IdleTimeout, MaxAge, DialTimeout time.Duration
	MaxMessageBytes                  int64
}

type Attempt struct {
	FilterClientMetadata bool

	Session         routing.Session
	PermitDial      func(context.Context) *Error
	Permit          func(context.Context) *Error
	OnDrain         func()
	OnDispatch      func()
	FreshConnection bool
	DialResult      func(error) *Error
	ValidUntil      time.Time
	Rejected        func(*http.Response) *Error
	Route           Route
	URL, Identity   string
	Header          http.Header
	Body            []byte
	Dialer          transport.Dialer
	Observer        facts.Observation
	StreamTimeout   time.Duration
	Observe         func([]byte)
	Transform       func([]byte) ([]byte, error)
	PostProcess     func([]byte) []byte
	Retry           func(error) (*Attempt, *Error)
	Finish          func(Result)
}

type Result struct {
	Timing                facts.Timing
	Drain                 facts.Drain
	Dispatch              transport.State
	Committed             bool
	UpstreamStatus        int
	DeliveryOutcome, Code string
	Status                int
	Terminal              []byte
	Facts                 facts.Facts
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.stopping() {
		h.mu.Unlock()
		ShuttingDown().WriteHTTP(w)
		return
	}
	h.sessions.Add(1)
	h.mu.Unlock()
	defer h.sessions.Done()
	key, err := h.config.Authenticate(r, true)
	h.mu.Lock()
	if h.stopping() {
		h.mu.Unlock()
		ShuttingDown().WriteHTTP(w)
		return
	}
	if err != nil {
		h.mu.Unlock()
		publicError(err).WriteHTTP(w)
		return
	}
	if h.stats.Sessions >= h.config.MaxSessions {
		h.stats.RejectedSessions++
		h.mu.Unlock()
		GatewayBusy().WriteHTTP(w)
		return
	}
	h.stats.Sessions++
	maxBytes := h.config.MaxMessageBytes
	h.mu.Unlock()
	releaseSession := sync.OnceFunc(func() {
		h.mu.Lock()
		h.stats.Sessions--
		h.mu.Unlock()
	})
	defer releaseSession()
	var raw net.Conn
	var unwatch func() bool
	defer func() {
		if unwatch != nil {
			unwatch()
		}
	}()
	w.Header().Set("X-Codex-Websocket-Max-Message-Bytes", strconv.FormatInt(maxBytes, 10))
	conn, err := websocket.Accept(wrapDownstream(w, func(c net.Conn) {
		raw = c
		unwatch = context.AfterFunc(h.ctx, func() { c.Close() })
	}), r, nil)
	if err != nil {
		return
	}
	if h.ctx.Err() != nil {
		conn.CloseNow()
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(h.ctx, cancel)
	defer stop()
	conn.SetReadLimit(maxBytes)
	downstream := h.readDownstream(ctx, conn, maxBytes, func() {
		releaseSession()
		cancel()
	})
	defer downstream.close()
	s := session{Handler: h, ctx: ctx, req: r, key: key, owner: owner(key, r), client: downstream}
	defer func() { s.next.release() }()
	rand.Read(s.seed[:])
	for ctx.Err() == nil {
		f := s.next
		s.next = nil
		if f == nil {
			idle := time.NewTimer(h.config.DownstreamIdle)
			select {
			case msg, ok := <-downstream.frames:
				idle.Stop()
				if !ok {
					return
				}
				f = &msg
			case <-h.draining:
				idle.Stop()
				// CloseNow cannot interrupt coder/websocket's own close handshake.
				_ = raw.SetDeadline(time.Now().Add(250 * time.Millisecond))
				conn.Close(websocket.StatusGoingAway, "server shutting down")
				return
			case <-idle.C:
				h.mu.Lock()
				h.stats.DownstreamIdleTimeouts++
				h.mu.Unlock()
				return
			}
		}
		if f.busy != nil {
			downstream.send(ctx, GatewayBusy().payload())
			// Give the reader a bounded chance to finish this message so
			// unread TCP data doesn't reset the reply.
			select {
			case <-f.busy:
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
			return
		}
		if f.err != nil {
			if f.err == errBinary {
				downstream.send(ctx, (&Error{Status: 400, Code: "invalid_websocket_message", Message: "Responses WebSocket requests must be JSON text messages."}).payload())
				conn.Close(websocket.StatusUnsupportedData, "text frames required")
			}
			return
		}
		turn, stop := context.WithTimeout(ctx, facts.RequestLimit)
		s.ctx = turn
		keep := s.handle(*f)
		stop()
		if !keep {
			return
		}
	}
}
