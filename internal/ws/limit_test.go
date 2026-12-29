package ws_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestAdvertisedHandshakeLimit(t *testing.T) {
	t.Parallel()
	f := start(t, 1, nil)
	for _, limit := range []int64{16 << 20, 1 << 20} {
		if limit != 16<<20 {
			var s routing.Snapshot
			s.Settings.WS.Idle, s.Settings.WS.TTL, s.Settings.WS.Age, s.Settings.Limits.WS = 1, 60, 3600, limit
			if cleanup := f.handler.Reconcile(&s); cleanup != nil {
				cleanup()
			}
		}
		c, res, err := websocket.Dial(f.ctx, f.addr, &websocket.DialOptions{HTTPHeader: http.Header{"X-Key": {"k"}}})
		if err != nil {
			t.Fatal(err)
		}
		c.CloseNow()
		if got := res.Header.Get("x-codex-websocket-max-message-bytes"); got != fmt.Sprint(limit) {
			t.Errorf("got %q on upgrade, want %d", got, limit)
		}
	}
}
