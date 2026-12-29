package transport

import (
	"cmp"
	"context"
	"net"
	"sync/atomic"
	"time"
)

type entryKey struct{}

type uploadConn struct {
	net.Conn
	active *atomic.Pointer[requestBody]
}

func (c uploadConn) Write(p []byte) (int, error) {
	b := c.active.Load()
	if b == nil {
		return c.Conn.Write(p)
	}
	// HTTP/1 can flush buffered bytes after WroteRequest. HTTP/2 never attaches a stream here.
	b.progress(true)
	n, err := c.Conn.Write(p)
	b.progress(false)
	return n, err
}

func (b *requestBody) watch(ctx context.Context, idle time.Duration) context.Context {
	ctx, b.cancel = context.WithCancelCause(ctx)
	b.idle = idle
	b.until = time.Now().Add(idle)
	b.mu.Lock()
	b.timer = time.AfterFunc(idle, b.expire)
	b.mu.Unlock()
	return ctx
}

func (b *requestBody) progress(writing bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer == nil {
		return
	}
	if b.written && !writing {
		b.timer.Stop()
		b.until = time.Time{}
		return
	}
	b.until = time.Now().Add(b.idle)
	if b.written {
		b.timer.Reset(b.idle)
	}
}

func (b *requestBody) expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer == nil || b.until.IsZero() {
		return
	}
	if left := time.Until(b.until); left > 0 {
		b.timer.Reset(left)
		return
	}
	b.cancel(cmp.Or(b.failed, ErrUploadTimeout))
}

func (b *requestBody) wroteRequest() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.written = true
	if b.timer != nil {
		b.timer.Stop()
		b.until = time.Time{}
	}
}

func (b *requestBody) stopWatch() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.timer.Stop()
	b.timer = nil
	return b.written
}
