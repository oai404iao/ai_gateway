package relay_test

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/relay"
)

func TestWSDownstreamIdle(t *testing.T) {
	t.Parallel()
	const idle = 250 * time.Millisecond
	f := startRetirementWS(t, publicationService, func(s *relay.Service) { s.DownstreamWSIdle = idle })
	active := f.dial(t, "local-parity-only")
	f.send(t, active, retireCreate)
	up := f.event(t, 1, "response.create", "")
	expectExpiry := func(c *websocket.Conn, start time.Time) {
		t.Helper()
		ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
		defer cancel()
		_, _, err := c.Read(ctx)
		check(t, ctx.Err())
		if err == nil || time.Since(start) < idle {
			t.Fatalf("unexpected expiry after %s: %v", time.Since(start), err)
		}
		t.Logf("expired after %s: %v", time.Since(start), err)
	}
	start := time.Now()
	silent := f.dial(t, "second-local")
	expectExpiry(silent, start)
	inputUsage(t, f.Service, int64(len(retireCreate)), 1, 0)
	start = time.Now()
	f.send(t, up, retireDone)
	f.expect(t, active, retireDone)
	expectExpiry(active, start)
	drainInterruptSession(t, f.ctx, f.Service)
	if v := f.Load().WebSocket; v.DownstreamIdle != idle || v.DownstreamIdleTimeouts != 2 {
		t.Fatal(v)
	}
	f.stats(t, 1, 0, 0, 1, 1)
	f.receipt(t, "succeeded/completed/delivered", .006)
	inputUsage(t, f.Service, 0, 1, 0)
}

func TestWSInputResume(t *testing.T) {
	t.Parallel()
	f := newWSReload(t, publicationService)
	f.turn(t, "", 1, 1, .006)
	const resume = `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`
	f.s.State.SetInputLimit(int64(len(resume) + 1)) // wsjson appends a newline.
	finishUpload := f.holdUpload(t)
	reply := f.send(t, "resp1")
	if reply.Status != 503 || reply.Error.Code != "gateway_busy" || f.creates.Load() != 1 || f.s.Load().WebSocket.Idle != 1 {
		t.Fatalf("reply=%+v creates=%d load=%+v", reply, f.creates.Load(), f.s.Load())
	}
	inputUsage(t, f.s, 2, 2, 1)
	finishUpload()
	f.connect(t)
	f.turn(t, "resp1", 1, 2, .006)
	inputUsage(t, f.s, 0, 3, 1)
}

func TestWSInputBoundary(t *testing.T) {
	t.Parallel()
	const n = 16 << 10
	f := newRetirementWSWithLimit(t, singleSlotService, n)
	create := retireCreate + strings.Repeat(" ", n-len(retireCreate))
	c := f.dial(t, "local-parity-only")
	f.send(t, c, create+" ")
	_, _, err := c.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusMessageTooBig {
		t.Fatal(err)
	}
	drainInterruptSession(t, f.ctx, f.Service)
	inputUsage(t, f.Service, 0, 0, 0)
	c = f.dial(t, "local-parity-only")
	fragment := func(data string) {
		t.Helper()
		w, err := c.Writer(f.ctx, websocket.MessageText)
		check(t, err)
		_, err = w.Write([]byte(data[:17]))
		check(t, err)
		_, err = w.Write([]byte(data[17:]))
		check(t, err)
		check(t, w.Close())
	}
	fragment(create)
	up := f.event(t, 1, "response.create", "")
	f.send(t, up, `{"type":"response.created","response":{"id":"first"}}`)
	f.expect(t, c, "response.created")
	fragment(`{"type":"response.interrupt","response_id":"first"}`)
	f.event(t, 1, "response.interrupt", "")
	inputUsage(t, f.Service, n, 1, 0)
	f.send(t, up, `{"type":"response.interrupt.failed","response_id":"first"}`)
	f.expect(t, c, "response.interrupt.failed")
	f.send(t, c, retireResume)
	waitForRefusal(t, f)
	f.send(t, up, retireDone)
	f.expect(t, c, retireDone)
	f.expect(t, c, "gateway_busy")
	drainInterruptSession(t, f.ctx, f.Service)
	f.stats(t, 1, 0, 0, 1, 1)
	f.receipt(t, "succeeded/completed/delivered", .006)
	inputUsage(t, f.Service, 0, 1, 1)
}

func TestWSInputPartial(t *testing.T) {
	t.Parallel()
	f := newRetirementWSWithLimit(t, publicationService, 64<<10)
	c := f.dial(t, "local-parity-only")
	c.CloseRead(f.ctx)
	w, err := c.Writer(f.ctx, websocket.MessageText)
	check(t, err)
	_, err = w.Write([]byte(retireCreate))
	check(t, err)
	check(t, c.Ping(f.ctx))
	inputUsage(t, f.Service, int64(len(retireCreate)), 0, 0)
	_, err = w.Write([]byte(strings.Repeat(" ", (48<<10)-len(retireCreate))))
	check(t, err)
	check(t, c.Ping(f.ctx))
	inputUsage(t, f.Service, 48<<10, 0, 0)
	b := f.dial(t, "second-local")
	f.send(t, b, retireCreate+strings.Repeat(" ", 32<<10))
	f.expect(t, b, "gateway_busy")
	inputUsage(t, f.Service, 48<<10, 0, 1)
	check(t, c.CloseNow())
	drainInterruptSession(t, f.ctx, f.Service)
	f.stats(t, 0, 0, 0, 0, 0)
	inputUsage(t, f.Service, 0, 0, 1)
}

func busyTurn(t *testing.T) (*retirementWS, *websocket.Conn, *websocket.Conn) {
	t.Helper()
	const n = 16 << 10
	f := newRetirementWSWithLimit(t, func(t *testing.T, base string) *relay.Service {
		s := singleSlotService(t, base)
		s.MaxDownstreamWS = 1
		return s
	}, n)
	c := f.dial(t, "local-parity-only")
	f.send(t, c, retireCreate+strings.Repeat(" ", n-len(retireCreate)))
	up := f.event(t, 1, "response.create", "")
	f.send(t, up, `{"type":"response.created","response":{"id":"first"}}`)
	f.expect(t, c, "response.created")
	return f, c, up
}

func unfinishedCreate(t *testing.T, f *retirementWS, c *websocket.Conn) {
	t.Helper()
	w, err := c.Writer(f.ctx, websocket.MessageText)
	check(t, err)
	_, err = w.Write([]byte(retireResume + strings.Repeat(" ", 12<<10)))
	check(t, err)
}

func waitForRefusal(t *testing.T, f *retirementWS) {
	t.Helper()
	for f.Load().Routing.RejectedInput == 0 && f.ctx.Err() == nil {
		runtime.Gosched()
	}
	check(t, f.ctx.Err())
	inputUsage(t, f.Service, 16<<10, 1, 1)
}

func TestWSBusyDisconnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		refuse func(*testing.T, *retirementWS, *websocket.Conn)
	}{
		{"complete", func(t *testing.T, f *retirementWS, c *websocket.Conn) { f.send(t, c, retireResume) }},
		{"unfinished", unfinishedCreate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c, up := busyTurn(t)
			tc.refuse(t, f, c)
			waitForRefusal(t, f)
			check(t, c.CloseNow())
			waitForDrain(t, f.Service)
			inputUsage(t, f.Service, 16<<10, 1, 1)
			second := f.dial(t, "second-local")
			check(t, second.CloseNow())
			f.send(t, up, retireDone)
			drainInterruptSession(t, f.ctx, f.Service)
			f.stats(t, 0, 0, 1, 1, 1)
			f.receipt(t, "cancelled/completed/disconnected", 0)
			inputUsage(t, f.Service, 0, 1, 1)
			if l := f.Load(); l.DrainStops["completed"] != 1 || l.Ledger.Committed != 1 {
				t.Fatal(l)
			}
		})
	}
}

func TestWSBusyUnfinishedDelivery(t *testing.T) {
	t.Parallel()
	f, c, up := busyTurn(t)
	unfinishedCreate(t, f, c)
	waitForRefusal(t, f)
	f.send(t, up, retireDone)
	f.expect(t, c, retireDone)
	f.expect(t, c, "gateway_busy")
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	defer cancel()
	_, _, err := c.Read(ctx)
	check(t, ctx.Err())
	if err == nil {
		t.Fatal("expected close without FIN")
	}
	drainInterruptSession(t, f.ctx, f.Service)
	f.stats(t, 1, 0, 0, 1, 1)
	f.receipt(t, "succeeded/completed/delivered", .006)
	inputUsage(t, f.Service, 0, 1, 1)
}

func TestWSBusyInterruptBeforeACK(t *testing.T) {
	t.Parallel()
	f, c, up := busyTurn(t)
	f.send(t, c, retireResume+strings.Repeat(" ", 12<<10))
	f.send(t, c, `{"type":"response.interrupt","response_id":"first"}`)
	f.event(t, 1, "response.interrupt", "")
	inputUsage(t, f.Service, 16<<10, 1, 1)
	f.send(t, up, retireDone)
	f.expect(t, c, retireDone)
	const ack = `{"type":"response.interrupt.failed","response_id":"first"}`
	f.send(t, up, ack)
	f.expect(t, c, ack)
	f.expect(t, c, "gateway_busy")
	drainInterruptSession(t, f.ctx, f.Service)
	f.stats(t, 1, 0, 0, 1, 1)
	f.receipt(t, "succeeded/completed/delivered", .006)
	inputUsage(t, f.Service, 0, 1, 1)
}

func TestWSInputShutdownBeforeACK(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, singleSlotService)
	c, up := f.interrupt(t)
	f.send(t, up, retireDone)
	f.expect(t, c, retireDone)
	c.CloseRead(f.ctx)
	f.send(t, c, retireResume)
	check(t, c.Ping(f.ctx))
	inputUsage(t, f.Service, int64(len(retireResume)), 1, 0)
	f.send(t, c, retireCreate)
	want := int64(len(retireResume) + len(retireCreate))
	for f.Load().Routing.InputBytes != want && f.ctx.Err() == nil {
		runtime.Gosched()
	}
	check(t, f.ctx.Err())
	inputUsage(t, f.Service, want, 1, 0)
	f.Close()
	inputUsage(t, f.Service, 0, 1, 0)
	f.receipt(t, "succeeded/completed/delivered", .006)
}

func newRetirementWSWithLimit(t *testing.T, service func(*testing.T, string) *relay.Service, limit int64) *retirementWS {
	t.Helper()
	return startRetirementWS(t, service, func(s *relay.Service) {
		s.Runtime.Current().Settings.Limits.WS = limit
		s.Runtime.State().SetInputLimit(limit)
	})
}
