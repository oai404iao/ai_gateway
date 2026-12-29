package ws

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"unicode/utf8"

	"github.com/coder/websocket"
)

var errInputBusy = errors.New("downstream input budget exhausted")

// coder/websocket treats any wrapped EOF as message EOF, even while reading
// a continuation header. A TCP EOF must not turn a non-FIN prefix into a create.
type downstreamConn struct{ net.Conn }

func (c downstreamConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

type downstreamWriter struct {
	http.ResponseWriter
	http.Hijacker
	onHijack func(net.Conn)
}

func wrapDownstream(w http.ResponseWriter, onHijack func(net.Conn)) http.ResponseWriter {
	for current := w; ; {
		switch v := current.(type) {
		case http.Hijacker:
			return downstreamWriter{w, v, onHijack}
		case interface{ Unwrap() http.ResponseWriter }:
			current = v.Unwrap()
		default:
			return w
		}
	}
}

func (w downstreamWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := w.Hijacker.Hijack()
	if err != nil {
		return nil, nil, err
	}
	w.onHijack(c)
	return downstreamConn{c}, rw, nil
}

func (h *Handler) readDownstream(parent context.Context, c *websocket.Conn, limit int64, disconnect context.CancelFunc) *peer {
	var block [8 << 10]byte
	var tail io.Reader
	var tailDone chan struct{}
	stop := func(err error) frame {
		c.CloseNow()
		disconnect()
		return frame{err: err}
	}
	return readPeer(parent, c, func(ctx context.Context) frame {
		// A refusal can happen before FIN. Only this reader can consume the
		// remainder, still subject to SetReadLimit and the connection context.
		if tail != nil {
			_, err := io.Copy(io.Discard, tail)
			tail = nil
			close(tailDone)
			if err != nil {
				return stop(err)
			}
		}
		kind, r, err := c.Reader(ctx)
		if err == nil && kind != websocket.MessageText {
			if _, err = io.Copy(io.Discard, r); err == nil {
				return frame{err: errBinary}
			}
		}
		var f frame
		if err == nil {
			err = h.readInput(r, block[:], limit, &f, tailDone != nil)
		}
		if err != nil {
			f.release()
			if err == errInputBusy {
				tail, tailDone = r, make(chan struct{})
				return frame{busy: tailDone}
			}
			return stop(err)
		}
		if !utf8.Valid(f.data) {
			f.release()
			return frame{err: errors.New("invalid websocket message")}
		}
		return f
	})
}

func (h *Handler) readInput(r io.Reader, block []byte, limit int64, f *frame, controlOnly bool) error {
	if !controlOnly && h.config.NewInput != nil {
		f.input = h.config.NewInput()
	}
	used := 0
	for {
		n, err := r.Read(block[used:])
		used += n
		if int64(used) > limit-int64(len(f.data)) {
			// At N+1 the next Read sends coder/websocket's 1009 without waiting for FIN.
			r.Read(block[:1])
			return websocket.ErrMessageTooBig
		}
		if err != nil && err != io.EOF {
			return err
		}
		// Only the fixed first block can bypass the budget, and only for a
		// complete interrupt. Fragmentation must not change that decision.
		if len(f.data) == 0 && used < len(block) {
			if err != io.EOF {
				if f.input != nil {
					f.input.ReservePrefix(int64(used))
				}
				continue
			}
			var msg request
			if json.Unmarshal(block[:used], &msg) == nil && msg.Type == "response.interrupt" {
				f.release()
				f.data = append(f.data, block[:used]...)
				return nil
			}
		}
		if controlOnly {
			return errors.New("expected interrupt after input refusal")
		}
		if f.input != nil && used > 0 && !f.input.Reserve(int64(len(f.data))+int64(used)) {
			return errInputBusy
		}
		f.data = append(f.data, block[:used]...)
		used = 0
		if err == io.EOF {
			return nil
		}
	}
}
