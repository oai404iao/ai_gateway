package relay_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

const sessionSuccess = `{"id":"ok","usage":{"input_tokens":4,"output_tokens":1}}`
const sessionRejection = `{"error":{"code":"busy","message":"first refusal"}}`

func sessionCall(id, ua string) *http.Request {
	r := inputRequest(strings.NewReader(`{"model":"client-model"}`))
	r.Header.Set("Session-Id", id)
	r.Header.Set("User-Agent", ua)
	return r
}

func sessionAsync(h http.Handler, r *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- inputPost(h, r) }()
	return done
}

func assertActive(t *testing.T, s *relay.Service, entries, refs int) {
	t.Helper()
	n, m := s.ActiveSessionCounts()
	if n != entries || m != refs {
		t.Fatalf("session entries=%d refs=%d, want %d/%d", n, m, entries, refs)
	}
}

func checkSessionReply(t *testing.T, w *httptest.ResponseRecorder, status int, fragment string) {
	t.Helper()
	if w.Code != status || !strings.Contains(w.Body.String(), fragment) {
		t.Fatalf("status=%d body=%s, want %d %s", w.Code, w.Body, status, fragment)
	}
}

func checkChannelRow(t *testing.T, s *relay.Service, name string, revision int, locked bool) {
	t.Helper()
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM session_channel_bindings b JOIN upstream_channels c ON c.id=b.channel_id WHERE c.name=$1 AND b.revision=$2 AND b.locked=$3`, name, revision, locked).Scan(&n))
	if n != 1 {
		t.Fatalf("channel=%s revision=%d locked=%t rows=%d", name, revision, locked, n)
	}
}

func sessionPaths(t *testing.T, s *relay.Service) {
	t.Helper()
	retryBackup(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET allowed_clients='["codex"]',updated_at=ag_now() WHERE name='parity';
 UPDATE model_capability_candidates SET upstream_model='alternative' WHERE capability_id=(SELECT id FROM upstream_channels WHERE name='1')`)
}

func readSessionModel(t *testing.T, r *http.Request) string {
	t.Helper()
	var payload struct{ Model string }
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		t.Error(err)
	}
	return payload.Model
}

func TestSessionConcurrentChannels(t *testing.T) {
	t.Parallel()
	var primary, other atomic.Int32
	started := make(chan struct{}, 2)
	proceed := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch readSessionModel(t, r) {
		case "upstream-alias":
			primary.Add(1)
			started <- struct{}{}
			select {
			case <-proceed:
			case <-r.Context().Done():
				return
			}
		case "alternative":
			other.Add(1)
		default:
			t.Error("unknown path")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, sessionSuccess)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	defer close(proceed)
	sessionPaths(t, s)
	b := &pauseOnce{admissionBarrier: admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}}
	resume := sync.OnceFunc(func() { close(b.resume) })
	defer resume()
	s.ProxyLog = slog.New(b)
	h := s.Handler()
	first := sessionAsync(h, sessionCall("same", "codex_cli_rs/1"))
	select {
	case <-b.admitted:
	case w := <-first:
		t.Fatal(w.Code, w.Body)
	}
	switchChannel := func(id string) *httptest.ResponseRecorder { return inputPost(h, sessionCall(id, "pi/1")) }
	checkSessionReply(t, switchChannel("same"), 409, "session_route_busy")
	assertActive(t, s, 1, 1)
	resume()
	select {
	case <-started:
	case w := <-first:
		t.Fatal(w.Code, w.Body)
	}
	second := sessionAsync(h, sessionCall("same", "codex_cli_rs/1"))
	select {
	case <-started:
	case w := <-second:
		t.Fatal(w.Code, w.Body)
	}
	assertActive(t, s, 1, 2)
	checkSessionReply(t, switchChannel("different"), 200, sessionSuccess)
	checkSessionReply(t, switchChannel("same"), 409, "session_route_busy")
	proceed <- struct{}{}
	var remaining <-chan *httptest.ResponseRecorder
	select {
	case w := <-first:
		checkSessionReply(t, w, 200, sessionSuccess)
		remaining = second
	case w := <-second:
		checkSessionReply(t, w, 200, sessionSuccess)
		remaining = first
	}
	assertActive(t, s, 1, 1)
	checkSessionReply(t, switchChannel("same"), 409, "session_route_busy")
	checkChannelRow(t, s, "parity", 2, false)
	proceed <- struct{}{}
	checkSessionReply(t, <-remaining, 200, sessionSuccess)
	checkSessionReply(t, switchChannel("same"), 200, sessionSuccess)
	checkChannelRow(t, s, "1", 3, false)
	checkChannelRow(t, s, "1", 1, false)
	assertActive(t, s, 0, 0)
	check(t, s.Drain(t.Context()))
	t.Logf("primary=%d alternative=%d final revisions=3/1 active=0", primary.Load(), other.Load())
	if primary.Load() != 2 || other.Load() != 2 {
		t.Fatal("cross-channel request escaped")
	}
}

func TestSessionCancelPreparation(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now()`)
	b := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
	s.ProxyLog = slog.New(b)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := sessionAsync(s.Handler(), sessionCall("cancel", "omp/1").WithContext(ctx))
	select {
	case <-b.admitted:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	}
	cancel()
	close(b.resume)
	<-done
	check(t, s.Drain(t.Context()))
	assertActive(t, s, 0, 0)
	var pending, bindings, receipts int
	check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_intents),(SELECT count(*) FROM session_channel_bindings),count(*) FROM request_settlements s JOIN request_metering_facts m ON m.id=s.request_id WHERE upstream_outcome='not_started'`).Scan(&pending, &bindings, &receipts))
	if pending != 0 || receipts != 1 || bindings != 0 || calls.Load() != 0 {
		t.Fatal(pending, bindings, receipts, calls.Load())
	}
}

func TestSessionDrain(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, createdSSE)
		w.(http.Flusher).Flush()
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, finalSSE)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	defer release()
	sessionPaths(t, s)
	h := s.Handler()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := cancellingWriter{httptest.NewRecorder(), cancel, true}
	req := streamRequest(ctx)
	req.Header.Set("User-Agent", "codex_cli_rs/1")
	req.Header.Set("Session-Id", "drain")
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	until, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	for s.Load().Draining == 0 && until.Err() == nil {
		runtime.Gosched()
	}
	check(t, until.Err())
	assertActive(t, s, 1, 1)
	checkSessionReply(t, inputPost(h, sessionCall("drain", "pi/1")), 409, "session_route_busy")
	release()
	<-done
	assertActive(t, s, 0, 0)
	checkChannelRow(t, s, "parity", 1, false)
	check(t, s.Drain(t.Context()))
	if calls.Load() != 1 || s.Load().DrainStops["completed"] != 1 {
		t.Fatal(calls.Load(), s.Load())
	}
}

func TestSessionCoolingAndPrevious(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, sessionSuccess)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	h := s.Handler()
	sessionPaths(t, s)
	call := func(id string) *httptest.ResponseRecorder { return inputPost(h, sessionCall(id, "codex_cli_rs/1")) }
	checkSessionReply(t, call("ordinary"), 200, sessionSuccess)
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now() WHERE name='parity'`)
	checkSessionReply(t, call("locked"), 200, sessionSuccess)
	snap := s.Runtime.Current()
	cfg := snap.Settings
	cfg.Health.Threshold, cfg.Health.Cooldown = 1, 60
	l := s.State.Pick(snap.Routes[[2]string{"responses", "client-model"}], snap.Authenticate("local-parity-only"), nil, routing.Preference{HasSession: true, Client: clientinfo.Client{Kind: clientinfo.Codex}})
	l.ExecutionFailed(&cfg)
	l.Release()
	checkSessionReply(t, call("locked"), 409, "session_channel_unavailable")
	r := inputRequest(strings.NewReader(`{"model":"client-model","previous_response_id":"old"}`))
	r.Header.Set("Session-Id", "ordinary")
	r.Header.Set("User-Agent", "codex_cli_rs/1")
	checkSessionReply(t, inputPost(h, r), 404, "previous_response_not_found")
	checkSessionReply(t, call("ordinary"), 200, sessionSuccess)
	checkChannelRow(t, s, "parity", 1, true)
	checkChannelRow(t, s, "1", 2, false)
	check(t, s.Drain(t.Context()))
	if calls.Load() != 3 {
		t.Fatal(calls.Load())
	}
	assertActive(t, s, 0, 0)
}
