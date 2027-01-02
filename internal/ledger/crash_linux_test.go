package ledger

import (
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	sqlite3 "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func faultCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openCrashFixture(t *testing.T, url string) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), url)
	faultCheck(t, err)
	t.Cleanup(func() { faultCheck(t, db.Close()) })
	return db
}
func admit(t *testing.T, db *sql.DB, sqlite bool, e *Event) {
	t.Helper()
	faultCheck(t, e.Meter())
	faultCheck(t, new(Pipeline).Admit(t.Context(), db, sqlite, *e))
}
func TestSQLiteCrashDuringReplay(t *testing.T) {
	t.Parallel()
	if at := os.Getenv("GATEWAY_TEST_SQLITE_KILL_AT"); at != "" {
		syscall.Umask(0077)
		dir, err := os.Getwd()
		faultCheck(t, err)
		db := openCrashFixture(t, "sqlite://"+filepath.Join(dir, "ledger.db"))
		e := seedTerminal(t, db)
		admit(t, db, true, &e)
		conn, err := db.Conn(t.Context())
		faultCheck(t, err)
		faultCheck(t, conn.Raw(func(v any) error {
			v.(driver.Conn).Raw().UpdateHook(func(_ sqlite3.AuthorizerActionCode, _, table string, _ int64) {
				if table == at {
					syscall.Kill(os.Getpid(), syscall.SIGKILL)
				}
			})
			return nil
		}))
		faultCheck(t, conn.Close())
		var p Pipeline
		faultCheck(t, p.Persist(t.Context(), db, true, e))
		if at == "after-commit" {
			syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}
		t.Fatal("missed crash point")
	}
	for _, tc := range []struct {
		at    string
		state ledgerState
	}{
		{"request_settlements", ledgerState{pending: 1}},
		{"users", ledgerState{pending: 1}},
		{"after-commit", ledgerState{facts: 1, receipts: 1}},
	} {
		t.Run(tc.at, func(t *testing.T) {
			dir := t.TempDir()
			faultCheck(t, os.Chmod(dir, 0700))
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSQLiteCrashDuringReplay$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GATEWAY_TEST_SQLITE_KILL_AT="+tc.at)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("missed crash point: %v %s", err, out)
			}
			db := openCrashFixture(t, "sqlite://"+filepath.Join(dir, "ledger.db"))
			checkReplay(t, db, true, tc.state)
		})
	}
}

type ledgerState struct{ facts, pending, receipts, logs int }

func checkReplay(t *testing.T, db *sql.DB, sqlite bool, before ledgerState) {
	t.Helper()
	check := func(want ledgerState) {
		t.Helper()
		var state ledgerState
		var balance, quota string
		faultCheck(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_metering_facts),(SELECT count(*) FROM request_intents),
   (SELECT count(*) FROM request_settlements),(SELECT count(*) FROM request_logs),
   CAST(u.balance_amount AS TEXT),CAST(k.quota_used_amount AS TEXT) FROM users u JOIN api_keys k ON k.user_id=u.id WHERE NOT k.is_system`).Scan(&state.facts, &state.pending, &state.receipts, &state.logs, &balance, &quota))
		wantBalance, wantQuota := "9999999999999999.99999999", "0"
		if want.receipts == 1 {
			wantBalance, wantQuota = "9999999999999999.89999998", "0.10000001"
		}
		if state != want || balance != wantBalance || quota != wantQuota {
			t.Fatalf("state=%+v balance=%s used=%s, want %+v %s %s", state, balance, quota, want, wantBalance, wantQuota)
		}
	}
	check(before)
	var p Pipeline
	faultCheck(t, p.Start(t.Context(), db, sqlite))
	var orphaned int
	faultCheck(t, db.QueryRow(`SELECT count(*) FROM request_intents WHERE failure_code='orphaned' AND failed_terminal IS NULL`).Scan(&orphaned))
	if orphaned != before.pending {
		t.Fatal(orphaned, before)
	}
	check(before)
}

func TestPostgresDisconnectBeforeCommit(t *testing.T) {
	t.Parallel()
	db := testutil.Postgres(t)
	ctx := t.Context()
	e := seedTerminal(t, db)
	admit(t, db, false, &e)
	execFixture(t, db, `CREATE FUNCTION disconnect_finance() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NEW; END $$;
 CREATE TRIGGER disconnect_finance BEFORE DELETE ON request_intents FOR EACH ROW EXECUTE FUNCTION disconnect_finance()`)
	var p Pipeline
	var pgErr *pgconn.PgError
	if err := p.Finish(ctx, db, false, e); !errors.As(err, &pgErr) || pgErr.Code != "57P01" {
		t.Fatal(err)
	}
	var rolledBack bool
	faultCheck(t, db.QueryRow(`SELECT balance_amount=9999999999999999.99999999 AND quota_used_amount=0
 AND EXISTS(SELECT 1 FROM request_intents WHERE id=$1) AND NOT EXISTS(SELECT 1 FROM request_metering_facts)
 AND NOT EXISTS(SELECT 1 FROM request_settlements)
 FROM users u JOIN api_keys k ON k.user_id=u.id WHERE k.id=$2`, e.ID, e.APIKeyID).Scan(&rolledBack))
	if !rolledBack {
		t.Fatal("partial financial commit")
	}
	execFixture(t, db, `DROP TRIGGER disconnect_finance ON request_intents`)
	faultCheck(t, p.retryDue(ctx, db, false, time.Now().Add(time.Second)))
	checkReplay(t, db, false, ledgerState{facts: 1, receipts: 1})
}

func TestMissingFactsStopsAdmission(t *testing.T) {
	t.Parallel()
	db := testutil.SQLite(t)
	ctx := t.Context()
	e := seedTerminal(t, db)
	admit(t, db, true, &e)
	var p Pipeline
	execFixture(t, db, `ALTER TABLE request_metering_facts RENAME TO missing_facts`)
	if err := p.Finish(ctx, db, true, e); err == nil {
		t.Fatal("settled without facts")
	}
	e.ID = uuid.NewString()
	if err := p.Admit(ctx, db, true, e); err == nil {
		t.Fatal("admission continued after schema failure")
	}
}

func TestDatabaseIdentityStopsRetryAndAdmission(t *testing.T) {
	t.Parallel()
	db := testutil.Postgres(t)
	ctx := t.Context()
	e := seedTerminal(t, db)
	var p Pipeline
	faultCheck(t, p.Admit(ctx, db, false, e))
	faultCheck(t, e.Meter())
	execFixture(t, db, `UPDATE _gateway_database_identity SET database_id=gen_random_uuid()`)
	if p.Finish(ctx, db, false, e) == nil || p.Stats().Available {
		t.Fatal("accepted replacement database")
	}
	if p.retryDue(ctx, db, false, time.Now().Add(time.Hour)) == nil {
		t.Fatal("retried on replacement database")
	}
	e.ID = uuid.NewString()
	if p.Admit(ctx, db, false, e) == nil {
		t.Fatal("admission continued")
	}
	var unchanged bool
	faultCheck(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_intents WHERE failed_terminal IS NULL AND failure_code IS NULL)=1 AND NOT EXISTS(SELECT 1 FROM request_metering_facts)`).Scan(&unchanged))
	if !unchanged {
		t.Fatal("wrote to replacement database")
	}
}

func TestRetryBudget(t *testing.T) {
	t.Parallel()
	db := testutil.SQLite(t)
	e := seedTerminal(t, db)
	ctx := t.Context()
	var p Pipeline
	admit(t, db, true, &e)
	execFixture(t, db, `CREATE TRIGGER offline BEFORE DELETE ON request_intents BEGIN SELECT RAISE(ABORT,'offline'); END`)
	if p.Finish(ctx, db, true, e) == nil {
		t.Fatal("ignored failed settlement")
	}
	faultCheck(t, p.Retry(ctx, db, true))
	if p.Stats().SettlementFailures != 1 {
		t.Fatal("retried without delay")
	}
	for range 5 {
		if p.retryDue(ctx, db, true, time.Now().Add(time.Hour)) == nil {
			t.Fatal("missing retry")
		}
	}
	execFixture(t, db, `DROP TRIGGER offline`)
	faultCheck(t, p.retryDue(ctx, db, true, time.Now().Add(time.Hour)))
	if s := p.Stats(); s.Pending != 1 || s.Available || s.Settled != 0 || s.SettlementFailures != 6 {
		t.Fatal(s)
	}
}

func TestRetryOverflowDrainsFrozenEvents(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := testutil.SQLite(t)
	e := seedTerminal(t, db)
	var p Pipeline
	events := make([]Event, retryCapacity+1)
	for i := range events {
		e.ID = uuid.NewString()
		faultCheck(t, p.Admit(ctx, db, true, e))
		faultCheck(t, e.Meter())
		events[i] = e
	}
	execFixture(t, db, `CREATE TRIGGER offline BEFORE DELETE ON request_intents BEGIN SELECT RAISE(ABORT,'offline'); END`)
	for _, event := range events {
		if p.Finish(ctx, db, true, event) == nil {
			t.Fatal("ignored failed settlement")
		}
	}
	execFixture(t, db, `DROP TRIGGER offline`)
	if s := p.Stats(); s.Pending != retryCapacity || s.Available || p.CanDispatch() {
		t.Fatal(s)
	}
	if err := p.Drain(ctx, db, true); !errors.Is(err, errUnavailable) {
		t.Fatalf("unresolved overflow: %v", err)
	}
	stats := p.Stats()
	t.Logf("after drain: %+v", stats)
	if stats.Pending != 0 || stats.Settled != retryCapacity || stats.Available || p.CanDispatch() {
		t.Fatal("expected all queued settlements to finish without reopening admission")
	}
	overflow := events[retryCapacity].ID
	if outstanding := p.Outstanding(); len(outstanding.First) != 1 || outstanding.First[0] != overflow {
		t.Fatalf("outstanding: %+v", outstanding)
	}
	e.ID = uuid.NewString()
	if err := p.Admit(ctx, db, true, e); !errors.Is(err, errUnavailable) {
		t.Fatalf("admission after overflow: %v", err)
	}
	for _, event := range events[:retryCapacity] {
		var matches bool
		faultCheck(t, db.QueryRow(`SELECT f.terminal_digest=$1 FROM request_metering_facts f
 JOIN request_settlements s ON s.request_id=f.id WHERE f.id=$2`, event.frozen[:], event.ID).Scan(&matches))
		if !matches {
			t.Fatalf("changed terminal: %s", event.ID)
		}
	}
	faultCheck(t, new(Pipeline).Start(ctx, db, true))
	var unresolved bool
	faultCheck(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_intents)=1
 AND EXISTS(SELECT 1 FROM request_intents WHERE id=$1 AND failure_code='orphaned' AND failed_terminal IS NULL)
 AND NOT EXISTS(SELECT 1 FROM request_metering_facts WHERE id=$1)
 AND NOT EXISTS(SELECT 1 FROM request_settlements WHERE request_id=$1)`, overflow).Scan(&unresolved))
	if !unresolved {
		t.Fatalf("expected only overflow intent %s to remain for reconciliation", overflow)
	}
}
