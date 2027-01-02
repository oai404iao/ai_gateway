package body

import (
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
)

type shortSpool struct{ io.ReaderAt }

func (s shortSpool) ReadAt(p []byte, off int64) (int, error) {
	n, err := s.ReaderAt.ReadAt(p, off)
	if err == io.EOF {
		return n, errors.Join(ErrStorage, syscall.EIO)
	}
	return n, err
}

func TestInspectPartialReadFailure(t *testing.T) {
	wire := field("model", "m") + upload("image", "data") + finish
	for _, prefix := range []string{"--edit-test\r\nCont", wire} {
		m := Multipart{boundary: "edit-test", size: int64(len(wire) + 1), data: shortSpool{strings.NewReader(prefix)}}
		if err := m.inspect(1024); !errors.Is(err, ErrStorage) || !errors.Is(err, syscall.EIO) {
			t.Errorf("read %d bytes before EIO: %v", len(prefix), err)
		}
	}
}

func TestSpoolReadFailure(t *testing.T) {
	dir := t.TempDir()
	var s Spool
	wire := field("model", "m") + upload("image", "data") + finish
	m, err := s.Edit(request(wire), dir, 0, 1024, 1024)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := m.OpenForChannel("m", false)
	if err != nil {
		t.Fatal(err)
	}
	m.file.disk.Close()
	if err := m.inspect(1024); !errors.Is(err, ErrStorage) || !errors.Is(err, os.ErrClosed) {
		t.Errorf("inspect: %v", err)
	}
	m.Close()
	r.(replay).Closer.(*descriptor).disk.Close()
	if _, err := io.ReadAll(r); !errors.Is(err, ErrStorage) || !errors.Is(err, os.ErrClosed) {
		t.Errorf("replay: %v", err)
	}
	r.Close()
	f, err := s.create(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.disk.Close()
	if _, err := io.ReadAll(f); !errors.Is(err, ErrStorage) || !errors.Is(err, os.ErrClosed) {
		t.Errorf("output: %v", err)
	}
	f.Close()
	if v := s.Stats(dir); v.Failures != 3 || v.Active != 0 || v.Bytes != 0 || v.Reserved != 0 {
		t.Fatal(v)
	}
}

type prefixWriter struct{ io.Writer }

func (w prefixWriter) Write(p []byte) (int, error) { return w.Writer.Write(p[:3]) }

func TestSpoolShortWrite(t *testing.T) {
	var s Spool
	dir := t.TempDir()
	f, err := s.create(dir)
	if err != nil {
		t.Fatal(err)
	}
	n, err := f.write(prefixWriter{f.disk}, []byte("abcdef"))
	if n != 3 || !errors.Is(err, io.ErrShortWrite) || !errors.Is(err, ErrStorage) {
		t.Fatal(n, err)
	}
	if v := s.Stats(dir); v.Active != 1 || v.Bytes != 3 || v.Written != 3 || v.Failures != 1 {
		t.Fatal(v)
	}
	f.Close()
	f.Close()
	if v := s.Stats(dir); v.Active != 0 || v.Bytes != 0 || v.Written != 3 {
		t.Fatal(v)
	}
}

func TestSpoolSeekFailure(t *testing.T) {
	var s Spool
	dir := t.TempDir()
	f, err := s.create(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte("test")); err != nil {
		t.Fatal(err)
	}
	f.disk.Close()
	if _, err = f.Rewind(); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	f.Close()
	if v := s.Stats(dir); v.Active != 0 || v.Bytes != 0 || v.Written != 4 || v.Failures != 1 {
		t.Fatal(v)
	}
}

type heldWrite struct {
	io.Writer
	ready, resume chan struct{}
}

func (w heldWrite) Write(p []byte) (int, error) { close(w.ready); <-w.resume; return w.Writer.Write(p) }

func TestSpoolConcurrentReservation(t *testing.T) {
	dir := t.TempDir()
	s := Spool{MaxBytes: 6}
	f, err := s.create(dir)
	if err != nil {
		t.Fatal(err)
	}
	g, err := s.create(dir)
	if err != nil {
		t.Fatal(err)
	}
	w := heldWrite{prefixWriter{f.disk}, make(chan struct{}), make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, e := f.write(w, []byte("abcdef")); done <- e }()
	select {
	case err := <-done:
		t.Fatal(err)
	case <-w.ready:
	}
	before := s.Stats(dir)
	_, busy := g.Write([]byte("x"))
	close(w.resume)
	err = <-done
	after := s.Stats(dir)
	t.Logf("writing=%+v refused=%v after short write=%+v", before, busy, after)
	if before.Bytes != 0 || before.Active != 2 || before.Reserved != 6 || !errors.Is(busy, ErrStorage) || !errors.Is(err, io.ErrShortWrite) || after.Bytes != 3 || after.Reserved != 0 || after.Failures != 2 {
		t.Fatal("incorrect reservation")
	}
	if _, err = g.Write([]byte("xyz")); err != nil {
		t.Fatal(err)
	}
	if _, err = g.Write([]byte("!")); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	g.Close()
	f.Close()
	if v := s.Stats(dir); v.Active != 0 || v.Bytes != 0 || v.Reserved != 0 || v.Written != 6 {
		t.Fatal(v)
	}
}

func TestSpoolFirstSpillBudget(t *testing.T) {
	s := Spool{MaxBytes: 32767}
	dir := t.TempDir()
	wire := field("model", "m") + upload("image", strings.Repeat("A", 1<<16)) + finish
	m, err := s.Edit(request(wire), dir, 32768, 1<<20, 1<<20)
	if m != nil {
		m.Close()
	}
	v := s.Stats(dir)
	if !errors.Is(err, ErrStorage) || v.Written != 0 || v.Reserved != 0 || v.Active != 0 || v.Bytes != 0 || v.Failures != 1 {
		t.Fatal(err, v)
	}
}
