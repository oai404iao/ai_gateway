package ws

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	facts "github.com/oai404iao/ai_gateway/internal/upstream"
)

var errBinary = errors.New("expected text message")

type frame struct {
	data      []byte
	input     *routing.Input
	busy      <-chan struct{}
	firstByte time.Time
	err       error
}

func (f *frame) release() {
	if f != nil && f.input != nil {
		f.input.Release()
		f.input = nil
	}
}

type peer struct {
	conn   transport.Conn
	frames chan frame
	cancel context.CancelFunc
}

// The peer can already be reading a message when delivery stops. Bound that
// read too, rather than allocating a full MaxMessageBytes before rejecting it.
type upstreamReader struct {
	firstByte         time.Time
	draining          atomic.Bool
	remaining, events int
}

var errDrainLimit = errors.New("websocket drain byte limit")

type messageReader struct {
	state *upstreamReader
	body  io.Reader
}

func (m messageReader) Read(b []byte) (int, error) {
	s := m.state
	if s.draining.Load() {
		b = b[:min(len(b), s.remaining)]
	}
	n, err := m.body.Read(b[:min(len(b), 32<<10)])
	if n > 0 && s.firstByte.IsZero() {
		s.firstByte = time.Now()
	}
	if s.draining.Load() {
		s.remaining -= n
		if s.remaining < 0 || s.remaining == 0 && err != io.EOF {
			return 0, errDrainLimit
		}
	}
	return n, err
}

func (s *upstreamReader) read(ctx context.Context, conn transport.Conn, limit int64) frame {
	s.firstByte = time.Time{}
	if s.draining.Load() && (s.remaining <= 0 || s.events >= facts.DrainEvents) {
		return frame{err: errDrainLimit}
	}
	kind, r, err := conn.Reader(ctx)
	if err != nil {
		return frame{err: err}
	}
	if kind != websocket.MessageText {
		return frame{err: errBinary}
	}
	b, err := io.ReadAll(messageReader{s, r})
	if s.draining.Load() {
		s.events++
	}
	if err == nil && (int64(len(b)) > limit || !utf8.Valid(b)) {
		err = errors.New("invalid websocket message")
	}
	return frame{data: b, err: err, firstByte: s.firstByte}
}

func readPeer(parent context.Context, c transport.Conn, read func(context.Context) frame) *peer {
	ctx, cancel := context.WithCancel(parent)
	p := &peer{c, make(chan frame), cancel}
	go func() {
		defer close(p.frames)
		for {
			f := read(ctx)
			select {
			case p.frames <- f:
			case <-ctx.Done():
				f.release()
				return
			}
			if f.err != nil {
				return
			}
		}
	}()
	return p
}

func (p *peer) close() {
	p.cancel()
	p.conn.CloseNow()
	for f := range p.frames {
		f.release()
	}
}

func (p *peer) write(ctx context.Context, b []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return p.conn.Write(ctx, websocket.MessageText, b)
}

func (p *peer) send(ctx context.Context, v any) bool {
	b, err := json.Marshal(v)
	return err == nil && p.write(ctx, b) == nil
}
