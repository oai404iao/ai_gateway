package transport

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxIdle        = 256
	maxIdlePerHost = 64
	idleTimeout    = 90 * time.Second
)

// ClientConn sends once. Transport.RoundTrip can replay GETs, upgrades and
// keyed requests after an ambiguous read error on a reused connection.
type connPool struct {
	mu      sync.Mutex
	retired bool
	entries map[*http.ClientConn]*poolEntry
}
type endpoint struct {
	scheme, address string
	http1           bool
}
type poolEntry struct {
	endpoint
	h2       bool
	active   atomic.Pointer[requestBody]
	leases   int
	draining bool
	timer    *time.Timer
}

func (t *Transport) acquire(r *http.Request) (*http.ClientConn, *poolEntry, error) {
	key := endpoint{
		scheme:  r.URL.Scheme,
		address: net.JoinHostPort(r.URL.Hostname(), r.URL.Port()),
		http1:   r.URL.Scheme == "https" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket"),
	}
	p := &t.pool
	if !fresh(r.Context()) {
		p.mu.Lock()
		for conn, e := range p.entries {
			if p.retired || e.endpoint != key || e.draining || conn.Reserve() != nil {
				continue
			}
			if e.timer != nil {
				e.timer.Stop()
				e.timer = nil
			}
			e.leases++
			p.mu.Unlock()
			return conn, e, nil
		}
		p.mu.Unlock()
	}
	dial := t.native
	if key.http1 {
		dial = t.upgrade
	}
	ctx, cancel := context.WithTimeout(r.Context(), t.options.Connect)
	defer cancel()
	entry := &poolEntry{endpoint: key, leases: 1}
	ctx = context.WithValue(ctx, entryKey{}, entry)
	if key.scheme == "https" {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			TLSHandshakeDone: func(cs tls.ConnectionState, _ error) { entry.h2 = cs.NegotiatedProtocol == "h2" },
		})
	}
	conn, err := dial.NewClientConn(ctx, key.scheme, key.address)
	if err != nil {
		return nil, nil, err
	}
	if err = conn.Reserve(); err != nil {
		conn.Close()
		return nil, nil, err
	}
	p.mu.Lock()
	entry.draining = p.retired
	p.entries[conn] = entry
	p.mu.Unlock()
	return conn, entry, nil
}

func (p *connPool) detach(conn *http.ClientConn) { p.mu.Lock(); delete(p.entries, conn); p.mu.Unlock() }

func (p *connPool) release(conn *http.ClientConn, failed bool) {
	p.mu.Lock()
	entry := p.entries[conn]
	// A bodyless response can be closed after a later request upgraded the socket.
	if entry == nil {
		p.mu.Unlock()
		return
	}
	entry.leases--
	entry.draining = entry.draining || p.retired || failed || conn.Err() != nil
	if entry.leases > 0 {
		p.mu.Unlock()
		return
	}
	idle, host := 0, 0
	for _, e := range p.entries {
		if e.timer != nil {
			idle++
			if e.endpoint == entry.endpoint {
				host++
			}
		}
	}
	if entry.draining || idle >= maxIdle || host >= maxIdlePerHost {
		delete(p.entries, conn)
		p.mu.Unlock()
		conn.Close()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(idleTimeout, func() {
		p.mu.Lock()
		if entry.timer != timer {
			p.mu.Unlock()
			return
		}
		delete(p.entries, conn)
		p.mu.Unlock()
		conn.Close()
	})
	entry.timer = timer
	p.mu.Unlock()
}

// Retire permanently disables Go pool sharing, including for dials already underway.
// Run the returned cleanup outside the publication and registry locks.
func (t *Transport) Retire() func() {
	t.pool.mu.Lock()
	t.pool.retired = true
	t.pool.mu.Unlock()
	return t.CloseIdleConnections
}

func (t *Transport) PoolStats() (idle, leased int) {
	t.pool.mu.Lock()
	defer t.pool.mu.Unlock()
	for conn, e := range t.pool.entries {
		if e.timer != nil && conn.Err() == nil {
			idle++
		}
		leased += e.leases
	}
	return idle, leased
}

func (p *connPool) closeIdle() {
	var idle []*http.ClientConn
	p.mu.Lock()
	for conn, e := range p.entries {
		if e.timer == nil {
			e.draining = true
			continue
		}
		e.timer.Stop()
		e.timer = nil
		delete(p.entries, conn)
		idle = append(idle, conn)
	}
	p.mu.Unlock()
	for _, conn := range idle {
		conn.Close()
	}
}

type leasedBody struct {
	io.ReadCloser
	beforeClose func()
	release     func()
}

func (b *leasedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.release()
	}
	return n, err
}

func (b *leasedBody) Close() error {
	// HTTP/2 Close can wait for the writer. Keep the lease until it returns.
	b.beforeClose()
	err := b.ReadCloser.Close()
	b.release()
	return err
}
