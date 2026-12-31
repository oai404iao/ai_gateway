package ws

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	observation "github.com/oai404iao/ai_gateway/internal/upstream"
)

type Handler struct {
	view       *routing.Snapshot
	sessions   sync.WaitGroup
	draining   chan struct{}
	config     Config
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	idle       []*upstream
	bridges    bridgePool
	claims     map[*upstream]*claim
	stats      Stats
	generation uint64
}

type Stats struct {
	MaxSessions                      int
	RejectedSessions                 uint64
	DownstreamIdleTimeouts           uint64
	DownstreamIdle                   time.Duration
	Sessions, Idle, Leased, Capacity int
	IdleTimeout, MaxAge              time.Duration
	Hits, Misses, Discarded          uint64
}

func (h *Handler) Stats() Stats {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.stats
	out.MaxSessions = h.config.MaxSessions
	out.DownstreamIdle = h.config.DownstreamIdle
	out.Idle = len(h.idle)
	out.Capacity = h.config.MaxIdle
	out.IdleTimeout = h.config.IdleTimeout
	out.MaxAge = h.config.MaxAge
	return out
}

func (config *Config) defaultLimits() {
	if config.MaxMessageBytes > 0 && config.IdleTimeout > 0 && config.MaxAge > 0 {
		return
	}
	cfg, _, err := forwarding.Parse([]byte(forwarding.Defaults()))
	if err != nil {
		panic(err)
	}
	if config.MaxMessageBytes <= 0 {
		config.MaxMessageBytes = cfg.Limits.WS
	}
	if config.IdleTimeout <= 0 {
		config.IdleTimeout = time.Duration(cfg.WS.TTL) * time.Second
	}
	if config.MaxAge <= 0 {
		config.MaxAge = time.Duration(cfg.WS.Age) * time.Second
	}
}

func New(config Config) *Handler {
	config.defaultLimits()
	if config.MaxSessions <= 0 {
		config.MaxSessions = 128
	}
	if config.DownstreamIdle <= 0 {
		config.DownstreamIdle = 10 * time.Minute
	}
	if config.DialTimeout <= 0 {
		config.DialTimeout = 15 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Handler{draining: make(chan struct{}), config: config, ctx: ctx, cancel: cancel, claims: make(map[*upstream]*claim)}
}

func (h *Handler) setLimits(limits Config) {
	c := &h.config
	if c.MaxIdle == limits.MaxIdle && c.IdleTimeout == limits.IdleTimeout && c.MaxAge == limits.MaxAge && c.MaxMessageBytes == limits.MaxMessageBytes {
		return
	}
	c.MaxIdle, c.IdleTimeout, c.MaxAge, c.MaxMessageBytes = limits.MaxIdle, limits.IdleTimeout, limits.MaxAge, limits.MaxMessageBytes
	h.generation++
}

func (h *Handler) stopping() bool {
	select {
	case <-h.draining:
		return true
	default:
		return false
	}
}

func (h *Handler) BeginDrain() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping() {
		return
	}
	close(h.draining)
	if cleanup := h.retireInvalid(); cleanup != nil {
		h.sessions.Go(cleanup)
	}
}

func (h *Handler) ForceClose() { h.cancel() }

func (h *Handler) Close() {
	h.BeginDrain()
	h.ForceClose()
	h.sessions.Wait()
}

type poolKey struct {
	owner, transport [32]byte
	route            Route
	session          routing.Session
}

func fingerprint(fields ...any) [32]byte {
	b, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return sha256.Sum256(b)
}

func owner(key string, r *http.Request) [32]byte {
	headers := r.Header.Clone()
	for _, name := range []string{"Sec-WebSocket-Key", "Connection", "Upgrade", "Sec-WebSocket-Version", "Sec-WebSocket-Extensions"} {
		headers.Del(name)
	}
	return fingerprint(key, r.URL.RequestURI(), headers)
}

type upstream struct {
	reader upstreamReader
	seed   [32]byte
	*peer
	key                         poolKey
	expires, idleUntil, timerAt time.Time
	timer                       *time.Timer

	requestLimit int64
	handoff      chan struct{}
	generation   uint64
}

func (h *Handler) dial(ctx context.Context, a Attempt, key poolKey) (*upstream, error) {
	ctx, cancel := context.WithTimeout(ctx, h.config.DialTimeout)
	defer cancel()
	h.mu.Lock()
	maxBytes, maxAge, generation := h.config.MaxMessageBytes, h.config.MaxAge, h.generation
	h.mu.Unlock()
	if a.PermitDial != nil {
		if denied := a.PermitDial(ctx); denied != nil {
			return nil, denied
		}
	}
	conn, limit, err := dialSocket(ctx, a, maxBytes)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.stats.Leased++
	h.mu.Unlock()
	u := &upstream{generation: generation, key: key, expires: time.Now().Add(maxAge), requestLimit: limit}
	u.reader.remaining = observation.DrainBytes
	u.peer = readPeer(h.ctx, conn, func(ctx context.Context) frame { return u.reader.read(ctx, conn, maxBytes) })
	return u, nil
}

var ErrConnect = transport.ErrConnection
var ErrNotSent = errors.New("websocket handshake not sent")
var errHandshake = errors.New("websocket handshake rejected")

func dialSocket(ctx context.Context, a Attempt, limitBytes int64) (transport.Conn, int64, error) {
	d := a.Dialer
	if d == nil {
		d = transport.New(transport.Options{WSCompression: websocket.CompressionNoContextTakeover})
	}
	if a.FreshConnection {
		ctx = transport.WithFreshConnection(ctx)
	}
	conn, resp, err := d.Dial(transport.WithSendExpiry(ctx, a.ValidUntil), a.URL, a.Header)
	if err != nil {
		if resp != nil {
			if resp.Body != nil {
				body := resp.Body
				timer := time.AfterFunc(3*time.Second, func() { body.Close() })
				defer timer.Stop()
				defer body.Close()
			}
			if a.Rejected != nil {
				if denied := a.Rejected(resp); denied != nil {
					return nil, 0, denied
				}
			}
			return nil, 0, errHandshake
		}
		if errors.Is(err, transport.ErrExpired) {
			return nil, 0, provider.ErrUnavailable
		}
		if transport.Classify(err) == transport.NotSent {
			if errors.Is(err, transport.ErrConnection) {
				return nil, 0, ErrConnect
			}
			return nil, 0, ErrNotSent
		}
		return nil, 0, err
	}
	conn.SetReadLimit(limitBytes)
	limit, _ := strconv.ParseInt(resp.Header.Get("x-codex-websocket-max-message-bytes"), 10, 64)
	return conn, limit, nil
}

type claim struct {
	id        string
	ambiguous bool
	idleUntil time.Time
}

// A collision must also invalidate a claim checked out by another session.
func (h *Handler) claim(u *upstream, id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.forget(u)
	if id == "" || !h.schedule(u) {
		return
	}
	current := &claim{id: id}
	for other, c := range h.claims {
		if u.key.owner == other.key.owner && c.id == id {
			c.ambiguous = true
			current.ambiguous = true
			other.completeHandoff()
		}
	}
	h.claims[u] = current
	u.handoff = make(chan struct{})
}

// A reconnect can arrive after the terminal frame is visible but before
// the writer has returned its socket to the pool. Never wait on an active create.
func (h *Handler) waitHandoff(ctx context.Context, owner [32]byte, id string) *claim {
	h.mu.Lock()
	var ready chan struct{}
	var selected *claim
	for x, c := range h.claims {
		if x.key.owner == owner && c.id == id && !c.ambiguous && h.eligible(x) {
			selected = c
			ready = x.handoff
			break
		}
	}
	h.mu.Unlock()
	if ready != nil {
		select {
		case <-ready:
		case <-ctx.Done():
			return nil
		case <-h.ctx.Done():
			return nil
		}
	}
	return selected
}

func (h *Handler) resume(c *claim) *upstream {
	return h.take(func(x *upstream) bool { return c != nil && h.claims[x] == c && !c.ambiguous })
}

// Undo an unused checkout without renewing its deadline or displacing a newer turn.
func (h *Handler) restore(u *upstream, c *claim) bool {
	h.mu.Lock()
	var old *bridgeSocket
	defer func() {
		h.mu.Unlock()
		if old != nil {
			old.close()
		}
	}()
	if h.claims[u] != c || c.ambiguous || len(h.idle) >= h.config.MaxIdle {
		return false
	}
	if slices.ContainsFunc(h.idle, func(x *upstream) bool { return x.key == u.key }) {
		return false
	}
	u.idleUntil = c.idleUntil
	if !h.schedule(u) {
		return false
	}
	h.stats.Leased--
	old = h.evictBridge()
	h.idle = append(h.idle, u)
	return true
}

func (u *upstream) completeHandoff() {
	if u.handoff != nil {
		close(u.handoff)
		u.handoff = nil
	}
}

func (u *upstream) stopTimer() {
	if u.timer != nil {
		u.timer.Stop()
		u.timer = nil
	}
}

func (h *Handler) forget(u *upstream) {
	u.stopTimer()
	u.completeHandoff()
	delete(h.claims, u)
}

func (h *Handler) discard(u *upstream) {
	h.mu.Lock()
	h.forget(u)
	h.stats.Leased--
	h.stats.Discarded++
	h.mu.Unlock()
	u.close()
}

func (h *Handler) deadline(u *upstream) (time.Time, bool) {
	if h.stopping() || h.ctx.Err() != nil || u.generation != h.generation {
		return time.Time{}, false
	}
	auth, ok := h.view.SessionExpiry(u.key.session)
	end := u.expires
	if !auth.IsZero() && auth.Before(end) {
		end = auth
	}
	if !u.idleUntil.IsZero() && u.idleUntil.Before(end) {
		end = u.idleUntil
	}
	return end, ok && time.Now().Before(end)
}

func (h *Handler) eligible(u *upstream) bool {
	_, ok := h.deadline(u)
	return ok
}

func (h *Handler) valid(u *upstream, c *claim) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return c != nil && h.claims[u] == c && !c.ambiguous && h.eligible(u)
}

func (h *Handler) take(match func(*upstream) bool) *upstream {
	h.mu.Lock()
	for i, u := range h.idle {
		if !match(u) {
			continue
		}
		h.idle = slices.Delete(h.idle, i, i+1)
		u.stopTimer()
		if h.eligible(u) {
			select {
			case <-u.frames:
			default:
				u.idleUntil = time.Time{}
				h.stats.Hits++
				h.stats.Leased++
				h.mu.Unlock()
				return u
			}
		}
		h.forget(u)
		h.stats.Discarded++
		h.stats.Misses++
		h.mu.Unlock()
		u.close()
		return nil
	}
	h.stats.Misses++
	h.mu.Unlock()
	return nil
}

func (h *Handler) release(u *upstream) {
	h.mu.Lock()
	u.completeHandoff()
	h.stats.Leased--
	u.idleUntil = time.Now().Add(h.config.IdleTimeout)
	if c := h.claims[u]; c != nil {
		c.idleUntil = u.idleUntil
	}
	if h.config.MaxIdle <= 0 || !h.schedule(u) {
		h.forget(u)
		h.stats.Discarded++
		h.mu.Unlock()
		u.close()
		return
	}
	var evicted *upstream
	i := slices.IndexFunc(h.idle, func(old *upstream) bool { return old.key == u.key })
	if i < 0 && len(h.idle) >= h.config.MaxIdle {
		i = slices.IndexFunc(h.idle, func(old *upstream) bool { return !h.eligible(old) })
		if i < 0 {
			i = 0
		}
	}
	if i >= 0 {
		evicted = h.idle[i]
		h.idle = slices.Delete(h.idle, i, i+1)
		h.stats.Discarded++
		h.forget(evicted)
	}
	bridge := h.evictBridge()
	h.idle = append(h.idle, u)
	h.mu.Unlock()
	if bridge != nil {
		bridge.close()
	}
	if evicted != nil {
		evicted.close()
	}
}

// A terminal claim may expire before ACK. Wake waiters, but close only idle peers.
func (h *Handler) schedule(u *upstream) bool {
	end, ok := h.deadline(u)
	if !ok {
		return false
	}
	if u.timer != nil && u.timerAt.Equal(end) {
		return true
	}
	u.stopTimer()
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(end), func() {
		h.mu.Lock()
		if u.timer != timer {
			h.mu.Unlock()
			return
		}
		h.forget(u)
		i := slices.Index(h.idle, u)
		if i >= 0 {
			h.idle = slices.Delete(h.idle, i, i+1)
			h.stats.Discarded++
		}
		h.mu.Unlock()
		if i >= 0 {
			u.close()
		}
	})
	u.timer, u.timerAt = timer, end
	return true
}

func (h *Handler) Reconcile(s *routing.Snapshot) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.view = s
	if s.Settings.Limits.WS > 0 {
		cfg := s.Settings.WS
		limits := Config{MaxIdle: cfg.Idle, IdleTimeout: time.Duration(cfg.TTL) * time.Second, MaxAge: time.Duration(cfg.Age) * time.Second, MaxMessageBytes: s.Settings.Limits.WS}

		h.setLimits(limits)
	}
	return h.retireInvalid()
}

func (h *Handler) retireInvalid() func() {
	var old []*upstream
	h.idle = slices.DeleteFunc(h.idle, func(u *upstream) bool {
		if h.schedule(u) {
			return false
		}
		h.forget(u)
		old = append(old, u)
		return true
	})
	for u := range h.claims {
		if u.idleUntil.IsZero() && !h.schedule(u) {
			h.forget(u)
		}
	}
	bridges := h.retireBridges()
	if len(old) == 0 && len(bridges) == 0 {
		return nil
	}
	h.stats.Discarded += uint64(len(old))
	return func() {
		for _, s := range bridges {
			s.close()
		}
		for _, u := range old {
			u.close()
		}
	}
}
