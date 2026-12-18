package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSQLite(t *testing.T) {
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	dsn := "sqlite://" + filepath.Join(d, "db")
	for i := 0; i < 2; i++ {
		db, err := Open(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err = db.QueryRow("select count(*) from _gateway_sqlite_migrations").Scan(&n); err != nil || n != 6 {
			t.Fatal(n, err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSQLiteIntegrity(t *testing.T) {
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d, "db")
	dsn := "sqlite://" + path
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if duplicate, err := Open(t.Context(), dsn); err == nil {
		duplicate.Close()
		t.Fatal("double open")
	}
	var ok bool
	for _, q := range []string{
		`SELECT ag_decimal_valid('9999999999999999.99999999',24,8) AND NOT ag_decimal_valid('0.10',24,8) AND NOT ag_decimal_valid('1e6',24,8) AND NOT ag_decimal_valid('0.123456789',24,8)`,
		`SELECT ag_decimal_cmp('9007199254740992.00000001','9007199254740992')=1 AND '100'>'2' COLLATE ag_decimal`,
		`SELECT ag_json_valid('{}') AND NOT ag_json_valid('{"x":"\u0000","x":0}') AND ag_array_contains('[null]', 'a') IS NULL AND ag_array_position('["a",null]', NULL)=2`,
		`SELECT ag_uuid_valid(ag_md5_uuid('id')) AND ag_time_valid(ag_now()) AND ag_date_valid('2024-02-29') AND NOT ag_date_valid('2023-02-29')`,
		`SELECT count(*)=14 FROM pragma_function_list WHERE name GLOB 'ag_*' AND flags & 2097152`,
		`SELECT flags & 524288 <> 0 FROM pragma_function_list WHERE name='ag_set_time'`,
	} {
		if err := db.QueryRow(q).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v %v", q, ok, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO users(id,display_name) VALUES(ag_md5_uuid('user'),'first')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET display_name='changed',updated_at=ag_now()`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SELECT ag_set_time(0)`); err != nil {
		t.Fatal(err)
	}
	var stamp string
	if err = tx.QueryRow(`SELECT ag_now()`).Scan(&stamp); err != nil || stamp != "1970-01-01T00:00:00.000000Z" {
		t.Fatal(stamp, err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE _gateway_sqlite_migrations SET checksum=zeroblob(32) WHERE version=2`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open(t.Context(), dsn); err == nil {
		bad.Close()
		t.Fatal("accepted malformed history")
	}
	if err = os.WriteFile(path+".identity", []byte("00000000-0000-0000-0000-000000000001"), 0600); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open(t.Context(), dsn); err != errIdentity {
		if bad != nil {
			bad.Close()
		}
		t.Fatal("identity mismatch", err)
	}
}
