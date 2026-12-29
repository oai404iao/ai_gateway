package ledger

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestUndispatchedRecovery(t *testing.T) {
	t.Parallel()
	t.Run("SQLite", func(t *testing.T) {
		checkUndispatchedRecovery(t, testutil.SQLite(t), true)
	})
	t.Run("Postgres", func(t *testing.T) { checkUndispatchedRecovery(t, testutil.Postgres(t), false) })
}

func checkUndispatchedRecovery(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	seed := seedTerminal(t, db)
	rejected := Event{ID: uuid.NewString(), UserID: seed.UserID, APIKeyID: seed.APIKeyID, Operation: "responses", ClientModel: "unknown", StartedAt: seed.StartedAt, CompletedAt: seed.CompletedAt, Outcome: "rejected", StatusCode: 404, ErrorCode: "model_not_found"}
	failed := rejected
	failed.ID, failed.ModelID, failed.ClientModel = uuid.NewString(), seed.ModelID, seed.ClientModel
	failed.StatusCode, failed.Outcome, failed.ErrorCode = 503, "failed", "no_healthy_channel"
	var p Pipeline
	for _, ev := range []Event{rejected, failed} {
		ev.UsageState = "missing"
		ev.UpstreamOutcome = "not_started"
		ev.DeliveryOutcome = "not_committed"
		admit(t, db, sqlite, &ev)
		faultCheck(t, p.Persist(ctx, db, sqlite, ev))
	}
	var ok bool
	faultCheck(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_logs)=0
 AND (SELECT count(*) FROM request_metering_facts)=2
 AND (SELECT count(*) FROM request_settlements)=1
 AND NOT EXISTS(SELECT 1 FROM request_intents)

 AND EXISTS(SELECT 1 FROM request_metering_facts f
 WHERE f.id=$1 AND f.outcome='rejected' AND f.cost_amount IS NULL AND f.amount_state='not_applicable')
 AND EXISTS(SELECT 1 FROM request_metering_facts f JOIN request_settlements r ON r.request_id=f.id
 WHERE f.id=$2 AND f.outcome='failed' AND f.cost_amount='0' AND f.amount_state='zero_by_policy' AND r.cost_amount='0' AND r.currency IS NULL)
 AND NOT EXISTS(SELECT 1 FROM request_metering_facts WHERE price_unit_tokens IS NOT NULL OR input_tokens IS NOT NULL OR output_tokens IS NOT NULL)
 AND EXISTS(SELECT 1 FROM users u JOIN api_keys k ON k.user_id=u.id WHERE k.id=$3 AND u.balance_amount='9999999999999999.99999999' AND k.quota_used_amount='0')`, rejected.ID, failed.ID, seed.APIKeyID).Scan(&ok))
	if !ok {
		t.Fatal("undispatched recovery changed balances, duplicated charges or failed to retire a terminal")
	}
}
