package ws_test

import (
	"context"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestPoolLoad(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	f := start(t, 1, func(ctx context.Context, c *websocket.Conn, msg string) {
		c.Write(ctx, websocket.MessageText, []byte(created))
		select {
		case <-release:
			reply(ctx, c, msg)
		case <-ctx.Done():
		}
	})
	c := f.connect(t, "owner")
	f.send(t, c, create)
	f.expect(t, c, "response.created")
	if v := f.handler.Stats(); v.Sessions != 1 || v.Idle != 0 || v.Leased != 1 || v.Misses != 1 || v.Hits != 0 {
		t.Fatal(v)
	}
	close(release)
	f.expect(t, c, "response.completed")
	f.finish(t, "delivered", "completed")
	f.send(t, c, next)
	f.expect(t, c, "response.created")
	f.expect(t, c, "response.completed")
	f.finish(t, "delivered", "completed")
	for f.handler.Stats().Leased != 0 && f.ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	if v := f.handler.Stats(); v.Leased != 0 || v.Idle != 1 || v.Hits != 1 || v.Misses != 1 || v.Capacity != 1 {
		t.Fatal(v)
	}
	var s routing.Snapshot
	s.Settings.WS.Idle, s.Settings.WS.TTL, s.Settings.WS.Age, s.Settings.Limits.WS = 2, 60, 600, 1<<20
	if cleanup := f.handler.Reconcile(&s); cleanup != nil {
		cleanup()
	}
	if v := f.handler.Stats(); v.Idle != 0 || v.Capacity != 2 || v.Discarded != 1 {
		t.Fatal(v)
	}
	f.handler.Close()
	if v := f.handler.Stats(); v.Idle != 0 || v.Discarded != 1 {
		t.Fatal(v)
	}
}
