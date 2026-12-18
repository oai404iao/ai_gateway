package diagnostics

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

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
	if _, err = s.read(e.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("normal response captured")
	}
	e.Usage = nil
	if err = save(); err != nil {
		t.Fatal(err)
	}
	if got, err := s.read(e.ID); err != nil || got.Trigger != "succeeded_without_usage" {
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
	if _, err = s.read(e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(old); !errors.Is(err, os.ErrNotExist) {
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
	if _, err = s.read(e.ID); err != nil {
		t.Fatalf("startup ignored configured retention: %v", err)
	}
	defer s.Close()
	if err = s.SetRetention(0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(e.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expired record retained")
	}
}
func TestUnsafeAndTiny(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 1, 0)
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
	c.Response(200, nil, true)
	c.Push([]byte{0xff, '1', '2'})
	c.Push([]byte("3456"))
	c.Push([]byte("789"))
	e := ledger.Event{ID: uuid.NewString(), Outcome: "succeeded", Protocol: "sse", Operation: "responses"}
	must(t, s.Record(e, c, []byte("request"), upstream.Facts{}))
	v, err := s.read(e.ID)
	must(t, err)
	if v.Encoding != "base64" || v.Body != base64.StdEncoding.EncodeToString([]byte{0xff, '1', '2', '3'}) || v.Total != 10 || !v.Truncated || v.Request != "requ" || !v.RequestTruncated || v.RequestBytes != 7 || v.Tail != "56789" {
		t.Fatalf("incorrect bounds: %+v", v)
	}
	s.Close()
	if err = s.Record(e, c, nil, upstream.Facts{}); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}
