package ws

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/connector"
)

type Handler struct {
	config     Config
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	idle       []*upstream
	claims     map[*upstream]claim
	stats      Stats
	generation uint64
}

type Stats struct {
	Sessions, Idle, Leased, Capacity int
	IdleTimeout, MaxAge              time.Duration
	Hits, Misses, Discarded          uint64
}

func (h *Handler) Stats() Stats {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.stats
	out.Idle = len(h.idle)
	out.Capacity = h.config.MaxIdle
	out.IdleTimeout = h.config.IdleTimeout
	out.MaxAge = h.config.MaxAge
	return out
}

func New(config Config) *Handler {
	if config.MaxMessageBytes <= 0 {
		config.MaxMessageBytes = 16 << 20
	}
	if config.IdleTimeout <= 0 {
		config.IdleTimeout = 90 * time.Second
	}
	if config.MaxAge <= 0 {
		config.MaxAge = 30 * time.Minute
	}
	if config.DialTimeout <= 0 {
		config.DialTimeout = 15 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Handler{config: config, ctx: ctx, cancel: cancel, claims: make(map[*upstream]claim)}
}

// Finish active requests under their original limits, but never pool their sockets across a change.
func (h *Handler) UpdateLimits(capacity int, idleTimeout, maxAge time.Duration, messageBytes int64) {
	h.mu.Lock()
	c := &h.config
	if c.MaxIdle == capacity && c.IdleTimeout == idleTimeout && c.MaxAge == maxAge && c.MaxMessageBytes == messageBytes {
		h.mu.Unlock()
		return
	}
	c.MaxIdle, c.IdleTimeout, c.MaxAge, c.MaxMessageBytes = capacity, idleTimeout, maxAge, messageBytes
	h.generation++
	old := h.idle
	h.idle = nil
	for _, u := range old {
		delete(h.claims, u)
	}
	h.stats.Discarded += uint64(len(old))
	h.mu.Unlock()
	for _, u := range old {
		u.timer.Stop()
		u.close()
	}
}

func (h *Handler) Close() {
	h.cancel()
	h.mu.Lock()
	idle := h.idle
	h.stats.Discarded += uint64(len(idle))
	h.idle = nil
	clear(h.claims)
	h.mu.Unlock()
	for _, u := range idle {
		u.timer.Stop()
		u.close()
	}
}

type poolKey struct {
	owner, transport [32]byte
	route            Route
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
	*peer
	key     poolKey
	expires time.Time
	timer   *time.Timer

	delayed      map[string]bool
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
	var conn Upstream
	var err error
	var limit int64
	if a.Dial != nil {
		conn, err = a.Dial(ctx)
	} else {
		conn, limit, err = dialSocket(ctx, a, maxBytes)
	}
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.stats.Leased++
	h.mu.Unlock()
	return &upstream{generation: generation, peer: readPeer(h.ctx, conn, maxBytes, nil), key: key, expires: time.Now().Add(maxAge), delayed: make(map[string]bool), requestLimit: limit}, nil
}

func dialSocket(ctx context.Context, a Attempt, limitBytes int64) (Upstream, int64, error) {
	client := http.Client{Transport: &http.Transport{}}
	if a.Client != nil {
		client = *a.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	conn, resp, err := websocket.Dial(ctx, a.URL, &websocket.DialOptions{HTTPClient: &client, HTTPHeader: a.Header, CompressionMode: websocket.CompressionNoContextTakeover})
	if err != nil {
		if resp != nil {
			if resp.Body != nil {
				resp.Body.Close()
			}
			return nil, 0, connector.ErrHandshake
		}
		return nil, 0, connector.ErrConnect
	}
	conn.SetReadLimit(limitBytes)
	limit, _ := strconv.ParseInt(resp.Header.Get("x-codex-websocket-max-message-bytes"), 10, 64)
	return socket{conn}, limit, nil
}

type claim struct {
	id        string
	ambiguous bool
}

// A collision must also invalidate a claim checked out by another session.
func (h *Handler) claim(u *upstream, id string, releasing bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.claims, u)
	if id == "" || h.ctx.Err() != nil {
		return
	}
	current := claim{id: id}
	for other, c := range h.claims {
		if u.key.owner == other.key.owner && c.id == id {
			c.ambiguous = true
			current.ambiguous = true
			h.claims[other] = c
		}
	}
	h.claims[u] = current
	if releasing {
		u.handoff = make(chan struct{})
	}
}

// A reconnect can arrive after the terminal frame is visible but before
// the writer has returned its socket to the pool. Never wait on an active create.
func (h *Handler) resume(ctx context.Context, owner [32]byte, id string) *upstream {
	match := func(x *upstream) bool { return x.key.owner == owner && h.claims[x] == (claim{id: id}) }
	h.mu.Lock()
	var ready chan struct{}
	for x := range h.claims {
		if match(x) {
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
	return h.take(match)
}

func (u *upstream) completeHandoff() {
	if u.handoff != nil {
		close(u.handoff)
		u.handoff = nil
	}
}

func (h *Handler) discard(u *upstream) {
	h.mu.Lock()
	u.completeHandoff()
	h.stats.Leased--
	h.stats.Discarded++
	delete(h.claims, u)
	h.mu.Unlock()
	u.close()
}

func (h *Handler) valid(u *upstream, id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.claims[u] == (claim{id: id}) && time.Now().Before(u.expires)
}

func (h *Handler) take(match func(*upstream) bool) *upstream {
	h.mu.Lock()
	for i, u := range h.idle {
		if !match(u) {
			continue
		}
		h.idle = append(h.idle[:i], h.idle[i+1:]...)
		u.timer.Stop()
		if time.Now().Before(u.expires) {
			select {
			case <-u.frames:
			default:
				h.stats.Hits++
				h.stats.Leased++
				h.mu.Unlock()
				return u
			}
		}
		delete(h.claims, u)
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
	ttl := min(h.config.IdleTimeout, time.Until(u.expires))
	if h.config.MaxIdle <= 0 || ttl <= 0 || u.generation != h.generation {
		h.mu.Unlock()
		h.discard(u)
		return
	}
	u.completeHandoff()
	h.stats.Leased--
	if h.ctx.Err() != nil {
		h.stats.Discarded++
		h.mu.Unlock()
		u.close()
		return
	}
	var evicted *upstream
	for i, old := range h.idle {
		if old.key == u.key {
			evicted = old
			h.idle = append(h.idle[:i], h.idle[i+1:]...)
			break
		}
	}
	if len(h.idle) >= h.config.MaxIdle {
		evicted = h.idle[0]
		h.idle = h.idle[1:]
	}
	if evicted != nil {
		h.stats.Discarded++
		delete(h.claims, evicted)
	}
	h.idle = append(h.idle, u)
	var timer *time.Timer
	timer = time.AfterFunc(ttl, func() {
		h.mu.Lock()
		for i, x := range h.idle {
			if x == u && x.timer == timer {
				h.stats.Discarded++
				delete(h.claims, u)
				h.idle = append(h.idle[:i], h.idle[i+1:]...)
				h.mu.Unlock()
				u.close()
				return
			}
		}
		h.mu.Unlock()
	})
	u.timer = timer
	h.mu.Unlock()
	if evicted != nil {
		evicted.timer.Stop()
		evicted.close()
	}
}
