package relay

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type clientKey struct {
	kind, origin, provider, credential, access string
	auth, header, account, user                string
	secret, data, proxy                        [32]byte
	connect, head                              time.Duration
}

func clientConfig(c *routing.Candidate) (clientKey, *url.URL, error) {
	// ConfigureExecution has normalized the base (including default ports) and applied bypass rules.
	base, err := url.Parse(c.Base)
	if err != nil || base.Host == "" {
		return clientKey{}, nil, provider.ErrUnavailable
	}
	key := clientKey{
		kind: c.Transport, origin: base.Scheme + "://" + base.Host,
		provider: c.Provider, credential: c.Credential, auth: c.Auth, header: http.CanonicalHeaderKey(c.Header),
		secret: sha256.Sum256([]byte(c.Secret)), account: c.OAuthAccount, user: c.OAuthUser,
	}
	if c.Data != nil {
		key.data = c.DataHash
		if data, err := json.Marshal(c.Data); err == nil {
			key.data = sha256.Sum256(data)
		}
	}
	if c.Credential == "" {
		key.access = c.Access
	}
	if c.Transport != transport.Rust {
		key.connect, key.head = c.Connect, c.Head
	}
	var u *url.URL
	if p := c.Proxy; p != nil {
		u = proxy.WithCredentials(proxy.Endpoint(p.URL), p.Username, p.Password)
		if u == nil {
			return clientKey{}, nil, provider.ErrUnavailable
		}
		key.proxy = sha256.Sum256([]byte(u.String()))
	}
	return key, u, nil
}

type clientEntry struct {
	since   uint64
	native  *transport.Transport
	scope   string
	retired atomic.Bool
}
type clientRegistry struct {
	mu                  sync.Mutex
	active              map[clientKey]*clientEntry
	generation, retired uint64
	closed              bool
}

func (r *clientRegistry) publish(s *routing.Snapshot) func() {
	next := make(map[clientKey]*clientEntry)
	for _, route := range s.Routes {
		for _, c := range route.Candidates {
			if key, _, err := clientConfig(c); err == nil {
				next[key] = nil
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.generation = s.Generation
	for key := range next {
		e := r.active[key]
		if e == nil {
			e = &clientEntry{since: s.Generation}
			if key.kind == transport.Rust {
				e.scope = uuid.NewString()
			}
		}
		next[key] = e
	}
	return r.swap(next)
}
func (r *clientRegistry) swap(next map[clientKey]*clientEntry) func() {
	old := r.active
	r.active = next
	var cleanup []func()
	for key, e := range old {
		if next[key] != nil {
			continue
		}
		r.retired++
		e.retired.Store(true)
		if e.native != nil {
			cleanup = append(cleanup, e.native.Retire())
		}
	}
	return func() {
		for _, closeIdle := range cleanup {
			closeIdle()
		}
	}
}
func (r *clientRegistry) close() {
	r.mu.Lock()
	r.closed = true
	cleanup := r.swap(nil)
	r.mu.Unlock()
	cleanup()
}
func (s *Service) client(c *routing.Candidate) (*transport.Transport, error) {
	key, u, err := clientConfig(c)
	if err != nil {
		return nil, err
	}
	opts := transport.Options{Kind: c.Transport, Socket: s.TransportSocket, Proxy: u, Connect: c.Connect, Head: c.Head, UploadIdle: s.UploadIdleTimeout, WSCompression: websocket.CompressionNoContextTakeover}
	r := &s.clients
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.active[key]
	// A late plan may still be permitted, but cannot join a later incarnation of the same key.
	if e == nil || c.Generation < e.since || c.Generation > r.generation {
		opts.PoolScope = uuid.NewString()
		tr := transport.New(opts)
		tr.Retire()
		return tr, nil
	}
	if c.Transport == transport.Rust {
		opts.PoolScope, opts.ScopeRetired = e.scope, &e.retired
		return transport.New(opts), nil
	}
	if e.native == nil {
		e.native = transport.New(opts)
	}
	return e.native, nil
}

type HTTPPoolStats struct {
	Active, GoTransports, GoIdle, GoLeased int
	Retired                                uint64
}

func (s *Service) HTTPPoolStats() HTTPPoolStats {
	r := &s.clients
	r.mu.Lock()
	defer r.mu.Unlock()
	stats := HTTPPoolStats{Active: len(r.active), Retired: r.retired}
	for _, e := range r.active {
		if e.native != nil {
			stats.GoTransports++
			idle, leased := e.native.PoolStats()
			stats.GoIdle += idle
			stats.GoLeased += leased
		}
	}
	return stats
}
