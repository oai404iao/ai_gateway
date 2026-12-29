package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDatabaseBackupRestore(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := func(s string) string { return filepath.Join(root, s) }
	if err := os.Mkdir(path("db"), 0700); err != nil {
		t.Fatal(err)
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
	backup := func() error { return BackupSQLite(ctx, dsn, path("snapshot")) }
	if err = backup(); err == nil {
		t.Fatal("backed up active database")
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	if err = backup(); err != nil {
		t.Fatal(err)
	}
	if err = backup(); err == nil {
		t.Fatal("overwrote snapshot")
	}
	restored := "sqlite://" + path("copy/recovered.db")
	restore := func() error { return RestoreSQLite(ctx, path("snapshot"), restored) }
	write("snapshot/database/gateway.sqlite.identity", []byte("tampered"))
	if err = restore(); err == nil {
		t.Fatal("accepted damaged snapshot")
	}
	if _, err = os.Lstat(path("copy")); !os.IsNotExist(err) {
		t.Fatal("published partial restore")
	}
	write("snapshot/database/gateway.sqlite.identity", id)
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
	got, err := os.ReadFile(path("copy/recovered.db.identity"))
	if err != nil || string(got) != string(id) {
		t.Fatal(err)
	}
}
