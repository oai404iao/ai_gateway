package testutil

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/migrations"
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

const pgTemplateSlots = 4

var (
	pgAdminMu   sync.Mutex
	pgAdmins    = map[string]*sql.DB{}
	pgTplReady  = map[string]bool{}
	pgTplHash   sync.Once
	pgTplBase   string
	pgTplLockID int64
	pgTplSlot   atomic.Uint64
)

func pgTemplateInfo() (string, int64) {
	pgTplHash.Do(func() {
		names, _ := fs.Glob(migrations.Files, "*.sql")
		sort.Strings(names)
		h := sha256.New()
		for _, name := range names {
			h.Write([]byte(name))
			h.Write([]byte{0})
			if data, err := migrations.Files.ReadFile(name); err == nil {
				h.Write(data)
			}
			h.Write([]byte{0})
		}
		sum := h.Sum(nil)
		pgTplBase = "gateway_test_tpl_" + hex.EncodeToString(sum[:6])
		pgTplLockID = int64(binary.BigEndian.Uint64(sum[:8]))
	})
	return pgTplBase, pgTplLockID
}

func pgAdminDB(raw string) (*sql.DB, error) {
	pgAdminMu.Lock()
	defer pgAdminMu.Unlock()
	if db, ok := pgAdmins[raw]; ok {
		return db, nil
	}
	db, err := sql.Open("pgx", raw)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(6)
	pgAdmins[raw] = db
	return db, nil
}

func ensurePGTemplates(t *testing.T, admin *sql.DB, raw string, u *url.URL, tplBase string, masterLock int64) {
	t.Helper()
	pgAdminMu.Lock()
	ready := pgTplReady[raw]
	pgAdminMu.Unlock()
	if ready {
		return
	}

	ctx := t.Context()
	conn, err := admin.Conn(ctx)
	check(t, err)
	defer conn.Close()

	_, err = conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", masterLock)
	check(t, err)
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", masterLock)
	}()

	// Best-effort non-durable tuning for disposable local/CI test Postgres instances.
	for _, stmt := range []string{
		"ALTER SYSTEM SET fsync = off",
		"ALTER SYSTEM SET synchronous_commit = off",
		"ALTER SYSTEM SET full_page_writes = off",
		"SELECT pg_reload_conf()",
	} {
		_, _ = conn.ExecContext(ctx, stmt)
	}

	rootTpl := fmt.Sprintf("%s_0", tplBase)
	var exists bool
	check(t, conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", rootTpl).Scan(&exists))
	if !exists {
		_, err = conn.ExecContext(ctx, "CREATE DATABASE "+rootTpl)
		check(t, err)
		tplURL := *u
		tplURL.Path = "/" + rootTpl
		tplDB, err := store.Open(ctx, tplURL.String())
		check(t, err)
		check(t, tplDB.Close())
		_, _ = conn.ExecContext(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", rootTpl)
	}

	for i := 1; i < pgTemplateSlots; i++ {
		slotTpl := fmt.Sprintf("%s_%d", tplBase, i)
		var slotExists bool
		check(t, conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", slotTpl).Scan(&slotExists))
		if !slotExists {
			_, err = conn.ExecContext(ctx, "CREATE DATABASE "+slotTpl+" TEMPLATE "+rootTpl)
			check(t, err)
		}
	}

	pgAdminMu.Lock()
	pgTplReady[raw] = true
	pgAdminMu.Unlock()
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
	admin, err := pgAdminDB(raw)
	check(t, err)

	tplBase, masterLock := pgTemplateInfo()
	ensurePGTemplates(t, admin, raw, u, tplBase, masterLock)

	slot := pgTplSlot.Add(1) % pgTemplateSlots
	slotTpl := fmt.Sprintf("%s_%d", tplBase, slot)
	slotLock := masterLock + 1 + int64(slot)

	ctx := t.Context()
	conn, err := admin.Conn(ctx)
	check(t, err)
	defer conn.Close()

	_, err = conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", slotLock)
	check(t, err)
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", slotLock)
	}()

	name := "gateway_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = conn.ExecContext(ctx, "CREATE DATABASE "+name+" TEMPLATE "+slotTpl)
	check(t, err)
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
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
