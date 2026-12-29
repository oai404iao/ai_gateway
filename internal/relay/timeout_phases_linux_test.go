package relay_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeaderWaitAfterConnect(t *testing.T) {
	t.Parallel()
	for _, dial := range []time.Duration{0, 500 * time.Millisecond} {
		t.Run(dial.String(), func(t *testing.T) {
			t.Parallel()
			var received atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if n, err := io.Copy(io.Discard, r.Body); err != nil || n == 0 {
					t.Errorf("incomplete request: bytes=%d err=%v", n, err)
					return
				}
				received.Add(1)
				select {
				case <-r.Context().Done():
					return
				case <-time.After(750 * time.Millisecond):
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, finalSSE)
			}))
			defer up.Close()
			s := publicationService(t, up.URL)
			defer s.Close()
			publishChange(t, s, `UPDATE upstream_accesses SET connect_timeout_ms=800,response_header_timeout_ms=1000,updated_at=ag_now()`)
			var dialed atomic.Bool
			ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
				ConnectStart: func(_, _ string) {
					time.Sleep(dial)
					dialed.Store(true)
				},
			})
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, streamRequest(ctx))
			check(t, s.Drain(t.Context()))
			if !dialed.Load() {
				t.Fatal("did not exercise the controlled dial")
			}
			t.Logf("dial delay=%s complete requests=%d header delay=750ms status=%d", dial, received.Load(), w.Code)
			if w.Code != 200 || w.Body.String() != finalSSE || received.Load() != 1 {
				t.Fatalf("expected one complete response, got %d %s", w.Code, w.Body)
			}
		})
	}
}
