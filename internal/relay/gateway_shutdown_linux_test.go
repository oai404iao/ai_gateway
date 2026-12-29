package relay_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/relay"
)

func TestShutdownAfterPermit(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, createdSSE+finalSSE)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	h := s.Handler()
	defer s.Close()
	var connects atomic.Int32
	trace := &httptrace.ClientTrace{ConnectStart: func(network, _ string) {
		connects.Add(1)
		s.BeginDrain()
		if calls.Load() != 0 {
			t.Errorf("upstream called before %s connect", network)
		}
	}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, streamRequest(httptrace.WithClientTrace(t.Context(), trace)))
	check(t, s.Drain(t.Context()))
	var paid int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_settlements WHERE CAST(cost_amount AS NUMERIC)=0.006`).Scan(&paid))
	if connects.Load() != 1 || calls.Load() != 1 || w.Code != 200 || w.Body.String() != createdSSE+finalSSE || paid != 1 {
		t.Fatal(connects.Load(), calls.Load(), w.Code, w.Body, paid)
	}
}

func TestShutdownBeforeDispatch(t *testing.T) {
	t.Parallel()
	s := editService(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected dispatch") }))
	b := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
	s.ProxyLog = slog.New(b)
	h := s.Handler()
	w := httptest.NewRecorder()
	req := editRequest(t, 2<<20)
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	select {
	case <-b.admitted:
	case <-done:
		t.Fatal(w.Code, w.Body)
	}
	active := s.ImageSpool.Stats(s.ImageDir).Active
	s.BeginDrain()
	close(b.resume)
	<-done
	check(t, s.Drain(t.Context()))
	var facts, intents, receipts int
	check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_metering_facts WHERE upstream_outcome='not_started' AND delivery_outcome='delivered'),(SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_settlements WHERE CAST(cost_amount AS REAL)=0)`).Scan(&facts, &intents, &receipts))
	spool, l := s.ImageSpool.Stats(s.ImageDir), s.Load().Routing
	t.Logf("SQL not_started=%d intents=%d free receipts=%d RPM=%d spool=%+v", facts, intents, receipts, l.Requests, spool)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "server_shutting_down") || active != 1 || spool.Active != 0 || spool.Bytes != 0 || l.Requests != 1 || l.InFlight != 0 || l.Cooling != 0 || l.HalfOpen != 0 || facts != 1 || intents != 0 || receipts != 1 {
		t.Fatal(w.Code, w.Body, l)
	}
	for _, path := range []string{"/v1/responses", "/v1/models"} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != 503 || !strings.Contains(r.Body.String(), "server_shutting_down") {
			t.Fatal(r.Code, r.Body)
		}
	}
	health := httptest.NewRecorder()
	h.ServeHTTP(health, httptest.NewRequest("GET", "/health", nil))
	if health.Code != 204 || postPermit(h).Code != 503 || s.Load().Routing.Requests != 1 {
		t.Fatal(health.Code, s.Load())
	}
}

func TestShutdownUploadHTTP2(t *testing.T) {
	t.Parallel()
	earlyHTTP2(t, func(t *testing.T, url string) *relay.Service {
		s := publicationService(t, url)
		state := s.Runtime.State()
		go func() {
			for t.Context().Err() == nil {
				if state.Stats(s.Runtime.Current()).InFlight == 2 {
					s.BeginDrain()
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		return s
	}, "503", "server_shutting_down")
}

func TestShutdownWhileWaitingAck(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, publicationService)
	a, b := f.dial(t, "local-parity-only"), f.dial(t, "second-local")
	f.turn(t, a, 1, retireCreate, "", retireDone)
	f.stats(t, 1, 0, 0, 1, 1)
	f.send(t, b, retireCreate)
	up := f.event(t, 2, "response.create", "")
	f.send(t, up, `{"type":"response.created","response":{"id":"first"}}`)
	f.expect(t, b, "response.created")
	f.BeginDrain()
	f.event(t, 1, "closed", "")
	f.send(t, b, retireCreate)
	f.expect(t, b, "server_shutting_down")
	f.send(t, b, `{"type":"response.interrupt","response_id":"first"}`)
	f.event(t, 2, "response.interrupt", "")
	f.send(t, up, retireDone)
	f.expect(t, b, "response.completed")
	f.ForceClose()
	f.Wait()
	f.event(t, 2, "closed", "")
	f.stats(t, 0, 0, 2, 2, 2)
	var n int
	check(t, f.DB.QueryRow(`SELECT count(*) FROM request_settlements r JOIN request_metering_facts f ON r.request_id=f.id WHERE f.outcome='succeeded' AND f.delivery_outcome='delivered' AND CAST(r.cost_amount AS NUMERIC)=0.006`).Scan(&n))
	l := f.Load().Routing
	if n != 2 || l.Requests != 2 || l.InputBytes != 0 || l.InFlight != 0 || l.Cooling != 0 {
		t.Fatal(n, l)
	}
}
