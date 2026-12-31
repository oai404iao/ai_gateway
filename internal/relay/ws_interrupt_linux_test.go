package relay_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/relay"
)

func interruptTurn(t *testing.T, timeout time.Duration) (context.Context, *relay.Service, *websocket.Conn, *websocket.Conn) {
	t.Helper()
	const interrupt = `{"type":"response.interrupt","response_id":"resp"}`
	upstream := make(chan *websocket.Conn, 1)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		upstream <- c
	}))
	t.Cleanup(mock.Close)
	s, endpoint := codexRelay(t, t.Context(), mock.URL)
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	t.Cleanup(cancel)
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	t.Cleanup(func() { c.CloseNow() })
	check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	var up *websocket.Conn
	select {
	case up = <-upstream:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	t.Cleanup(func() { up.CloseNow() })
	_, _, err = up.Read(ctx)
	check(t, err)
	check(t, up.Write(ctx, websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp"}}`)))
	_, msg, err := c.Read(ctx)
	check(t, err)
	if !strings.Contains(string(msg), "response.created") {
		t.Fatal(string(msg))
	}
	check(t, c.Write(ctx, websocket.MessageText, []byte(interrupt)))
	_, msg, err = up.Read(ctx)
	check(t, err)
	if string(msg) != interrupt {
		t.Fatal(string(msg))
	}
	return ctx, s, c, up
}

const turnCompleted = `{"type":"response.completed","response":{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}}`
const turnInterrupted = `{"type":"response.incomplete","response":{"id":"resp","incomplete_details":{"reason":"interrupted"},"usage":{"input_tokens":4,"output_tokens":1}}}`

func deliverInterruptFrame(t *testing.T, ctx context.Context, up, c *websocket.Conn, frame string) {
	t.Helper()
	check(t, up.Write(ctx, websocket.MessageText, []byte(frame)))
	_, msg, err := c.Read(ctx)
	check(t, err)
	if string(msg) != frame {
		t.Fatalf("want %s, got %s", frame, msg)
	}
}

func TestWSInterruptOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ack, terminal, want string
		idle                      int
	}{
		{"interrupted", "accepted", turnInterrupted, "succeeded interrupted delivered final 4/1 0.006 0.006 9.994", 1},
		{"interrupted", "failed", turnInterrupted, "failed failed delivered final 4/1 0.006 0 10", 0},
		{"completed", "accepted", turnCompleted, "succeeded completed delivered final 4/1 0.006 0.006 9.994", 0},
		{"completed", "failed", turnCompleted, "succeeded completed delivered final 4/1 0.006 0.006 9.994", 1},
	} {
		ack := `{"type":"response.interrupt.` + tc.ack + `","response_id":"resp"}`
		for _, order := range []struct{ name, first, second string }{
			{"ack_first", ack, tc.terminal}, {"terminal_first", tc.terminal, ack},
		} {
			t.Run(tc.name+"/"+tc.ack+"/"+order.name, func(t *testing.T) {
				ctx, s, c, up := interruptTurn(t, 6*time.Second)
				deliverInterruptFrame(t, ctx, up, c, order.first)
				deliverInterruptFrame(t, ctx, up, c, order.second)
				check(t, c.Close(websocket.StatusNormalClosure, ""))
				checkInterruptReceipt(t, ctx, s, tc.want, tc.idle)
			})
		}
	}
}

func TestWSCompletedDisconnectDuringAck(t *testing.T) {
	t.Parallel()
	ctx, s, c, up := interruptTurn(t, 5*time.Second)
	deliverInterruptFrame(t, ctx, up, c, turnCompleted)
	c.CloseNow()
	checkInterruptReceipt(t, ctx, s, "succeeded completed delivered final 4/1 0.006 0.006 9.994", 0)
}

func TestWSInterruptedDisconnectDuringAck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ ack, want string }{{"accepted", "interrupted"}, {"failed", "failed"}} {
		t.Run(tc.ack, func(t *testing.T) {
			ctx, s, c, up := interruptTurn(t, 8*time.Second)
			deliverInterruptFrame(t, ctx, up, c, turnInterrupted)
			check(t, c.Close(websocket.StatusNormalClosure, ""))
			check(t, up.Write(ctx, websocket.MessageText, []byte(`{"type":"response.interrupt.`+tc.ack+`","response_id":"resp"}`)))
			checkInterruptReceipt(t, ctx, s, "cancelled "+tc.want+" disconnected final 4/1 0.006 0 10", 0)
		})
	}
}

func drainInterruptSession(t *testing.T, ctx context.Context, s *relay.Service) {
	t.Helper()
	for ctx.Err() == nil {
		l := s.Load()
		if l.WebSocket.Sessions == 0 && l.WebSocket.Leased == 0 && l.Routing.InFlight == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	check(t, ctx.Err())
	check(t, s.Drain(ctx))
}

func checkInterruptReceipt(t *testing.T, ctx context.Context, s *relay.Service, want string, idle int) {
	t.Helper()
	drainInterruptSession(t, ctx, s)
	var got string
	check(t, s.DB.QueryRow(`SELECT l.outcome||' '||l.upstream_outcome||' '||l.delivery_outcome||' '||
		l.usage_state||' '||l.input_tokens||'/'||l.output_tokens||' '||
		l.calculated_amount||' '||r.cost_amount||' '||u.balance_amount
		FROM request_logs l JOIN request_settlements r ON r.request_id=l.id JOIN users u ON u.id=l.user_id`).Scan(&got))
	load := s.Load()
	if got != want || load.Ledger.Committed != 1 || load.Ledger.Settled != 1 || load.WebSocket.Discarded != uint64(1-idle) || load.WebSocket.Idle != idle || load.WebSocket.Leased != 0 {
		t.Fatalf("%s %+v", got, load)
	}
}

func TestWSContinuationBeforeAck(t *testing.T) {
	t.Parallel()
	ctx, s, c, up := interruptTurn(t, 6*time.Second)
	deliverInterruptFrame(t, ctx, up, c, turnCompleted)
	check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model","previous_response_id":"resp"}`)))
	// readPeer cannot answer this ping until relay takes the queued create.
	first := make(chan string, 1)
	go func() { _, b, _ := c.Read(ctx); first <- string(b) }()
	check(t, c.Ping(ctx))
	check(t, s.Drain(ctx))
	var cost string
	check(t, s.DB.QueryRow(`SELECT cost_amount FROM request_settlements`).Scan(&cost))
	if l := s.Load(); l.Routing.InFlight != 0 || l.Ledger.Committed != 1 || l.Ledger.Settled != 1 || cost != "0.006" {
		t.Fatalf("before ACK: %+v cost=%s", l, cost)
	}
	const rejected = `{"type":"response.interrupt.failed","response_id":"resp"}`
	check(t, up.Write(ctx, websocket.MessageText, []byte(rejected)))
	if b := <-first; b != rejected {
		t.Fatal(b)
	}
	_, msg, err := up.Read(ctx)
	check(t, err)
	if !strings.Contains(string(msg), `"previous_response_id":"resp"`) {
		t.Fatal(string(msg))
	}
	second := strings.Replace(turnCompleted, `"resp"`, `"resp2"`, 1)
	deliverInterruptFrame(t, ctx, up, c, second)
	check(t, c.Close(websocket.StatusNormalClosure, ""))
	drainInterruptSession(t, ctx, s)
	if l := s.Load(); l.Ledger.Committed != 2 || l.Ledger.Settled != 2 || l.WebSocket.Hits != 1 {
		t.Fatal(l)
	}
}
