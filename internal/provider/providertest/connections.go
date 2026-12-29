package providertest

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

type Connections struct {
	*httptest.Server
	mu     sync.Mutex
	ids    []int
	closed map[net.Conn]chan struct{}
}

type connectionID struct{}

func TrackConnections(t *testing.T, handle http.HandlerFunc) *Connections {
	s := &Connections{closed: make(map[net.Conn]chan struct{})}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.ids = append(s.ids, r.Context().Value(connectionID{}).(int))
		s.mu.Unlock()
		handle(w, r)
	}))
	s.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closed[c] = make(chan struct{})
		return context.WithValue(ctx, connectionID{}, len(s.closed))
	}
	s.Config.ConnState = func(c net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			s.mu.Lock()
			close(s.closed[c])
			s.mu.Unlock()
		}
	}
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func (s *Connections) Check(t *testing.T, want ...int) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Logf("upstream TCP IDs: %v", s.ids)
	if !slices.Equal(s.ids, want) {
		t.Fatalf("want TCP IDs %v", want)
	}
}

func (s *Connections) CheckReturned(t *testing.T, socket string) {
	t.Helper()
	timeout := 3 * time.Second
	if socket != "" {
		if os.Getenv("GATEWAY_TEST_TRANSPORT_TTL") != "1" {
			return
		}
		timeout = 105 * time.Second
	}
	s.mu.Lock()
	var conns []chan struct{}
	for _, closed := range s.closed {
		conns = append(conns, closed)
	}
	s.mu.Unlock()
	deadline := time.After(timeout)
	for _, closed := range conns {
		select {
		case <-closed:
		case <-deadline:
			t.Fatal("upstream connection still open")
		}
	}
	t.Logf("upstream closed %d connections", len(conns))
}
