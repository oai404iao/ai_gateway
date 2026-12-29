package transport

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestPoolStatsExcludePeerClosedIdle(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	tr := New(Options{})
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL, nil)
	res, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if idle, leased := tr.PoolStats(); idle != 1 || leased != 0 {
		t.Fatalf("warm: idle=%d leased=%d", idle, leased)
	}
	closed := make(chan struct{})
	notify := sync.OnceFunc(func() { close(closed) })
	tr.pool.mu.Lock()
	for conn := range tr.pool.entries {
		conn.SetStateHook(func(c *http.ClientConn) {
			if c.Err() != nil {
				notify()
			}
		})
	}
	tr.pool.mu.Unlock()
	srv.CloseClientConnections()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("client did not observe peer closure")
	}
	if idle, leased := tr.PoolStats(); idle != 0 || leased != 0 {
		t.Fatalf("after peer close: idle=%d leased=%d", idle, leased)
	}
}

func TestRetireDuringDial(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	closed := make(chan struct{}, 2)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "done") }))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.Start()
	defer srv.Close()
	tr := New(Options{})
	defer tr.CloseIdleConnections()
	start, resume := make(chan struct{}), make(chan struct{})
	dial := tr.native.DialContext
	tr.native.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		close(start)
		select {
		case <-resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx, network, address)
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	result := make(chan error, 1)
	go func() {
		res, err := tr.RoundTrip(req)
		if err == nil {
			b, e := io.ReadAll(res.Body)
			res.Body.Close()
			res.Body.Close()
			if string(b) != "done" {
				t.Error("truncated response")
			}
			err = e
		}
		result <- err
	}()
	<-start
	tr.Retire()()
	close(resume)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("connection returned idle after retirement during dial")
	}
}

func TestRetireHTTP2(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	finish := make(chan struct{})
	closed := make(chan struct{}, 2)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Peer", r.RemoteAddr)
		w.(http.Flusher).Flush()
		if r.URL.Path == "/two" {
			select {
			case <-finish:
			case <-ctx.Done():
				return
			}
		}
		io.WriteString(w, r.URL.Path)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer cancel()
	tr := New(Options{})
	defer tr.CloseIdleConnections()
	tr.native.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	request := func(path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
		res, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	read := func(res *http.Response, path string) {
		t.Helper()
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || string(b) != path || res.ProtoMajor != 2 {
			t.Fatalf("%s: %q %v", res.Proto, b, err)
		}
	}
	first, second := request("/one"), request("/two")
	if first.Header.Get("Peer") != second.Header.Get("Peer") {
		t.Fatal("not multiplexed")
	}
	tr.Retire()()
	tr.Retire()()
	read(first, "/one")
	select {
	case <-closed:
		t.Fatal("closed before final stream")
	default:
	}
	close(finish)
	read(second, "/two")
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("last stream leaked")
	}
	read(request("/late"), "/late")
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("late request revived retired pool")
	}
}
