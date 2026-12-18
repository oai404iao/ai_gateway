package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/journal"
)

func TestPairedBackupRestore(t *testing.T) {
	root := t.TempDir()
	path := func(s string) string { return filepath.Join(root, s) }
	for _, dir := range []string{"db", "journal"} {
		if err := os.Mkdir(path(dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	dsn := "sqlite://" + path("db/gateway.db")
	ctx := t.Context()
	db, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO users(id,display_name,balance_amount) VALUES(ag_md5_uuid('user'),'Backup','9999999999999999.99999999')`); err != nil {
		t.Fatal(err)
	}
	id, err := os.ReadFile(path("db/gateway.db.identity"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path(name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	j, err := journal.Open(path("journal"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if err = j.BindDatabase(string(id)); err != nil {
		t.Fatal(err)
	}
	if err = j.Admit("x", []byte("intent")); err != nil {
		t.Fatal(err)
	}
	if err = j.Finish("x", []byte("evidence")); err != nil {
		t.Fatal(err)
	}
	backup := func() error { return BackupSQLite(ctx, dsn, path("journal"), path("snapshot")) }
	if err = backup(); err == nil {
		t.Fatal("backed up active database")
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = backup(); err == nil {
		t.Fatal("backed up live journal")
	}
	if err = j.Close(); err != nil {
		t.Fatal(err)
	}
	slot, err := os.ReadFile(path("journal/x.slot"))
	if err != nil {
		t.Fatal(err)
	}
	write("journal/.identity", []byte("00000000-0000-0000-0000-000000000001"))
	if err = backup(); err == nil {
		t.Fatal("backed up a different database's journal")
	}
	write("journal/.identity", id)
	if err = backup(); err != nil {
		t.Fatal(err)
	}
	if err = backup(); err == nil {
		t.Fatal("overwrote snapshot")
	}
	restored := "sqlite://" + path("copy/recovered.db")
	restore := func() error { return RestoreSQLite(ctx, path("snapshot"), restored, path("copy-journal")) }
	write("snapshot/spool/x.slot", []byte("tampered"))
	if err = restore(); err == nil {
		t.Fatal("accepted damaged snapshot")
	}
	for _, name := range []string{"copy", "copy-journal"} {
		if _, err = os.Lstat(path(name)); !os.IsNotExist(err) {
			t.Fatal("published partial restore")
		}
	}
	write("snapshot/spool/x.slot", slot)
	if err = restore(); err != nil {
		t.Fatal(err)
	}
	if err = restore(); err == nil {
		t.Fatal("overwrote restored database")
	}
	copyDB, err := Open(ctx, restored)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var balance string
	if err = copyDB.QueryRow(`SELECT balance_amount FROM users WHERE display_name='Backup'`).Scan(&balance); err != nil || balance != "9999999999999999.99999999" {
		t.Fatal(balance, err)
	}
	for name, want := range map[string]string{"copy/recovered.db.identity": string(id), "copy-journal/.identity": string(id), "copy-journal/x.slot": string(slot)} {
		got, err := os.ReadFile(path(name))
		if err != nil || string(got) != want {
			t.Fatal(name, err)
		}
	}

	restoredJournal, err := journal.Open(path("copy-journal"))
	if err != nil {
		t.Fatal(err)
	}
	defer restoredJournal.Close()
	if err = restoredJournal.BindDatabase(string(id)); err != nil {
		t.Fatal(err)
	}
	var calls int
	if err = restoredJournal.Replay(func(key string, body []byte) error {
		calls++
		if key != "x" || string(body) != "evidence" {
			t.Fatal(key, string(body))
		}
		return nil
	}); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
}
