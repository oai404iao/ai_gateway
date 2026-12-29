package ws

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestRetirementWakesHandoff(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"revoked", "limits", "collision", "age"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := New(Config{MaxIdle: 2})
				defer h.Close()
				u := &upstream{expires: time.Now().Add(time.Second)}
				h.claim(u, "pending")
				done := make(chan *upstream, 1)
				go func() { done <- h.resume(h.waitHandoff(t.Context(), u.key.owner, "pending")) }()
				synctest.Wait()
				if len(done) != 0 {
					t.Fatal("did not wait for handoff")
				}
				switch reason {
				case "revoked":
					h.Reconcile(&routing.Snapshot{Generation: 1})
				case "limits":
					var s routing.Snapshot
					s.Settings.WS.Idle, s.Settings.WS.TTL, s.Settings.WS.Age, s.Settings.Limits.WS = 1, 60, 3600, 1024
					h.Reconcile(&s)
				case "collision":
					h.claim(&upstream{expires: u.expires}, "pending")
				case "age":
					time.Sleep(time.Second)
				}
				synctest.Wait()
				select {
				case got := <-done:
					if got != nil {
						t.Fatal("invalid handoff resumed")
					}
				default:
					t.Fatal("still waiting for invalid handoff")
				}
			})
		})
	}
}
