package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	sqlite3 "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/oai404iao/ai_gateway/internal/journal"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func faultCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openCrashFixture(t *testing.T, url, dir string, sqlite bool) (*sql.DB, *journal.Journal) {
	t.Helper()
	db, err := store.Open(t.Context(), url)
	faultCheck(t, err)
	t.Cleanup(func() { faultCheck(t, db.Close()) })
	j, err := journal.Open(filepath.Join(dir, "spool"))
	faultCheck(t, err)
	t.Cleanup(func() { faultCheck(t, j.Close()) })
	identity := `SELECT database_id FROM public._gateway_journal_identity`
	if sqlite {
		identity = `SELECT database_id FROM _gateway_sqlite_identity`
	}
	var id string
	faultCheck(t, db.QueryRow(identity).Scan(&id))
	faultCheck(t, j.BindDatabase(id))
	return db, j
}

func queueTerminal(t *testing.T, j *journal.Journal, e Event) {
	t.Helper()
	payload, err := json.Marshal(e)
	faultCheck(t, err)
	faultCheck(t, j.Admit(e.ID, []byte("intent")))
	faultCheck(t, j.Finish(e.ID, payload))
}

func TestSQLiteCrashDuringReplay(t *testing.T) {
	if at := os.Getenv("GATEWAY_TEST_SQLITE_KILL_AT"); at != "" {
		syscall.Umask(0077)
		dir, err := os.Getwd()
		faultCheck(t, err)
		db, j := openCrashFixture(t, "sqlite://"+filepath.Join(dir, "ledger.db"), dir, true)
		e := seedTerminal(t, db, true)
		queueTerminal(t, j, e)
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
		faultCheck(t, j.Replay(func(string, []byte) error {
			if err := Persist(t.Context(), db, true, e); err != nil {
				return err
			}
			if at == "after-commit" {
				return syscall.Kill(os.Getpid(), syscall.SIGKILL)
			}
			return nil
		}))
		t.Fatal("missed crash point")
	}
	for _, tc := range []struct {
		at    string
		state ledgerState
	}{
		{"request_log_ingest", ledgerState{}},
		{"users", ledgerState{facts: 1, pending: 1, ingest: 1}},
		{"request_logs", ledgerState{facts: 1, receipts: 1, ingest: 1}},
		{"after-commit", ledgerState{facts: 1, receipts: 1, logs: 1}},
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
			db, j := openCrashFixture(t, "sqlite://"+filepath.Join(dir, "ledger.db"), dir, true)
			checkReplay(t, db, j, true, tc.state)
		})
	}
}

type ledgerState struct{ facts, pending, receipts, ingest, logs int }

func checkReplay(t *testing.T, db *sql.DB, j *journal.Journal, sqlite bool, before ledgerState) {
	t.Helper()
	check := func(want ledgerState) {
		t.Helper()
		var state ledgerState
		var balance, quota string
		faultCheck(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_metering_facts),(SELECT count(*) FROM request_settlement_pending),
   (SELECT count(*) FROM request_settlements),(SELECT count(*) FROM request_log_ingest),(SELECT count(*) FROM request_logs),
   CAST(u.balance_amount AS TEXT),CAST(k.quota_used_amount AS TEXT) FROM users u JOIN api_keys k ON k.user_id=u.id WHERE NOT k.is_system`).Scan(&state.facts, &state.pending, &state.receipts, &state.ingest, &state.logs, &balance, &quota))
		wantBalance, wantQuota := "9999999999999999.99999999", "0"
		if want.receipts == 1 {
			wantBalance, wantQuota = "9999999999999999.89999998", "0.10000001"
		}
		if state != want || balance != wantBalance || quota != wantQuota {
			t.Fatalf("state=%+v balance=%s used=%s, want %+v %s %s", state, balance, quota, want, wantBalance, wantQuota)
		}
	}
	check(before)
	faultCheck(t, Recover(t.Context(), db, sqlite))
	calls := 0
	faultCheck(t, j.Replay(func(id string, p []byte) error {
		var e Event
		if err := json.Unmarshal(p, &e); err != nil {
			return err
		}
		if e.ID != id {
			return fmt.Errorf("unexpected slot %s for %s", id, e.ID)
		}
		calls++
		return Persist(t.Context(), db, sqlite, e)
	}))
	if calls != 1 || len(j.Unresolved()) != 0 {
		t.Fatalf("redelivery count %d, unresolved %v", calls, j.Unresolved())
	}
	faultCheck(t, Recover(t.Context(), db, sqlite))
	faultCheck(t, j.Replay(func(string, []byte) error { return errors.New("slot was not retired") }))
	check(ledgerState{facts: 1, receipts: 1, logs: 1})
}

func TestPostgresDisconnectDuringReplay(t *testing.T) {
	db, j := openCrashFixture(t, postgresFixture(t), t.TempDir(), false)
	e := seedTerminal(t, db, false)
	queueTerminal(t, j, e)
	execFixture(t, db, `CREATE FUNCTION disconnect_projection() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
  PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NEW; END $$;
  CREATE TRIGGER disconnect_projection BEFORE INSERT ON request_logs FOR EACH ROW EXECUTE FUNCTION disconnect_projection()`)
	err := j.Replay(func(string, []byte) error { return Persist(t.Context(), db, false, e) })
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57P01" {
		t.Fatalf("expected PostgreSQL connection termination, got %v", err)
	}
	execFixture(t, db, "DROP TRIGGER disconnect_projection ON request_logs")
	checkReplay(t, db, j, false, ledgerState{facts: 1, receipts: 1, ingest: 1})
}
