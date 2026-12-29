package ws

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type heldReader struct {
	transport.Conn
	closing, release chan struct{}
}

func (r heldReader) Dial(context.Context, string, http.Header) (transport.Conn, *http.Response, error) {
	return r, &http.Response{}, nil
}
func (r heldReader) Reader(ctx context.Context) (websocket.MessageType, io.Reader, error) {
	<-ctx.Done()
	close(r.closing)
	<-r.release
	return 0, nil, ctx.Err()
}
func (heldReader) CloseNow() error    { return nil }
func (heldReader) SetReadLimit(int64) {}

func TestHandoffPrecedesAdmissionAndDenialPreservesExpiry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		h := New(Config{MaxIdle: 1, IdleTimeout: time.Second,
			Authenticate: func(*http.Request, bool) (string, error) { return "key", nil },
			Admit: func(*http.Request, string, []byte) (Prepare, error) {
				attempts++
				if attempts == 2 {
					return nil, GatewayBusy()
				}
				if attempts == 3 {
					return func(Route) (Attempt, error) {
						return Attempt{}, &Error{Status: 409, Code: "session_route_busy", PreserveContinuation: true}
					}, nil
				}
				return nil, &Error{Status: 429, Code: "concurrent_limit_exceeded"}
			},
		})
		defer h.Close()
		reader := heldReader{closing: make(chan struct{}), release: make(chan struct{})}
		close(reader.release)
		u, err := h.dial(t.Context(), Attempt{Dialer: reader}, poolKey{})
		if err != nil {
			t.Fatal(err)
		}
		h.claim(u, "first")
		resume := func() {
			s := session{Handler: h, ctx: t.Context(), key: "key", req: httptest.NewRequest("GET", "/v1/responses", nil), client: &peer{conn: failedClient{}}}
			s.handle(frame{data: []byte(`{"type":"response.create","model":"m","previous_response_id":"first"}`)})
		}
		go resume()
		synctest.Wait()
		if attempts != 0 {
			t.Fatal("admitted before handoff")
		}
		h.release(u)
		synctest.Wait()
		time.Sleep(time.Second / 2)
		resume()
		if v := h.Stats(); attempts != 2 || v.Idle != 1 || v.Hits != 0 || v.Discarded != 0 {
			t.Fatalf("attempts=%d pool=%+v", attempts, v)
		}
		resume()
		if v := h.Stats(); v.Idle != 1 || v.Leased != 0 || h.waitHandoff(t.Context(), u.key.owner, "first") == nil {
			t.Fatalf("lost claim on local refusal: %+v", v)
		}
		time.Sleep(time.Second / 2)
		synctest.Wait()
		if v := h.Stats(); v.Idle != 0 || v.Discarded != 1 {
			t.Fatalf("denial extended the idle deadline: %+v", v)
		}
	})
}

func TestRetirementDrainsOutsideLocks(t *testing.T) {
	t.Parallel()
	db := testutil.SQLite(t)
	h := New(Config{MaxIdle: 1})
	defer h.Close()
	var rt routing.Runtime
	rt.SetPublished(h.Reconcile)
	reader := heldReader{closing: make(chan struct{}), release: make(chan struct{})}
	u, err := h.dial(t.Context(), Attempt{Dialer: reader}, poolKey{})
	if err != nil {
		t.Fatal(err)
	}
	h.release(u)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Reload(ctx, db, true) }()
	select {
	case <-reader.closing:
	case err := <-done:
		close(reader.release)
		t.Fatalf("did not wait for retired reader: %v", err)
	case <-ctx.Done():
		close(reader.release)
		t.Fatal(ctx.Err())
	}
	checked := make(chan bool, 1)
	go func() {
		v := h.Stats()
		ok, retry := rt.Confirm(rt.View())
		rt.SetReconciler(func(*routing.Snapshot) {})
		checked <- ok && !retry && v.Idle == 0 && v.Leased == 0 && v.Discarded == 1
	}()
	select {
	case ok := <-checked:
		if !ok {
			t.Error("permit or pool not ready while draining")
		}
	case <-ctx.Done():
		t.Error("cleanup blocked pool or publication")
	}
	close(reader.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRetirementTimerAndPublication(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := New(Config{MaxIdle: 1, IdleTimeout: time.Second})
		defer h.Close()
		reader := heldReader{closing: make(chan struct{}), release: make(chan struct{})}
		close(reader.release)
		u, err := h.dial(t.Context(), Attempt{Dialer: reader}, poolKey{})
		if err != nil {
			t.Fatal(err)
		}
		h.claim(u, "first")
		h.release(u)
		time.Sleep(time.Second / 2)
		if h.resume(h.waitHandoff(t.Context(), u.key.owner, "first")) != u {
			t.Fatal("lost live claim")
		}
		time.Sleep(time.Second)
		if v := h.Stats(); v.Leased != 1 || v.Discarded != 0 {
			t.Fatal(v)
		}
		h.claim(u, "second")
		h.release(u)
		time.AfterFunc(time.Second, func() {
			if closeOld := h.Reconcile(&routing.Snapshot{Generation: 1}); closeOld != nil {
				closeOld()
			}
		})
		time.Sleep(time.Second)
		synctest.Wait()
		if v := h.Stats(); v.Leased != 0 || v.Idle != 0 || v.Discarded != 1 {
			t.Fatal(v)
		}
		select {
		case <-reader.closing:
		default:
			t.Fatal("reader still live")
		}
	})
}

func TestFullPoolKeepsLiveClaimBeforeExpiryCallback(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := New(Config{MaxIdle: 2, MaxAge: 2 * time.Second})
		defer h.Close()
		dial := func(id string) *upstream {
			reader := heldReader{closing: make(chan struct{}), release: make(chan struct{})}
			close(reader.release)
			u, err := h.dial(t.Context(), Attempt{Dialer: reader}, poolKey{owner: fingerprint(id)})
			if err != nil {
				t.Fatal(err)
			}
			return u
		}
		b := dial("B")
		time.Sleep(time.Second)
		a, c := dial("A"), dial("C")
		h.claim(a, "first")
		h.release(a)
		h.release(b)
		// Delay only the callback, not B's maximum age.
		b.timer.Reset(1500 * time.Millisecond)
		time.Sleep(time.Second)
		h.release(c)
		select {
		case <-b.frames:
		default:
			t.Error("expired B still open after C returned")
		}
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if v := h.Stats(); v.Idle != 2 || v.Leased != 0 || v.Discarded != 1 {
			t.Errorf("after expiry callback: %+v", v)
		}
		if h.resume(h.waitHandoff(t.Context(), a.key.owner, "first")) != a {
			t.Fatal("C displaced live A instead of expired B")
		}
		h.discard(a)
	})
}
