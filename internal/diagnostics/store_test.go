package diagnostics

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/ledger"
)

func TestBoundedCapture(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 512, 7)
	if err != nil {
		t.Fatal(err)
	}
	e := ledger.Event{ID: uuid.NewString(), Outcome: "succeeded", Operation: "web_search"}
	if err = s.Record(e); err != nil {
		t.Fatal(err)
	}
	e.Operation = "responses"
	e.Usage = &ledger.Usage{}
	if err = s.Record(e); err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(e.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("normal response captured")
	}
	e.Usage = nil
	if err = s.Record(e); err != nil {
		t.Fatal(err)
	}
	if got, err := s.read(e.ID); err != nil || got.Trigger != "succeeded_without_usage" {
		t.Fatal(err)
	}
	old := e.ID
	e.Outcome = "failed"
	e.ErrorCode = "SENSITIVE"
	e.ClientModel = "SENSITIVE"
	e.Operation = "SENSITIVE"
	e.Protocol = "SENSITIVE"
	e.ErrorSummary = strings.Repeat("SENSITIVE", 4096)
	for range 8 {
		e.ID = uuid.NewString()
		if err = s.Record(e); err != nil {
			t.Fatal(err)
		}
	}
	files, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	size := 0
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(s.dir, f.Name()))
		if err != nil || strings.Contains(string(b), "SENSITIVE") {
			t.Fatal("unredacted disk content")
		}
		size += len(b)
	}
	if size > 512 || size == 0 {
		t.Fatal(size)
	}
	s, err = New(dir, 512, 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oldest record not evicted")
	}
	oldTime := time.Now().Add(-10 * 24 * time.Hour)
	if err = os.Chtimes(s.path(e.ID), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	s, err = New(dir, 512, 14)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.read(e.ID); err != nil {
		t.Fatalf("startup ignored configured retention: %v", err)
	}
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
	e := ledger.Event{ID: "../invalid", Outcome: "failed"}
	if !errors.Is(s.Record(e), os.ErrInvalid) {
		t.Fatal("path accepted")
	}
	e.ID = uuid.NewString()
	if !errors.Is(s.Record(e), ErrCapacity) {
		t.Fatal("oversized record accepted")
	}
	if err = os.Symlink("/dev/null", s.path(e.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err = New(dir, 512, 7); !errors.Is(err, os.ErrPermission) {
		t.Fatal("followed symlink")
	}
}
