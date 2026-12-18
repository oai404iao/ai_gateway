package ws_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	ipcclient "github.com/oai404iao/ai_gateway/internal/connector"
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
	h := ws.New(ws.Config{MaxIdle: maxIdle, Authenticate: func(r *http.Request, _ bool) (string, error) {
		key := r.Header.Get("X-Key")
		if key == "" || f.revoked.Load() {
			return "", &ws.Error{Status: 401, Code: "invalid_api_key"}
		}
		return key, nil
	}, Prepare: func(ctx context.Context, r *http.Request, msg []byte, preferred ws.Route) (ws.Attempt, error) {
		return ws.Attempt{Route: ws.Route{ID: "route"}, URL: "ws" + strings.TrimPrefix(up.URL, "http"), Identity: fmt.Sprint(f.revision.Load()), Finish: func(result ws.Result) { f.results <- result }}, nil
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

func (f *fixture) finish(t *testing.T, want string) ws.Result {
	t.Helper()
	select {
	case r := <-f.results:
		if r.Outcome != want {
			t.Fatalf("want %s got %+v", want, r)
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
	f := start(t, 3, reply)
	a := f.connect(t, "A")
	f.send(t, a, create)
	f.expect(t, a, "response.completed")
	r := f.finish(t, "succeeded")
	if string(r.Terminal) != completed {
		t.Fatal("accounting lost original event")
	}
	b := f.connect(t, "B")
	f.send(t, b, next)
	f.expect(t, b, "previous_response_not_found")
	f.finish(t, "failed")
	a.CloseNow()
	a = f.connect(t, "A")
	f.send(t, a, next)
	f.expect(t, a, "response.completed")
	f.finish(t, "succeeded")
	f.revision.Add(1)
	f.send(t, a, next)
	f.expect(t, a, "previous_response_not_found")
	f.finish(t, "failed")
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

func TestInterrupt(t *testing.T) {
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
					if mode == "detached" {
						send(ack)
					}
					send(strings.Replace(completed, "resp1", "resp2", 1))
				}
			})
			c := f.connect(t, "A")
			f.send(t, c, create)
			f.expect(t, c, "response.created")
			f.send(t, c, interrupt)
			if mode == "wrong" {
				if f.finish(t, "failed").Code != "invalid_interrupt_event" {
					t.Fatal("foreign ACK allowed")
				}
				return
			}
			if mode == "early" {
				f.expect(t, c, "interrupt.accepted")
			}
			f.expect(t, c, "response.incomplete")
			f.finish(t, "succeeded")
			if mode == "late" {
				f.expect(t, c, "interrupt.accepted")
			}
			f.send(t, c, next)
			f.expect(t, c, "resp2")
			f.finish(t, "succeeded")
			if f.dials.Load() != 1 {
				t.Fatal("continuation opened another connection")
			}
		})
	}
}

func TestNoPoolAndCancellation(t *testing.T) {
	f := start(t, 0, reply)
	c := f.connect(t, "A")
	for i := 0; i < 2; i++ {
		f.send(t, c, create)
		f.expect(t, c, "response.completed")
		f.finish(t, "succeeded")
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
	stalled.finish(t, "cancelled")
}

type connector struct {
	replies chan []byte
	begins  atomic.Int32
	writes  atomic.Int32
	closed  atomic.Bool
}

func (c *connector) Read(ctx context.Context) ([]byte, *ipcclient.SocketObservation, error) {
	select {
	case b := <-c.replies:
		return b, nil, nil
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

func (c *connector) Write(ctx context.Context, msg []byte) error {
	if c.begins.Load() != c.writes.Add(1) {
		return fmt.Errorf("missing Begin")
	}
	select {
	case c.replies <- []byte(completed):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *connector) Close() error { c.closed.Store(true); return nil }

func TestConnectorBeginsEveryCreateAndInvalidatesGeneration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := &fixture{ctx: ctx, results: make(chan ws.Result, 4)}
	ipc := &connector{replies: make(chan []byte)}
	h := ws.New(ws.Config{MaxIdle: 1, Authenticate: func(*http.Request, bool) (string, error) { return "id", nil }, Prepare: func(ctx context.Context, r *http.Request, b []byte, preferred ws.Route) (ws.Attempt, error) {
		if bytes.Equal(b, []byte(next)) && preferred.ID != "original" {
			t.Errorf("continuation routed to %q", preferred)
		}
		return ws.Attempt{Route: ws.Route{ID: "original"}, Identity: fmt.Sprint(f.revision.Load()), Dial: func(context.Context) (ws.Upstream, error) { f.dials.Add(1); return ipc, nil }, Begin: func(ctx context.Context, u ws.Upstream) error { u.(*connector).begins.Add(1); return nil }, Finish: func(r ws.Result) { f.results <- r }}, nil
	}})
	srv := httptest.NewServer(h)
	defer srv.Close()
	defer h.Close()
	f.addr = "ws" + strings.TrimPrefix(srv.URL, "http")
	c := f.connect(t, "A")
	for _, msg := range []string{create, next} {
		f.send(t, c, msg)
		f.expect(t, c, "response.completed")
		f.finish(t, "succeeded")
	}
	f.revision.Add(1)
	f.send(t, c, next)
	f.expect(t, c, "previous_response_not_found")
	f.finish(t, "failed")
	if f.dials.Load() != 1 || ipc.begins.Load() != 2 || ipc.writes.Load() != 2 {
		t.Fatalf("dials=%d begins=%d writes=%d", f.dials.Load(), ipc.begins.Load(), ipc.writes.Load())
	}
}

func TestCollisionIsNeverDispatched(t *testing.T) {
	f := start(t, 3, reply)
	c := f.connect(t, "A")
	for _, msg := range []string{create, strings.Replace(create, "test", "other", 1)} {
		f.send(t, c, msg)
		f.expect(t, c, "response.completed")
		f.finish(t, "succeeded")
	}
	f.send(t, c, next)
	f.expect(t, c, "previous_response_not_found")
	f.finish(t, "failed")
	if f.calls.Load() != 2 {
		t.Fatalf("ambiguous request reached provider")
	}
}

func TestCompletedInterruptAndShutdown(t *testing.T) {
	f := start(t, 1, func(ctx context.Context, c *websocket.Conn, msg string) {
		c.Write(ctx, websocket.MessageText, []byte(created))
		reply(ctx, c, msg)
	})
	c := f.connect(t, "A")
	f.send(t, c, create)
	f.expect(t, c, "response.created")
	f.expect(t, c, "response.completed")
	f.finish(t, "succeeded")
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
