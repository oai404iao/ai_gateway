package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestUndispatchedRecovery(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		dir := t.TempDir()
		faultCheck(t, os.Chmod(dir, 0700))
		checkUndispatchedRecovery(t, "sqlite://"+filepath.Join(dir, "ledger.db"), true)
	})
	t.Run("Postgres", func(t *testing.T) { checkUndispatchedRecovery(t, postgresFixture(t), false) })
}

func checkUndispatchedRecovery(t *testing.T, dsn string, sqlite bool) {
	ctx := t.Context()
	db, j := openCrashFixture(t, dsn, t.TempDir(), sqlite)
	seed := seedTerminal(t, db, sqlite)
	rejected := Event{ID: uuid.NewString(), UserID: seed.UserID, APIKeyID: seed.APIKeyID, Operation: "responses", ClientModel: "unknown", StartedAt: seed.StartedAt, CompletedAt: seed.CompletedAt, Outcome: "rejected", StatusCode: 404, ErrorCode: "model_not_found"}
	failed := rejected
	failed.ID, failed.ModelID, failed.ClientModel = uuid.NewString(), seed.ModelID, seed.ClientModel
	failed.StatusCode, failed.Outcome, failed.ErrorCode = 503, "failed", "no_healthy_channel"
	if sqlite {
		execFixture(t, db, `CREATE TRIGGER fail_projection BEFORE INSERT ON request_logs BEGIN SELECT RAISE(ABORT,'projection unavailable'); END`)
	} else {
		execFixture(t, db, `CREATE FUNCTION fail_projection() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'projection unavailable'; END $$;
        CREATE TRIGGER fail_projection BEFORE INSERT ON request_logs FOR EACH ROW EXECUTE FUNCTION fail_projection()`)
	}
	for _, ev := range []Event{rejected, failed} {
		queueTerminal(t, j, ev)
		if err := Persist(ctx, db, sqlite, ev); err == nil {
			t.Fatal("projection fault was ignored")
		}
	}
	var staged int
	faultCheck(t, db.QueryRow(`SELECT count(*) FROM request_log_ingest`).Scan(&staged))
	if staged != 2 {
		t.Fatalf("staged %d requests, want 2", staged)
	}
	if sqlite {
		execFixture(t, db, "DROP TRIGGER fail_projection")
	} else {
		execFixture(t, db, "DROP TRIGGER fail_projection ON request_logs")
	}
	faultCheck(t, Recover(ctx, db, sqlite))
	var projected int
	faultCheck(t, db.QueryRow(`SELECT count(*) FROM request_logs`).Scan(&projected))
	if projected != 2 {
		t.Fatalf("recovered %d requests, want 2", projected)
	}
	faultCheck(t, j.Replay(func(_ string, b []byte) error {
		var ev Event
		if err := json.Unmarshal(b, &ev); err != nil {
			return err
		}
		return Persist(ctx, db, sqlite, ev)
	}))
	faultCheck(t, Recover(ctx, db, sqlite))
	var ok bool
	faultCheck(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_logs)=2
 AND (SELECT count(*) FROM request_metering_facts)=2
 AND (SELECT count(*) FROM request_settlements)=1
 AND NOT EXISTS(SELECT 1 FROM request_settlement_pending)
 AND NOT EXISTS(SELECT 1 FROM request_log_ingest)
 AND EXISTS(SELECT 1 FROM request_logs l JOIN request_metering_facts f USING(id)
 WHERE l.id=$1 AND l.outcome='rejected' AND l.cost_amount IS NULL AND f.amount_state='not_applicable')
 AND EXISTS(SELECT 1 FROM request_logs l JOIN request_metering_facts f USING(id) JOIN request_settlements r ON r.request_id=l.id
 WHERE l.id=$2 AND l.outcome='failed' AND l.cost_amount='0' AND f.amount_state='zero_by_policy' AND r.cost_amount='0' AND r.currency IS NULL)
 AND NOT EXISTS(SELECT 1 FROM request_metering_facts WHERE price_unit_tokens IS NOT NULL OR input_tokens IS NOT NULL OR output_tokens IS NOT NULL)
 AND EXISTS(SELECT 1 FROM users u JOIN api_keys k ON k.user_id=u.id WHERE k.id=$3 AND u.balance_amount='9999999999999999.99999999' AND k.quota_used_amount='0')`, rejected.ID, failed.ID, seed.APIKeyID).Scan(&ok))
	if !ok || j.Stats().PendingBytes != 0 {
		t.Fatal("undispatched recovery changed balances, duplicated charges or failed to retire a terminal")
	}
}
