package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestVerifySQLiteRestore(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "gateway.sqlite")
	db, err := store.Open(t.Context(), "sqlite://"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	marker, err := os.ReadFile(path + ".identity")
	if err != nil {
		t.Fatal(err)
	}
	id := string(marker)
	verify := func(args ...string) error {
		return run(t.Context(), append([]string{"verify-sqlite-restore"}, args...), nil)
	}
	if verify(path, id) == nil {
		t.Fatal("verified active database")
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = verify(path, id); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{}, {path}, {path, id, "extra"}, {path, uuid.NewString()}, {path, ""}, {path + "-absent", id}} {
		if verify(args...) == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	if _, err = os.Lstat(path + "-absent"); !os.IsNotExist(err) {
		t.Fatal("verification created an absent database")
	}
	if err = os.WriteFile(path+".identity", []byte(uuid.NewString()), 0600); err != nil {
		t.Fatal(err)
	}
	if verify(path, id) == nil {
		t.Fatal("verified changed marker")
	}
}
