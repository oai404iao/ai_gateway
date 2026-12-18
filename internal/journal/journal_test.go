package journal

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func openTest(t *testing.T, dir string) *Journal {
	t.Helper()
	j, err := Open(dir)
	must(t, err)
	t.Cleanup(func() { must(t, j.Close()) })
	return j
}
func TestReplayRequiresCommit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "spool")
	j := openTest(t, dir)
	if other, err := Open(dir); err == nil {
		other.Close()
		t.Fatal("second writer admitted")
	}
	for _, id := range []string{"a", "b", "c"} {
		must(t, j.Admit(id, []byte("intent")))
		if !errors.Is(j.Admit(id, []byte("intent")), ErrConflict) {
			t.Fatal("duplicate admission")
		}
		must(t, j.Finish(id, []byte(id)))
		must(t, j.Finish(id, []byte(id)))
		if !errors.Is(j.Finish(id, []byte("different")), ErrConflict) {
			t.Fatal("conflicting terminal")
		}
	}
	failed := errors.New("db unavailable")
	var seen []string
	commit := func(id string, b []byte) error {
		if id != string(b) {
			t.Fatal("incorrect payload")
		}
		seen = append(seen, id)
		if len(seen) == 2 {
			return failed
		}
		return nil
	}
	if !errors.Is(j.Replay(commit), failed) {
		t.Fatal("callback failure hidden")
	}
	must(t, j.Close())
	if !errors.Is(j.Admit("closed", []byte("x")), os.ErrClosed) {
		t.Fatal("closed admission")
	}
	j = openTest(t, dir)
	must(t, j.Replay(commit))
	must(t, j.Replay(commit))
	if !slices.Equal(seen, []string{"a", "b", "b", "c"}) {
		t.Fatal(seen)
	}
}

func TestCrash(t *testing.T) {
	if dir := os.Getenv("GATEWAY_JOURNAL_CRASH_TEST"); dir != "" {
		j := openTest(t, dir)
		must(t, j.Admit("inflight", []byte("intent")))
		must(t, j.Admit("done", []byte("intent")))
		must(t, j.Finish("done", []byte("known")))
		must(t, j.Replay(func(string, []byte) error { return syscall.Kill(os.Getpid(), syscall.SIGKILL) }))
		t.Fatal("missing event")
	}
	dir := filepath.Join(t.TempDir(), "spool")
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrash$")
	cmd.Env = append(os.Environ(), "GATEWAY_JOURNAL_CRASH_TEST="+dir)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected killed helper, %v: %s", err, out)
	}
	for i := 0; i < 2; i++ {
		j := openTest(t, dir)
		if !slices.Equal(j.Unresolved(), []string{"inflight"}) {
			t.Fatal(j.Unresolved())
		}
		if !errors.Is(j.Admit("inflight", []byte("again")), ErrConflict) {
			t.Fatal("reused uncertain ID")
		}
		count := 0
		must(t, j.Replay(func(id string, b []byte) error {
			if id != "done" || string(b) != "known" {
				t.Fatalf("unexpected terminal %q %q", id, b)
			}
			count++
			return nil
		}))
		if count != 1-i {
			t.Fatal(count)
		}
		must(t, j.Close())
	}
}

func TestDamageIsRetained(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	j := openTest(t, dir)
	for _, id := range []string{"valid", "badcrc", "torn", "rename"} {
		must(t, j.Admit(id, []byte("intent")))
		must(t, j.Finish(id, []byte("event")))
	}
	must(t, j.Close())
	f, err := os.OpenFile(filepath.Join(dir, "badcrc.slot"), os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteAt([]byte{42}, terminal+header)
	must(t, err)
	must(t, f.Close())
	must(t, os.Truncate(filepath.Join(dir, "torn.slot"), terminal+header+2))
	must(t, os.Rename(filepath.Join(dir, "rename.slot"), filepath.Join(dir, "other.slot")))
	j = openTest(t, dir)
	if !slices.Equal(j.Unresolved(), []string{"badcrc", "other", "torn"}) {
		t.Fatal(j.Unresolved())
	}
	var got []string
	must(t, j.Replay(func(id string, b []byte) error { got = append(got, id); return nil }))
	if !slices.Equal(got, []string{"valid"}) {
		t.Fatal(got)
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 3 {
		t.Fatal(entries)
	}
}

func TestCapacityAndBounds(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	j, err := OpenWithLimits(dir, reservation, 0)
	must(t, err)
	defer j.Close()
	for _, id := range []string{"", "../bad", ".", "a/b", "evil\x00"} {
		if !errors.Is(j.Admit(id, []byte("x")), os.ErrInvalid) {
			t.Fatal(id)
		}
	}
	if !errors.Is(j.Admit("a", make([]byte, maxIntent+1)), os.ErrInvalid) {
		t.Fatal("oversized intent")
	}
	must(t, j.Admit("a", make([]byte, maxIntent)))
	info, err := os.Stat(filepath.Join(dir, "a.slot"))
	must(t, err)
	if info.Sys().(*syscall.Stat_t).Blocks*512 < reservation {
		t.Fatal("sparse reservation")
	}
	if !errors.Is(j.Admit("b", []byte("x")), ErrCapacity) {
		t.Fatal("overcommit")
	}
	if !errors.Is(j.Finish("a", make([]byte, maxEvent+1)), os.ErrInvalid) {
		t.Fatal("oversized event")
	}
	event := bytes.Repeat([]byte{0xff}, maxEvent)
	must(t, j.Finish("a", event))
	must(t, j.Replay(func(id string, b []byte) error {
		if !bytes.Equal(event, b) {
			t.Fatal("event truncated")
		}
		return nil
	}))
	must(t, j.Admit("b", []byte("x")))
}

func TestWriterFaultStopsNewAdmissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	j := openTest(t, dir)
	must(t, j.Admit("a", []byte("x")))
	must(t, j.Admit("b", []byte("x")))
	path := filepath.Join(dir, "a.slot")
	must(t, os.Rename(path, path+".lost"))
	if j.Finish("a", []byte("a")) == nil || j.Admit("c", []byte("x")) == nil {
		t.Fatal("writer did not fail closed")
	}
	must(t, j.Finish("b", []byte("b")))
	must(t, j.Close())
	must(t, os.Rename(path+".lost", path))
	j = openTest(t, dir)
	if !slices.Equal(j.Unresolved(), []string{"a"}) {
		t.Fatal(j.Unresolved())
	}
	must(t, j.Admit("c", []byte("x")))
}

func TestRejectUnsafePaths(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	must(t, os.Mkdir(dir, 0700))
	must(t, os.Chmod(dir, 0777))
	if _, err := Open(dir); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	must(t, os.Chmod(dir, 0700))
	must(t, os.Symlink("/dev/null", filepath.Join(dir, "x.slot")))
	if _, err := Open(dir); err == nil {
		t.Fatal("followed symlink")
	}
}

func TestConcurrentReplay(t *testing.T) {
	j := openTest(t, filepath.Join(t.TempDir(), "spool"))
	var wg sync.WaitGroup
	seen := map[string]int{}
	commit := func(id string, b []byte) error {
		if id != string(b) {
			t.Errorf("wrong event %s", id)
		}
		seen[id]++
		return nil
	}
	for i := range 16 {
		wg.Go(func() {
			id := fmt.Sprint(i)
			if err := j.Admit(id, []byte("intent")); err != nil {
				t.Error(err)
				return
			}
			if err := j.Finish(id, []byte(id)); err != nil {
				t.Error(err)
				return
			}
			if err := j.Replay(commit); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	must(t, j.Replay(commit))
	if len(seen) != 16 {
		t.Fatal(seen)
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s: %d", id, n)
		}
	}
}
