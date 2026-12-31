package ws_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

const create = `{"type":"response.create","model":"test"}`
const next = `{"type":"response.create","model":"test","previous_response_id":"resp1"}`
const interrupt = `{"type":"response.interrupt","response_id":"resp1"}`
const ack = `{"type":"response.interrupt.accepted","response_id":"resp1"}`
const created = `{"type":"response.created","response":{"id":"resp1"}}`
const completed = `{"type":"response.completed","response":{"id":"resp1","usage":{"input_tokens":3,"attribution":"private"}}}`

type fixture struct {
	ctx          context.Context
	addr         string
	results      chan ws.Result
	handler      *ws.Handler
	calls, dials atomic.Int32
	revoked      atomic.Bool
	revision     atomic.Int32
}

func start(t *testing.T, maxIdle int, script func(context.Context, *websocket.Conn, string)) *fixture {
	t.Helper()
	return startWithDrain(t, maxIdle, 0, nil, script)
}
func startWithDrain(t *testing.T, maxIdle int, timeout time.Duration, onDrain func(), script func(context.Context, *websocket.Conn, string)) *fixture {
	t.Helper()
	return startWithHooks(t, maxIdle, timeout, ws.Attempt{OnDrain: onDrain}, script)
}
func startWithHooks(t *testing.T, maxIdle int, timeout time.Duration, hooks ws.Attempt, script func(context.Context, *websocket.Conn, string)) *fixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	f := &fixture{ctx: ctx, results: make(chan ws.Result, 8)}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		f.dials.Add(1)
		for {
			_, msg, err := c.Read(ctx)
			if err != nil {
				return
			}
			f.calls.Add(1)
			script(ctx, c, string(msg))
		}
	}))
	t.Cleanup(up.Close)
	h := ws.New(ws.Config{CancelDrainTimeout: timeout, MaxIdle: maxIdle, Authenticate: func(r *http.Request, _ bool) (string, error) {
		key := r.Header.Get("X-Key")
		if key == "" || f.revoked.Load() {
			return "", &ws.Error{Status: 401, Code: "invalid_api_key"}
		}
		return key, nil
	}, Admit: func(*http.Request, string, []byte) (ws.Prepare, error) {
		return func(ws.Route) (ws.Attempt, error) {
			a := hooks
			a.Route = ws.Route{ID: "route"}
			a.URL = "ws" + strings.TrimPrefix(up.URL, "http")
			a.Identity = fmt.Sprint(f.revision.Load())
			a.Finish = func(result ws.Result) { f.results <- result }
			return a, nil
		}, nil
	}})
	f.handler = h
	gateway := httptest.NewServer(h)
	t.Cleanup(gateway.Close)
	t.Cleanup(h.Close)
	f.addr = "ws" + strings.TrimPrefix(gateway.URL, "http") + "/v1/responses"
	return f
}

func (f *fixture) connect(t *testing.T, key string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.Dial(f.ctx, f.addr, &websocket.DialOptions{HTTPHeader: http.Header{"X-Key": {key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return c
}

func (f *fixture) send(t *testing.T, c *websocket.Conn, b string) {
	t.Helper()
	if err := c.Write(f.ctx, websocket.MessageText, []byte(b)); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) expect(t *testing.T, c *websocket.Conn, want string) {
	t.Helper()
	_, b, err := c.Read(f.ctx)
	if err != nil || !bytes.Contains(b, []byte(want)) || bytes.Contains(b, []byte("private")) {
		t.Fatalf("want %s, got %q (%v)", want, b, err)
	}
}

func (f *fixture) finish(t *testing.T, delivery, terminal string) ws.Result {
	t.Helper()
	select {
	case r := <-f.results:
		if r.DeliveryOutcome != delivery || r.Facts.Terminal != terminal {
			t.Fatalf("want %s/%s got %+v", delivery, terminal, r)
		}
		return r
	case <-f.ctx.Done():
		t.Fatal("missing result")
		return ws.Result{}
	}
}

func reply(ctx context.Context, c *websocket.Conn, msg string) {
	c.Write(ctx, websocket.MessageText, []byte(completed))
}

func TestContinuationAndIsolation(t *testing.T) {
	t.Parallel()
	f := start(t, 3, reply)
	a := f.connect(t, "A")
	f.send(t, a, create)
	f.expect(t, a, "response.completed")
	r := f.finish(t, "delivered", "completed")
	if string(r.Terminal) != completed {
		t.Fatal("accounting lost original event")
	}
	b := f.connect(t, "B")
	f.send(t, b, next)
	f.expect(t, b, "previous_response_not_found")
	f.finish(t, "not_committed", "")
	a.CloseNow()
	a = f.connect(t, "A")
	f.send(t, a, next)
	f.expect(t, a, "response.completed")
	f.finish(t, "delivered", "completed")
	f.revision.Add(1)
	f.send(t, a, next)
	f.expect(t, a, "previous_response_not_found")
	f.finish(t, "not_committed", "")
	if f.calls.Load() != 2 || f.dials.Load() != 1 {
		t.Fatalf("calls %d dials %d", f.calls.Load(), f.dials.Load())
	}
	f.revoked.Store(true)
	f.send(t, a, create)
	f.expect(t, a, "invalid_api_key")
	if _, resp, err := websocket.Dial(f.ctx, f.addr, nil); err == nil || resp == nil || resp.StatusCode != 401 {
		t.Fatalf("expected 401 got %v %v", resp, err)
	}
}

func TestInterruptMetadata(t *testing.T) {
	const filtered = `{"type":"response.interrupt","response_id":"resp1","mode":"discard_partial_items"}`
	const raw = `{"type":"response.interrupt","response_id":"resp1","mode":"discard_partial_items","metadata":"private"}`
	for _, tc := range []struct {
		filter bool
		want   string
	}{{false, raw}, {true, filtered}} {
		seen := make(chan string, 1)
		f := startWithHooks(t, 1, 0, ws.Attempt{FilterClientMetadata: tc.filter}, func(ctx context.Context, c *websocket.Conn, msg string) {
			if msg == create {
				c.Write(ctx, websocket.MessageText, []byte(created))
				return
			}
			seen <- msg
			c.Write(ctx, websocket.MessageText, []byte(ack))
			c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.incomplete","response":{"id":"resp1","incomplete_details":{"reason":"interrupted"}}}`))
		})
		c := f.connect(t, "A")
		f.send(t, c, create)
		f.expect(t, c, "response.created")
		f.send(t, c, raw)
		f.expect(t, c, "interrupt.accepted")
		if got := <-seen; got != tc.want {
			t.Fatal(got)
		}
		f.expect(t, c, "response.incomplete")
		f.finish(t, "delivered", "interrupted")
	}
}

func TestInterrupt(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"early", "late", "detached", "wrong"} {
		t.Run(mode, func(t *testing.T) {
			f := start(t, 2, func(ctx context.Context, c *websocket.Conn, msg string) {
				send := func(b string) { c.Write(ctx, websocket.MessageText, []byte(b)) }
				switch msg {
				case create:
					send(created)
				case interrupt:
					if mode == "wrong" {
						send(strings.Replace(ack, "resp1", "foreign", 1))
						return
					}
					if mode == "early" {
						send(ack)
					}
					send(`{"type":"response.incomplete","response":{"id":"resp1","incomplete_details":{"reason":"interrupted"}}}`)
					if mode == "late" {
						send(ack)
					}
				case next:
					send(strings.Replace(completed, "resp1", "resp2", 1))
				}
			})
			c := f.connect(t, "A")
			f.send(t, c, create)
			f.expect(t, c, "response.created")
			f.send(t, c, interrupt)
			if mode == "wrong" {
				if f.finish(t, "delivered", "").Code != "invalid_interrupt_event" {
					t.Fatal("foreign ACK allowed")
				}
				return
			}
			if mode == "early" {
				f.expect(t, c, "interrupt.accepted")
			}
			f.expect(t, c, "response.incomplete")
			if mode == "detached" {
				f.send(t, c, next)
				f.finish(t, "delivered", "failed")
				f.expect(t, c, "previous_response_not_found")
				if f.calls.Load() != 2 {
					t.Fatal("unacknowledged interrupt reused")
				}
				return
			}
			f.finish(t, "delivered", "interrupted")
			if mode == "late" {
				f.expect(t, c, "interrupt.accepted")
			}
			f.send(t, c, next)
			f.expect(t, c, "resp2")
			f.finish(t, "delivered", "completed")
			if f.dials.Load() != 1 {
				t.Fatal("continuation opened another connection")
			}
		})
	}
}

func TestNoPoolAndCancellation(t *testing.T) {
	t.Parallel()
	f := start(t, 0, reply)
	c := f.connect(t, "A")
	for i := 0; i < 2; i++ {
		f.send(t, c, create)
		f.expect(t, c, "response.completed")
		f.finish(t, "delivered", "completed")
	}
	if f.dials.Load() != 2 {
		t.Fatal("idle capacity ignored")
	}
	stalled := start(t, 1, func(ctx context.Context, c *websocket.Conn, msg string) {
		c.Write(ctx, websocket.MessageText, []byte(created))
	})
	d := stalled.connect(t, "A")
	stalled.send(t, d, create)
	stalled.expect(t, d, "response.created")
	d.CloseNow()
	stalled.finish(t, "disconnected", "")
}

type dispatchDialer struct {
	transport.Conn
	marked, writes int
}

func (d *dispatchDialer) Dial(ctx context.Context, url string, h http.Header) (transport.Conn, *http.Response, error) {
	conn, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		return nil, res, err
	}
	d.Conn = conn
	return d, res, nil
}

func (d *dispatchDialer) Write(ctx context.Context, kind websocket.MessageType, b []byte) error {
	d.writes++
	if d.marked != d.writes {
		return fmt.Errorf("write %d with %d dispatch marks", d.writes, d.marked)
	}
	return d.Conn.Write(ctx, kind, b)
}

func TestDispatchOnContinuation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := &fixture{ctx: ctx, results: make(chan ws.Result, 4)}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		f.dials.Add(1)
		for {
			_, msg, err := c.Read(ctx)
			if err != nil {
				return
			}
			f.calls.Add(1)
			reply(ctx, c, string(msg))
		}
	}))
	defer up.Close()
	var d dispatchDialer
	h := ws.New(ws.Config{MaxIdle: 1, Authenticate: func(*http.Request, bool) (string, error) { return "id", nil }, Admit: func(_ *http.Request, _ string, b []byte) (ws.Prepare, error) {
		return func(preferred ws.Route) (ws.Attempt, error) {
			if bytes.Equal(b, []byte(next)) && preferred.ID != "original" {
				t.Errorf("continuation routed to %q", preferred.ID)
			}
			return ws.Attempt{Route: ws.Route{ID: "original"}, URL: "ws" + strings.TrimPrefix(up.URL, "http"), Dialer: &d,
				Permit: func(context.Context) *ws.Error {
					if f.revoked.Load() {
						return &ws.Error{Status: 403, Code: "denied"}
					}
					return nil
				},
				OnDispatch: func() { d.marked++ }, Finish: func(r ws.Result) { f.results <- r }}, nil
		}, nil
	}})
	srv := httptest.NewServer(h)
	defer srv.Close()
	defer h.Close()
	f.addr = "ws" + strings.TrimPrefix(srv.URL, "http")
	c := f.connect(t, "A")
	for _, msg := range []string{create, next} {
		f.send(t, c, msg)
		f.expect(t, c, "response.completed")
		f.finish(t, "delivered", "completed")
	}
	f.revoked.Store(true)
	f.send(t, c, next)
	f.expect(t, c, "denied")
	denied := f.finish(t, "delivered", "")
	if denied.Dispatch != transport.NotSent || f.dials.Load() != 1 || f.calls.Load() != 2 || d.marked != 2 || d.writes != 2 {
		t.Fatalf("dispatch=%v dials=%d calls=%d marks=%d writes=%d", denied.Dispatch, f.dials.Load(), f.calls.Load(), d.marked, d.writes)
	}
}

func TestCollisionIsNeverDispatched(t *testing.T) {
	t.Parallel()
	f := start(t, 3, reply)
	c := f.connect(t, "A")
	for _, msg := range []string{create, strings.Replace(create, "test", "other", 1)} {
		f.send(t, c, msg)
		f.expect(t, c, "response.completed")
		f.finish(t, "delivered", "completed")
	}
	f.send(t, c, next)
	f.expect(t, c, "previous_response_not_found")
	f.finish(t, "not_committed", "")
	if f.calls.Load() != 2 {
		t.Fatalf("ambiguous request reached provider")
	}
}

func TestCollisionDuringPermit(t *testing.T) {
	var permits atomic.Int32
	paused, resume := make(chan struct{}), make(chan struct{})
	permit := func(ctx context.Context) *ws.Error {
		if permits.Add(1) == 2 {
			close(paused)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
		return nil
	}
	f := startWithHooks(t, 2, 0, ws.Attempt{Permit: permit}, reply)
	a, b := f.connect(t, "A"), f.connect(t, "A")
	f.send(t, a, create)
	f.expect(t, a, "response.completed")
	f.finish(t, "delivered", "completed")
	f.send(t, a, next)
	select {
	case <-paused:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	f.send(t, b, create)
	f.expect(t, b, "response.completed")
	f.finish(t, "delivered", "completed")
	close(resume)
	f.expect(t, a, "previous_response_not_found")
	if r := f.finish(t, "delivered", ""); r.Dispatch != transport.NotSent || f.calls.Load() != 2 {
		t.Fatal(r.Dispatch, f.calls.Load())
	}
}

func TestCompletedInterruptAndShutdown(t *testing.T) {
	t.Parallel()
	f := start(t, 1, func(ctx context.Context, c *websocket.Conn, msg string) {
		c.Write(ctx, websocket.MessageText, []byte(created))
		reply(ctx, c, msg)
	})
	c := f.connect(t, "A")
	f.send(t, c, create)
	f.expect(t, c, "response.created")
	f.expect(t, c, "response.completed")
	f.finish(t, "delivered", "completed")
	f.send(t, c, interrupt)
	f.expect(t, c, "response.interrupt.failed")
	if f.calls.Load() != 1 {
		t.Fatal("completed interrupt reached upstream")
	}
	f.handler.Close()
	if _, _, err := c.Read(f.ctx); err == nil || f.ctx.Err() != nil {
		t.Fatal("idle client did not close on shutdown")
	}
}

func TestWSDrainLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, reason string }{
		{"timeout", "timeout"}, {"bytes", "bytes"}, {"fragment", "bytes"}, {"events", "events"}, {"shutdown", "shutdown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			f := startWithDrain(t, 1, 600*time.Millisecond, func() { close(entered) }, func(ctx context.Context, c *websocket.Conn, msg string) {
				c.Write(ctx, websocket.MessageText, []byte(created))
				select {
				case <-entered:
				case <-ctx.Done():
					return
				}
				switch tc.name {
				case "events":
					for range 256 {
						if c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.metadata"}`)) != nil {
							return
						}
					}
				case "fragment":
					out, err := c.Writer(ctx, websocket.MessageText)
					if err != nil {
						t.Error(err)
						return
					}
					io.WriteString(out, strings.Repeat("x", 1<<20))
					return
				case "bytes":
					c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.output_text.delta","delta":"`+strings.Repeat("x", 1<<20)+`"}`))
				default:
					return
				}
				c.Write(ctx, websocket.MessageText, []byte(completed))
			})
			c := f.connect(t, "owner")
			f.send(t, c, create)
			f.expect(t, c, "response.created")
			c.CloseNow()
			select {
			case <-entered:
			case <-f.ctx.Done():
				t.Fatal("did not drain")
			}
			if tc.name == "shutdown" {
				f.handler.Close()
			}
			r := f.finish(t, "disconnected", "")
			f.handler.Close()
			stats := f.handler.Stats()
			if r.Drain.Reason != tc.reason || r.Drain.Duration > time.Second || stats.Idle != 0 || stats.Leased != 0 || stats.Discarded != 1 {
				t.Fatalf("drain=%+v stats=%+v", r.Drain, stats)
			}
		})
	}
}

func pendingInterrupt(t *testing.T, onDrain func(), gate *gatedDialer) (*fixture, *websocket.Conn, *websocket.Conn) {
	t.Helper()
	var dialer transport.Dialer
	if gate != nil {
		dialer = gate
	}
	upstream := make(chan *websocket.Conn, 1)
	f := startWithHooks(t, 1, 500*time.Millisecond, ws.Attempt{OnDrain: onDrain, Dialer: dialer}, func(ctx context.Context, c *websocket.Conn, msg string) {
		switch msg {
		case create:
			c.Write(ctx, websocket.MessageText, []byte(created))
		case interrupt:
			upstream <- c
		case next:
			c.Write(ctx, websocket.MessageText, []byte(strings.Replace(completed, "resp1", "resp2", 1)))
		}
	})
	c := f.connect(t, "A")
	f.send(t, c, create)
	f.expect(t, c, created)
	if gate != nil {
		gate.armed.Store(true)
	}
	f.send(t, c, interrupt)
	select {
	case up := <-upstream:
		return f, c, up
	case <-f.ctx.Done():
		t.Fatal("missing interrupt")
		return nil, nil, nil
	}
}

func TestInterruptInvalidSuffix(t *testing.T) {
	t.Parallel()
	const rejected = `{"type":"response.interrupt.failed","response_id":"resp1"}`
	const complete = `{"type":"response.completed","response":{"id":"resp1"}}`
	const interrupted = `{"type":"response.incomplete","response":{"id":"resp1","incomplete_details":{"reason":"interrupted"}}}`
	const metadata = `{"type":"response.metadata"}`
	const invalid = "invalid_interrupt_event"
	for _, tc := range []struct {
		name                string
		prefix              []string
		bad, terminal, code string
	}{
		{"sent", nil, `{"type":"response.completed","response":{}}`, "", invalid},
		{"accepted", []string{ack}, rejected, "", invalid},
		{"rejected", []string{rejected}, ack, "", invalid},
		{"completed", []string{complete}, interrupted, "completed", ""},
		{"interrupted", []string{interrupted}, complete, "failed", invalid},
	} {
		for _, suffix := range []struct{ name, frame string }{
			{"out_of_order", tc.bad},
			{"missing_ack_id", `{"type":"response.interrupt.accepted"}`},
			{"foreign_metadata", `{"type":"response.metadata","response_id":"other"}`},
		} {
			t.Run(tc.name+"/"+suffix.name, func(t *testing.T) {
				f, c, up := pendingInterrupt(t, nil, nil)
				for _, frame := range append(tc.prefix, metadata) {
					f.send(t, up, frame)
					f.expect(t, c, frame)
				}
				f.send(t, up, suffix.frame)
				if _, b, err := c.Read(f.ctx); err == nil || f.ctx.Err() != nil {
					t.Fatalf("expected close, got %q: %v", b, err)
				}
				r := f.finish(t, "delivered", tc.terminal)
				if stats := f.handler.Stats(); r.Code != tc.code || stats.Discarded != 1 || stats.Idle != 0 {
					t.Fatalf("result=%+v stats=%+v", r, stats)
				}
			})
		}
	}
}

func TestCompletedBeforeInterruptAck(t *testing.T) {
	t.Parallel()
	complete := func(t *testing.T) (*fixture, *websocket.Conn, *websocket.Conn) {
		t.Helper()
		f, c, up := pendingInterrupt(t, nil, nil)
		f.send(t, up, completed)
		f.expect(t, c, "response.completed")
		r := f.finish(t, "delivered", "completed")
		if r.Code != "" || r.Status != 200 || r.Timing.DeliveryEnd.IsZero() || string(r.Terminal) != completed {
			t.Fatal(r)
		}
		return f, c, up
	}
	t.Run("rejected", func(t *testing.T) {
		f, c, up := complete(t)
		rejected := strings.Replace(ack, "accepted", "failed", 1)
		f.send(t, up, rejected)
		f.expect(t, c, rejected)
		f.send(t, c, next)
		f.expect(t, c, "resp2")
		f.finish(t, "delivered", "completed")
	})
	t.Run("queued_timeout", func(t *testing.T) {
		f, c, _ := complete(t)
		f.send(t, c, next)
		f.expect(t, c, "previous_response_not_found")
		f.finish(t, "not_committed", "")
		if f.calls.Load() != 2 || f.handler.Stats().Discarded != 1 {
			t.Fatal(f.handler.Stats())
		}
	})
	t.Run("accepted", func(t *testing.T) {
		f, c, up := complete(t)
		f.send(t, c, next)
		first := make(chan string, 1)
		go func() { _, b, _ := c.Read(f.ctx); first <- string(b) }()
		if err := c.Ping(f.ctx); err != nil {
			t.Fatal(err)
		}
		f.send(t, up, ack)
		if got := <-first; got != ack {
			t.Fatal(got)
		}
		f.expect(t, c, "previous_response_not_found")
		f.finish(t, "not_committed", "")
	})
	for _, tc := range []struct{ name, tail string }{
		{"wrong", strings.Replace(ack, "resp1", "other", 1)},
		{"malformed", "{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c, up := complete(t)
			f.send(t, up, tc.tail)
			if _, b, err := c.Read(f.ctx); err == nil || f.ctx.Err() != nil {
				t.Fatalf("unexpected tail %q: %v", b, err)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		f, c, up := complete(t)
		up.CloseNow()
		if _, b, err := c.Read(f.ctx); err == nil || f.ctx.Err() != nil {
			t.Fatalf("unexpected tail %q: %v", b, err)
		}
	})
}

func TestInterruptDrain(t *testing.T) {
	t.Parallel()
	const incomplete = `{"type":"response.incomplete","response":{"id":"resp1","incomplete_details":{"reason":"interrupted"},"usage":{"input_tokens":4,"output_tokens":1}}}`
	const metadata = `{"type":"response.metadata","response_id":"resp1"}`
	for _, tc := range []struct {
		name          string
		before, after []string
		want, reason  string
		events        int
	}{
		{"early", nil, []string{ack, incomplete}, "interrupted", "interrupted", 2},
		{"late", nil, []string{incomplete, metadata, ack}, "interrupted", "interrupted", 3},
		{"after_delivery", []string{incomplete}, []string{ack}, "interrupted", "interrupted", 1},
		{"rejected", nil, []string{incomplete, strings.Replace(ack, "accepted", "failed", 1)}, "failed", "failed", 2},
		{"foreign", nil, []string{incomplete, strings.Replace(ack, "resp1", "other", 1)}, "failed", "invalid_interrupt_event", 2},
		{"invalid", nil, []string{incomplete, completed, ack}, "failed", "invalid_interrupt_event", 2},
		{"missing", nil, []string{incomplete}, "failed", "timeout", 1},
		{"budget", nil, slices.Concat([]string{incomplete}, slices.Repeat([]string{metadata}, 255), []string{ack}), "failed", "events", 256},
		{"bytes", nil, []string{incomplete, strings.Repeat("x", 1<<20)}, "failed", "bytes", 1},
		{"shutdown", []string{incomplete}, nil, "failed", "shutdown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			f, c, up := pendingInterrupt(t, func() { close(entered) }, nil)
			for _, frame := range tc.before {
				f.send(t, up, frame)
				f.expect(t, c, frame)
			}
			c.CloseNow()
			select {
			case <-entered:
			case <-f.ctx.Done():
				t.Fatal("did not drain")
			}
			if tc.name == "shutdown" {
				f.handler.Close()
			}
			for _, frame := range tc.after {
				if up.Write(f.ctx, websocket.MessageText, []byte(frame)) != nil {
					break
				}
			}
			r := f.finish(t, "disconnected", tc.want)
			stats := f.handler.Stats()
			if r.Drain.Reason != tc.reason || r.Drain.Events != tc.events || r.Drain.Duration > time.Second || stats.Idle != 0 || stats.Leased != 0 || stats.Discarded != 1 {
				t.Fatalf("result=%+v stats=%+v", r, stats)
			}
			if u := r.Facts.Usage; r.Facts.UsageState != "final" || u == nil || u.InputTokens != 4 || u.OutputTokens != 1 {
				t.Fatalf("usage=%+v state=%s", u, r.Facts.UsageState)
			}
		})
	}
}

type gatedDialer struct {
	armed   atomic.Bool
	release chan error
	closed  chan struct{}
}
type gatedConn struct {
	net.Conn
	gate *gatedDialer
	once sync.Once
}

func (d *gatedDialer) Dial(ctx context.Context, url string, h http.Header) (transport.Conn, *http.Response, error) {
	tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &gatedConn{Conn: c, gate: d}, nil
	}}
	return websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}, HTTPHeader: h})
}
func (c *gatedConn) Write(b []byte) (int, error) {
	armed := c.gate.armed.Swap(false)
	n, err := c.Conn.Write(b)
	if err != nil || !armed {
		return n, err
	}
	select {
	case err := <-c.gate.release:
		return n, err
	case <-c.gate.closed:
		return 0, net.ErrClosed
	}
}
func (c *gatedConn) Close() error {
	c.once.Do(func() { close(c.gate.closed) })
	return c.Conn.Close()
}

func TestInterruptWriteDisconnect(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"delivered", "write_error", "timeout", "shutdown"} {
		t.Run(name, func(t *testing.T) {
			gate := &gatedDialer{release: make(chan error, 1), closed: make(chan struct{})}
			entered := make(chan struct{})
			f, c, up := pendingInterrupt(t, func() { close(entered) }, gate)
			if name == "write_error" {
				gate.release <- io.ErrShortWrite
				r := f.finish(t, "delivered", "")
				if r.Code != "response_interrupt_send_failed" || !r.Drain.Started.IsZero() {
					t.Fatal(r)
				}
				return
			}
			c.CloseNow()
			select {
			case <-entered:
			case <-gate.closed:
				t.Fatal("upstream closed during interrupt write")
			case <-f.ctx.Done():
				t.Fatal("no drain")
			}
			switch name {
			case "delivered":
				gate.release <- nil
				f.send(t, up, `{"type":"response.incomplete","response":{"id":"resp1","incomplete_details":{"reason":"interrupted"},"usage":{"input_tokens":4,"output_tokens":1}}}`)
				f.send(t, up, ack)
				r := f.finish(t, "disconnected", "interrupted")
				if r.Facts.UsageState != "final" || r.Drain.Events != 2 || f.handler.Stats().Discarded != 1 {
					t.Fatal(r)
				}
			case "shutdown":
				f.handler.Close()
				fallthrough
			case "timeout":
				r := f.finish(t, "disconnected", "")
				if r.Drain.Reason != name || r.Drain.Duration > time.Second {
					t.Fatal(r)
				}
			}
		})
	}
}
