package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestTerminalPersistence(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) { checkPersistence(t, testutil.SQLite(t), true) })
}

func TestPostgresTerminalPersistence(t *testing.T) {
	t.Parallel()
	checkPersistence(t, testutil.Postgres(t), false)
}

func execFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func seedTerminal(t *testing.T, db *sql.DB) Event {
	t.Helper()
	now := time.Now().UTC()
	ttft := 100
	e := Event{
		ID: uuid.NewString(), UserID: uuid.NewString(), APIKeyID: uuid.NewString(), ModelID: uuid.NewString(),
		Operation: "responses", ClientModel: "client", ResponseModel: "actual", RequestedServiceTier: "default", ServiceTier: "priority",
		StartedAt: now, CompletedAt: now.Add(time.Second), TotalDurationMS: 1000, TTFTMS: &ttft, StatusCode: 200, Outcome: "succeeded",
		Usage:           &Usage{InputTokens: 1, OutputTokens: 1},
		Price:           &Price{Currency: "USD", UnitTokens: 1, EffectiveAt: now, InputUnitPrice: "0.1", OutputUnitPrice: "0.00000001", CachedInputUnitPrice: "0", CacheWriteUnitPrice: "0"},
		UpstreamOutcome: "completed", DeliveryOutcome: "delivered", UsageState: "final",
	}
	execFixture(t, db, `INSERT INTO users(id,display_name,balance_amount) VALUES($1,'example','9999999999999999.99999999')`, e.UserID)
	execFixture(t, db, `INSERT INTO api_keys(id,user_id,name,secret_value,status) VALUES($1,$2,'example',$3,'active')`, e.APIKeyID, e.UserID, uuid.NewString())
	execFixture(t, db, `INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES($1,$2,'example',1,'0.1','0','0','0.00000001',$3)`, e.ModelID, uuid.NewString(), timestamp(now))
	return e
}

func checkPersistence(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	e := seedTerminal(t, db)
	e.UpstreamCredentialID, e.ProviderKind = uuid.NewString(), "codex"
	execFixture(t, db, `INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls) VALUES($1,'test','oauth','codex','["https://example.test"]')`, e.UpstreamCredentialID)
	e.AllowExtraCredits, e.ExpectedFundingSource = new(false), "subscription"
	e.ActualFundingSource, e.CreditsCost, e.CreditsUnit = "extra_credits", "9007199254740993.00000000000000001", "credits"
	var writer Pipeline
	check := func(query, want string, args ...any) {
		t.Helper()
		var actual string
		if err := db.QueryRowContext(ctx, query, args...).Scan(&actual); err != nil || actual != want {
			t.Fatalf("%s got %q want %q: %v", query, actual, want, err)
		}
	}
	persist := func(ev Event) {
		t.Helper()
		if err := writer.Persist(ctx, db, sqlite, ev); err != nil {
			t.Fatal(err)
		}
	}
	admit(t, db, sqlite, &e)
	results := make(chan error, 8)
	for range cap(results) {
		go func(ev Event) { results <- writer.Persist(ctx, db, sqlite, ev) }(e)
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	persist(e)
	if stats := writer.Stats(); stats != (Stats{Committed: 1, Available: true, Settled: 1}) {
		t.Fatalf("concurrent replays: %+v", stats)
	}
	check(`SELECT CAST(balance_amount AS TEXT) FROM users WHERE id=$1`, "9999999999999999.89999998", e.UserID)
	check(`SELECT CAST(quota_used_amount AS TEXT) FROM api_keys WHERE id=$1`, "0.10000001", e.APIKeyID)
	check(`SELECT count(*) FROM request_settlements WHERE request_id=$1`, "1", e.ID)
	changed := e
	changed.BillableAmount = "1"
	if err := writer.Persist(ctx, db, sqlite, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("fact conflict: %v", err)
	}
	changed = e
	changed.ResponseModel = "altered"
	faultCheck(t, changed.Meter())
	if err := writer.Persist(ctx, db, sqlite, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("projection conflict: %v", err)
	}
	unknown := e
	unknown.ID = uuid.NewString()
	unknown.UsageState = "missing"
	unknown.Usage = nil
	admit(t, db, sqlite, &unknown)
	persist(unknown)
	check(`SELECT amount_state FROM request_metering_facts WHERE id=$1`, "unknown", unknown.ID)
	check(`SELECT count(*) FROM request_settlements WHERE request_id=$1`, "0", unknown.ID)
	cancelled := e
	cancelled.ID = uuid.NewString()
	cancelled.Outcome = "cancelled"
	cancelled.Price = nil
	cancelled.Usage = nil
	cancelled.UsageState = "missing"
	admit(t, db, sqlite, &cancelled)
	persist(cancelled)
	check(`SELECT amount_state FROM request_metering_facts WHERE id=$1`, "zero_by_policy", cancelled.ID)
	check(`SELECT count(*) FROM request_settlements WHERE request_id=$1 AND cost_amount='0'`, "1", cancelled.ID)
	e.ID = uuid.NewString()
	admit(t, db, sqlite, &e)
	persist(e)
	changed = e
	changed.ResponseModel = "changed-before-projection"
	faultCheck(t, changed.Meter())
	if err := writer.Persist(ctx, db, sqlite, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("staged conflict: %v", err)
	}
	persist(e)
	check(`SELECT CAST(quota_used_amount AS TEXT) FROM api_keys WHERE id=$1`, "0.20000002", e.APIKeyID)
	if stats := writer.Stats(); stats != (Stats{Committed: 4, Available: true, Settled: 3}) {
		t.Fatalf("replay, conflicts and recovery: %+v", stats)
	}
	if sqlite {
		checkRollback(t, db, e)
	}
	check(`SELECT count(*) FROM request_logs`, "0")
	invalid := e
	invalid.ID = uuid.NewString()
	invalid.UpstreamModel = strings.Repeat("x", 301)
	admit(t, db, sqlite, &invalid)
	if err := writer.Finish(ctx, db, sqlite, invalid); err == nil {
		t.Fatal("accepted overlong model")
	}
	check(`SELECT count(*) FROM request_intents WHERE id=$1 AND failure_code='reconcile' AND failed_terminal IS NOT NULL`, "1", invalid.ID)
	check(`SELECT count(*) FROM request_metering_facts WHERE id=$1`, "0", invalid.ID)
	var restarted Pipeline
	faultCheck(t, restarted.Start(ctx, db, sqlite))
	check(`SELECT count(*) FROM request_intents WHERE id=$1 AND failure_code='reconcile' AND failed_terminal IS NOT NULL`, "1", invalid.ID)
	conflict := func(other Event) {
		t.Helper()
		faultCheck(t, other.Meter())
		if err := restarted.Finish(ctx, db, sqlite, other); !errors.Is(err, ErrConflict) {
			t.Errorf("expected conflict, got %v", err)
		}
		faultCheck(t, restarted.Retry(ctx, db, sqlite))
	}
	replacement := e
	replacement.ID = invalid.ID
	conflict(replacement)
	original, err := json.Marshal(invalid)
	faultCheck(t, err)
	check(`SELECT count(*) FROM request_intents WHERE id=$1 AND failed_terminal=$2`, "1", invalid.ID, original)
	check(`SELECT count(*) FROM request_settlements WHERE request_id=$1`, "0", invalid.ID)
	invalid.ID = e.ID
	conflict(invalid)
	mismatch := e
	mismatch.ID = uuid.NewString()
	admit(t, db, sqlite, &mismatch)
	mismatch.ClientModel = "other"
	conflict(mismatch)
	check(`SELECT client_model FROM request_intents WHERE id=$1 AND failure_code='reconcile'`, e.ClientModel, mismatch.ID)
	good := e
	good.ID = uuid.NewString()
	faultCheck(t, good.Meter())
	faultCheck(t, writer.Admit(ctx, db, sqlite, good))
	faultCheck(t, writer.Finish(ctx, db, sqlite, good))
	check(`SELECT count(*) FROM request_settlements WHERE request_id=$1`, "1", good.ID)
}

func checkRollback(t *testing.T, db *sql.DB, e Event) {
	ctx := t.Context()
	e.ID = uuid.NewString()
	if _, err := db.Exec(`CREATE TRIGGER fail_update BEFORE UPDATE ON api_keys BEGIN SELECT RAISE(ABORT,'injected fault'); END`); err != nil {
		t.Fatal(err)
	}
	admit(t, db, true, &e)
	var writer Pipeline
	if err := writer.Finish(ctx, db, true, e); err == nil {
		t.Fatal("failed debit was acknowledged")
	}
	var balance string
	var pending, receipts, logs int
	if err := db.QueryRow(`SELECT balance_amount,(SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_settlements),(SELECT count(*) FROM request_logs) FROM users WHERE id=$1`, e.UserID).Scan(&balance, &pending, &receipts, &logs); err != nil || balance != "9999999999999999.79999997" || pending != 1 || receipts != 3 || logs != 0 {
		t.Fatal(err, balance, pending, receipts, logs)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_update`); err != nil {
		t.Fatal(err)
	}
	changed := e
	changed.Usage = &Usage{InputTokens: 100, OutputTokens: 1}
	faultCheck(t, changed.Meter())
	if err := writer.Finish(ctx, db, true, changed); !errors.Is(err, ErrConflict) || writer.Stats().Pending != 1 {
		t.Fatal(err, writer.Stats())
	}
	if err := writer.retryDue(ctx, db, true, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT balance_amount FROM users WHERE id=$1`, e.UserID).Scan(&balance); err != nil || balance != "9999999999999999.69999996" {
		t.Fatal(balance, err)
	}
}
