package diagnostics

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func TestLifecycleBounds(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 1<<16, 7)
	must(t, err)
	defer s.Close()
	e := ledger.Event{ID: uuid.NewString(), Outcome: "succeeded", Usage: &ledger.Usage{}}
	c := s.Begin(Settings{Capture: true, MaxBody: 256}, "responses")
	c.Request(&http.Request{Host: "example.test", Header: http.Header{"Cookie": {"SENSITIVE"}}}, nil)
	c.Response(200, http.Header{"Set-Cookie": {"SENSITIVE"}}, false)
	c.Push([]byte("SENSITIVE"))
	ms := 42
	life := Lifecycle{TTFTMS: &ms}
	for i := 1; i <= 30; i++ {
		life.Exclude("SENSITIVE", nil)
		life.Exclude("same_resource", nil)
		life.AddAttempt(AttemptSummary{Number: i, FailureScope: "SENSITIVE text", StopReason: strings.Repeat("x", 4096), ErrorCode: "Bearer SENSITIVE", RetryReason: strings.Repeat("x", 4096)})
	}
	facts := upstream.Facts{TerminalFrame: "SENSITIVE", RawUsage: json.RawMessage(`{"attribution":"SENSITIVE"}`)}
	must(t, s.RecordLifecycle(e, c, []byte("SENSITIVE"), facts, life))
	ms = 99
	life.AddAttempt(AttemptSummary{Number: 31})
	s.Close()
	s, err = New(dir, 1<<16, 7)
	must(t, err)
	defer s.Close()
	v, err := s.read(t.Context(), e.ID)
	must(t, err)
	if v.Trigger != "lifecycle" || v.RequestHeaders != nil || len(v.Headers) != 0 || v.Body != "" || v.Request != "" || v.Frame != "" || v.Usage != nil {
		t.Fatal("non-triggered anomaly capture exposed raw data")
	}
	var got struct {
		Attempts  []AttemptSummary `json:"attempts"`
		Truncated bool             `json:"attempts_truncated"`
		TTFT      int              `json:"ttft_ms"`
	}
	must(t, json.Unmarshal(v.Lifecycle, &got))
	if strings.Contains(string(v.Lifecycle), "SENSITIVE") || got.Attempts[0].StopReason != "" || len(life.Excluded) != 1 || life.Excluded["same_resource"] != 30 {
		t.Fatal(string(v.Lifecycle))
	}
	if !got.Truncated || len(got.Attempts) != 16 || got.Attempts[14].Number != 15 || got.Attempts[15].Number != 30 || got.TTFT != 42 || got.Attempts[0].RetryReason != "" || got.Attempts[0].ErrorCode != "" {
		t.Fatalf("unexpected lifecycle snapshot: %+v", got)
	}
}

func TestBoundedCapture(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 2048, 7)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg := Settings{Capture: true, MaxBody: 1024, Tail: 16}
	e := ledger.Event{ID: uuid.NewString(), Outcome: "succeeded", Operation: "web_search"}
	save := func() error { return s.Record(e, s.Begin(cfg, e.Operation), []byte("request"), upstream.Facts{}) }
	if err = save(); err != nil {
		t.Fatal(err)
	}
	e.Operation = "responses"
	e.Usage = &ledger.Usage{}
	if err = save(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(t.Context(), e.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("normal response captured")
	}
	e.Usage = nil
	if err = save(); err != nil {
		t.Fatal(err)
	}
	if got, err := s.read(t.Context(), e.ID); err != nil || got.Trigger != "succeeded_without_usage" {
		t.Fatal(err)
	}
	old := e.ID
	e.Outcome = "failed"
	for range 8 {
		e.ID = uuid.NewString()
		if err = save(); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	files, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	size := 0
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(s.dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		size += len(b)
	}
	if size > 2048 || size == 0 {
		t.Fatal(size)
	}
	s, err = New(dir, 2048, 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(t.Context(), e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(t.Context(), old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oldest record not evicted")
	}
	s.Close()
	oldTime := time.Now().Add(-10 * 24 * time.Hour)
	if err = os.Chtimes(s.path(e.ID), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	s, err = New(dir, 2048, 14)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(t.Context(), e.ID); err != nil {
		t.Fatalf("startup ignored configured retention: %v", err)
	}
	if err = s.SetRetention(0); !errors.Is(err, os.ErrInvalid) {
		t.Fatal("zero retention accepted")
	}
	if err = s.SetRetention(7); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat(s.path(e.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("retention update did not remove expired file")
	}
	if _, err = s.read(t.Context(), e.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expired record retained")
	}
}

func TestStartupRemovesOnlyDiagnosticTemps(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw-v1")
	must(t, os.Mkdir(raw, 0700))
	path := func(name string) string { return filepath.Join(raw, name) }
	keep := []string{".new-", ".new-01", ".new-+1", ".new-4294967296", ".new-2.json", ".new-note", "other"}
	for _, name := range keep {
		must(t, os.WriteFile(path(name), nil, 0600))
	}
	must(t, os.Symlink(path("other"), path(".new-3")))
	must(t, os.Link(path(".new-note"), path(".new-4")))
	must(t, os.Mkdir(path(".new-5"), 0700))
	must(t, os.WriteFile(path(".new-6"), nil, 0600))
	must(t, os.Chmod(path(".new-6"), 0644))
	must(t, os.WriteFile(path(".new-7"), nil, 0700))
	keep = append(keep, ".new-3", ".new-4", ".new-5", ".new-6", ".new-7")
	f, err := os.CreateTemp(raw, ".new-")
	must(t, err)
	_, err = f.WriteString("synthetic capture")
	must(t, err)
	must(t, f.Close())
	s, err := New(dir, 4096, 7)
	must(t, err)
	defer s.Close()
	if _, err := os.Lstat(f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("abandoned diagnostic temporary file retained")
	}
	for _, name := range keep {
		_, err := os.Lstat(path(name))
		must(t, err)
	}
}

func TestUnsafeAndTiny(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 1, 7)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := ledger.Event{ID: "../invalid", Outcome: "failed"}
	save := func() error {
		return s.Record(e, s.Begin(Settings{Capture: true, MaxBody: 10}, "responses"), []byte("request"), upstream.Facts{})
	}
	if !errors.Is(save(), os.ErrInvalid) {
		t.Fatal("path accepted")
	}
	e.ID = uuid.NewString()
	if !errors.Is(save(), ErrCapacity) {
		t.Fatal("oversized record accepted")
	}
	c := s.Begin(Settings{Full: true}, "responses")
	c.Request(&http.Request{Header: http.Header{"X-Test": {"value"}}}, nil)
	if !errors.Is(s.Record(e, c, nil, upstream.Facts{}), ErrCapacity) {
		t.Fatal("request headers exceeded capacity")
	}
	if err = os.Symlink("/dev/null", s.path(e.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err = New(dir, 2048, 7); !errors.Is(err, os.ErrPermission) {
		t.Fatal("followed symlink")
	}
}

func TestCaptureBounds(t *testing.T) {
	s, err := New(t.TempDir(), 1<<20, 1)
	must(t, err)
	defer s.Close()
	cfg := Settings{Full: true, SkipImages: true, MaxBody: 4, Tail: 5}
	if s.Begin(cfg, "images_generation") != nil || s.Begin(cfg, "images_edit") != nil || s.Begin(Settings{}, "responses") != nil {
		t.Fatal("capture enabled for an excluded operation")
	}
	c := s.Begin(cfg, "responses")
	c.Request(&http.Request{Header: http.Header{
		"Authorization":       {"Bearer first"},
		"aUtHoRiZaTiOn":       {"Bearer second", "third"},
		"Proxy-Authorization": {"keep this value"},
	}}, nil)
	c.Response(200, nil, true)
	c.Push([]byte{0xff, '1', '2'})
	c.Push([]byte("3456"))
	c.Push([]byte("789"))
	e := ledger.Event{ID: uuid.NewString(), Outcome: "succeeded", Protocol: "sse", Operation: "responses"}
	must(t, s.Record(e, c, []byte("request"), upstream.Facts{}))
	v, err := s.read(t.Context(), e.ID)
	must(t, err)
	if len(v.RequestHeaders) != 1 || v.RequestHeaders[0] != [2]string{"proxy-authorization", "keep this value"} {
		t.Fatal("expected only gateway authorization to be excluded")
	}
	if v.Encoding != "base64" || v.Body != base64.StdEncoding.EncodeToString([]byte{0xff, '1', '2', '3'}) || v.Total != 10 || !v.Truncated || v.Request != "requ" || !v.RequestTruncated || v.RequestBytes != 7 || v.Tail != "56789" {
		t.Fatalf("incorrect bounds: %+v", v)
	}
	s.Close()
	if err = s.Record(e, c, nil, upstream.Facts{}); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}

func TestCancelActiveRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := New(t.TempDir(), 4096, 7)
		must(t, err)
		defer s.Close()
		id := uuid.NewString()
		must(t, s.write(record{ID: id, At: time.Now(), Trigger: "lifecycle"}))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		gate, release := context.WithCancel(t.Context())
		defer release()
		var readID string
		var result error
		go func() {
			_, result = s.withReadLock(ctx, func() (record, error) {
				v, err := s.readFile(id)
				readID = v.ID
				<-gate.Done()
				return v, err
			})
		}()
		synctest.Wait()
		if readID != id {
			t.Fatal("diagnostic file not read")
		}
		cancel()
		synctest.Wait()
		if !errors.Is(result, errBusy) {
			t.Fatalf("canceled read did not return busy before release: %v", result)
		}
		if _, err := s.read(t.Context(), id); !errors.Is(err, errBusy) {
			t.Fatalf("active read lost the disk lock: %v", err)
		}
		release()
		synctest.Wait()
		_, err = s.read(t.Context(), id)
		must(t, err)
	})
}

func TestShutdownDropsWaitingDiagnostics(t *testing.T) {
	s, err := New(t.TempDir(), 1<<16, 7)
	must(t, err)
	defer s.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	record := func() error {
		return s.RecordLifecycle(ledger.Event{ID: uuid.NewString()}, nil, nil, upstream.Facts{}, Lifecycle{})
	}
	must(t, record())
	must(t, record())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.Shutdown(ctx)
	if err := record(); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if len(s.pending) > 1 {
		t.Fatalf("retained %d queued records", len(s.pending))
	}
}

func (s *Store) Record(e ledger.Event, c *Capture, request []byte, facts upstream.Facts) error {
	if s == nil || c == nil {
		return nil
	}
	return s.record(e, c, request, facts, nil)
}
