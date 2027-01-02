package store

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

	sqlite "github.com/ncruces/go-sqlite3"
)

func init() { disableSQLiteTemplateForTest = true }

func TestSQLiteRejectsForeignWALWithoutCheckpoint(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".identity", []byte("00000000-0000-0000-0000-000000000001"), 0600); err != nil {
		t.Fatal(err)
	}
	checkRejectedWAL(t, path, `PRAGMA journal_mode=WAL; PRAGMA application_id=0x41494757; PRAGMA user_version=2`)
}

func TestSQLiteRejectsBrokenBaseline(t *testing.T) {
	for name, change := range map[string]string{
		"missing history": `DELETE FROM _gateway_sqlite_migrations`,
		"bad description": `UPDATE _gateway_sqlite_migrations SET description='other' WHERE version=1`,
		"gap":             `UPDATE _gateway_sqlite_migrations SET version=99 WHERE version=1`,
		"unknown version": `INSERT INTO _gateway_sqlite_migrations VALUES(9999,'unknown',zeroblob(32))`,
		"copied history":  `DROP TABLE request_intents`,
		"missing column":  `ALTER TABLE request_intents DROP COLUMN client_model`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			dsn := "sqlite://" + path
			db, err := Open(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(change); err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if bad, err := Open(t.Context(), dsn); err == nil {
				bad.Close()
				t.Fatal("accepted incompatible database")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("changed rejected database", err)
			}
		})
	}
}

func TestSQLiteBaselineAfterColumnAddition(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	db, err := Open(ctx, "sqlite://"+filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`ALTER TABLE request_intents ADD COLUMN note TEXT`); err != nil {
		t.Fatal(err)
	}
	if err := checkBaseline(ctx, tx, true, 1); !errors.Is(err, ErrHistory) {
		t.Fatal("accepted unrecorded change to baseline", err)
	}
	if err := checkBaseline(ctx, tx, true, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`ALTER TABLE request_intents DROP COLUMN client_model`); err != nil {
		t.Fatal(err)
	}
	if err := checkBaseline(ctx, tx, true, 2); !errors.Is(err, ErrHistory) {
		t.Fatal("accepted missing baseline column", err)
	}
}

func TestSQLiteRejectsHistoryInWAL(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "db")
	dsn := "sqlite://" + path
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkRejectedWAL(t, path, `UPDATE _gateway_sqlite_migrations SET checksum=zeroblob(32)`)
}

func checkRejectedWAL(t *testing.T, path, change string) {
	t.Helper()
	dir := filepath.Dir(path)
	c, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Config(sqlite.DBCONFIG_NO_CKPT_ON_CLOSE, true); err != nil {
		t.Fatal(err)
	}
	if err := c.Exec(change); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0600); err != nil {
			t.Fatal(err)
		}
	}
	files := func() map[string][32]byte {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		sums := make(map[string][32]byte)
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil || len(data) == 0 {
				t.Fatal(entry.Name(), err)
			}
			sums[entry.Name()] = sha256.Sum256(data)
		}
		return sums
	}
	before := files()
	if len(before) != 4 {
		t.Fatal("expected pending WAL and SHM")
	}
	if _, err := Open(t.Context(), "sqlite://"+path); !errors.Is(err, ErrHistory) {
		t.Fatal("expected history rejection", err)
	}
	if !maps.Equal(before, files()) {
		t.Fatal("changed files on rejection")
	}
}

func TestSQLite(t *testing.T) {
	t.Parallel()
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	dsn := "sqlite://" + filepath.Join(d, "db")
	entries, err := loadMigrations(true)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		db, err := Open(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err = db.QueryRow("select count(*) from _gateway_sqlite_migrations").Scan(&n); err != nil || n != len(entries) {
			t.Fatal(n, err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSQLiteReader(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	dsn := "sqlite://" + filepath.Join(dir, "db")
	db, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reader, err := OpenSQLiteReader(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.Exec(`INSERT INTO users(id,display_name) VALUES(ag_md5_uuid('user'),'test')`); !errors.Is(err, sqlite.READONLY) {
		t.Fatalf("expected read-only database, got %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if duplicate, err := Open(ctx, dsn); err == nil {
		duplicate.Close()
		t.Fatal("closing the reader released the writer's file locks")
	}
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteIntegrity(t *testing.T) {
	t.Parallel()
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
		`SELECT count(*)=13 FROM pragma_function_list WHERE name GLOB 'ag_*' AND flags & 2097152`,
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
	if _, err = db.Exec(`UPDATE _gateway_sqlite_migrations SET checksum=zeroblob(32) WHERE version=1`); err != nil {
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

func TestSQLiteCredentialBaseline(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(t.Context(), "sqlite://"+filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls,revision) VALUES
 (ag_md5_uuid('a'),'a','oauth','codex','["https://example.test"]',ag_md5_uuid('rev')),
 (ag_md5_uuid('b'),'b','oauth','codex','["https://example.test"]',ag_md5_uuid('rev'));
INSERT INTO oauth_credentials(credential_id,label,provider_kind,account_id,user_id,id_token,access_token,refresh_token,last_refreshed_at) VALUES
 (ag_md5_uuid('a'),'a','codex','workspace','member1','id','access','refresh',ag_now()),
 (ag_md5_uuid('b'),'b','codex','workspace','member2','id','access','refresh',ag_now());
UPDATE oauth_credentials SET provider_data='{"is_fedramp":true}',refresh_generation=1,updated_at=ag_now() WHERE user_id='member1'`)
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := db.QueryRow(`SELECT o.is_fedramp AND o.refresh_state='idle' AND u.revision<>ag_md5_uuid('rev')
 FROM oauth_credentials o JOIN upstream_credentials u ON u.id=o.credential_id WHERE o.user_id='member1'`).Scan(&ok); err != nil || !ok {
		t.Fatal("stale OAuth projection or credential revision", err)
	}
	for _, query := range []string{
		`UPDATE oauth_credentials SET user_id='member1',updated_at=ag_now() WHERE user_id='member2'`,
		`UPDATE oauth_credentials SET refresh_state='expired',updated_at=ag_now()`,
		`UPDATE upstream_credentials SET quota_threshold_percent=101`,
		`UPDATE upstream_credentials SET provider_kind='general'`,
		`INSERT INTO provider_settings(provider_kind,schema_version,settings_value) VALUES('Bad',1,'{}')`,
		`DELETE FROM upstream_credentials`,
	} {
		if _, err := db.Exec(query); !errors.Is(err, sqlite.CONSTRAINT) {
			t.Fatalf("%s: expected constraint failure, got %v", query, err)
		}
	}
}
