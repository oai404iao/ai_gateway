package testutil

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), dsn)
	check(t, err)
	t.Cleanup(func() { check(t, db.Close()) })
	return db
}

func sqliteDSN(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	return "sqlite://" + filepath.Join(dir, "gateway.db")
}

func SQLite(t *testing.T) *sql.DB {
	t.Helper()
	return open(t, sqliteDSN(t))
}

// PostgresDSN leaves connection ownership to tests that close and reopen the database.
func PostgresDSN(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES")
	if raw == "" {
		t.Skip("requires a disposable local PostgreSQL admin URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Path != "/postgres" || u.RawQuery != "sslmode=disable" {
		t.Fatal("expected postgres://user@127.0.0.1:port/postgres?sslmode=disable")
	}
	admin, err := sql.Open("pgx", raw)
	check(t, err)
	t.Cleanup(func() { check(t, admin.Close()) })
	name := "gateway_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.ExecContext(t.Context(), "CREATE DATABASE "+name)
	check(t, err)
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
	})
	u.Path = "/" + name
	return u.String()
}

func Postgres(t *testing.T) *sql.DB {
	t.Helper()
	return open(t, PostgresDSN(t))
}
