package journal

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTerminalAppendStats(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	j := openTest(t, dir)
	defer j.Close()
	must(t, j.Admit("known", []byte("intent")))
	must(t, j.Finish("known", []byte("done")))
	must(t, j.Finish("known", []byte("done")))
	must(t, j.Admit("unknown", []byte("intent")))
	path := filepath.Join(dir, "unknown.slot")
	must(t, os.Rename(path, path+".lost"))
	if j.Finish("unknown", []byte("done")) == nil {
		t.Fatal("expected append failure")
	}
	if v := j.Stats(); v.Recorded != 2 || v.Spooled != 1 || v.AppendFailures != 1 || v.PendingBytes == 0 {
		t.Fatal(v)
	}
}

func TestReplayIOFailures(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	j := openTest(t, dir)
	path := func(id string) string { return filepath.Join(dir, id+".slot") }
	for _, id := range []string{"a", "b", "db"} {
		must(t, j.Admit(id, []byte("intent")))
		must(t, j.Finish(id, []byte("done")))
		if id != "db" {
			must(t, os.Rename(path(id), path(id)+".lost"))
		}
	}
	databaseFailure := errors.New("database unavailable")
	if err := j.ReplayWithWorkers(3, func(string, []byte) error { return databaseFailure }); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if stats := j.Stats(); stats.ReplayFailures != 2 || stats.AppendFailures != 0 {
		t.Fatal(stats)
	}
	for _, id := range []string{"a", "b"} {
		must(t, os.Rename(path(id)+".lost", path(id)))
	}
	err := j.Replay(func(id string, _ []byte) error { return os.Rename(path(id), path(id)+".moved") })
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if stats := j.Stats(); stats.ReplayFailures != 3 || stats.AppendFailures != 0 {
		t.Fatal(stats)
	}
}
