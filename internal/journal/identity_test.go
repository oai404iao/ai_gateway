package journal

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const dbID = "65f0b9c2-267a-4e9a-aa87-3b289b29e1ea"

func TestBindDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	j := openTest(t, dir)
	if !errors.Is(j.BindDatabase("not-a-uuid"), ErrDatabase) {
		t.Fatal("invalid database identity accepted")
	}
	must(t, j.BindDatabase(dbID))
	must(t, j.BindDatabase(dbID))
	path := filepath.Join(dir, ".identity")
	info, err := os.Stat(path)
	must(t, err)
	b, err := os.ReadFile(path)
	must(t, err)
	if string(b) != dbID || info.Mode().Perm() != 0600 {
		t.Fatal("invalid identity file")
	}
	must(t, j.Admit("a", []byte("intent")))
	must(t, j.Finish("a", []byte("event")))
	must(t, j.Close())
	j = openTest(t, dir)
	if !errors.Is(j.BindDatabase("64f0b9c2-267a-4e9a-aa87-3b289b29e1ea"), ErrDatabase) {
		t.Fatal("bound to wrong database")
	}
	if !errors.Is(j.Admit("b", []byte("intent")), ErrDatabase) {
		t.Fatal("admitted before binding")
	}
	count := 0
	commit := func(id string, event []byte) error {
		count++
		if id != "a" || string(event) != "event" {
			t.Fatal(id)
		}
		return nil
	}
	if !errors.Is(j.Replay(commit), ErrDatabase) || count != 0 {
		t.Fatal("cross-database replay")
	}
	must(t, j.BindDatabase(dbID))
	must(t, j.Replay(commit))
	if count != 1 {
		t.Fatal(count)
	}
	must(t, j.Close())
	must(t, os.WriteFile(path, []byte(dbID[:20]), 0600))
	if _, err = Open(dir); !errors.Is(err, ErrDatabase) {
		t.Fatal("torn identity accepted")
	}
}

func TestBindUnmarkedBacklog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	j := openTest(t, dir)
	must(t, j.Admit("a", []byte("intent")))
	must(t, j.Close())
	j = openTest(t, dir)
	if !errors.Is(j.BindDatabase(dbID), ErrDatabase) {
		t.Fatal("unknown backlog accepted")
	}
}
