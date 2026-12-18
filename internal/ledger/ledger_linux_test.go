package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestTerminalPersistence(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Run("sqlite", func(t *testing.T) { checkPersistence(t, "sqlite://"+filepath.Join(dir, "ledger.db"), true) })
}

func TestPostgresTerminalPersistence(t *testing.T) {
	checkPersistence(t, postgresFixture(t), false)
}

func postgresFixture(t *testing.T) string {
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
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	name := "ledger_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
	})
	u.Path = "/" + name
	return u.String()
}

func execFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func seedTerminal(t *testing.T, db *sql.DB, sqlite bool) Event {
	t.Helper()
	now := time.Now().UTC()
	ttft := 100
	e := Event{
		ID: uuid.NewString(), UserID: uuid.NewString(), APIKeyID: uuid.NewString(), ModelID: uuid.NewString(),
		Operation: "responses", ClientModel: "client", ResponseModel: "actual", RequestedServiceTier: "default", ServiceTier: "priority",
		StartedAt: now, CompletedAt: now.Add(time.Second), TotalDurationMS: 1000, TTFTMS: &ttft, StatusCode: 200, Outcome: "succeeded",
		Usage:      &Usage{InputTokens: 1, OutputTokens: 1},
		Price:      &Price{Currency: "USD", UnitTokens: 1, EffectiveAt: now, InputUnitPrice: "0.1", OutputUnitPrice: "0.00000001", CachedInputUnitPrice: "0", CacheWriteUnitPrice: "0"},
		CostAmount: "0.10000001",
	}
	execFixture(t, db, `INSERT INTO users(id,display_name,balance_amount) VALUES($1,'example','9999999999999999.99999999')`, e.UserID)
	permissions := `'["proxy"]'`
	if !sqlite {
		permissions = `ARRAY['proxy']::text[]`
	}
	execFixture(t, db, `INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions) VALUES($1,$2,'example',$3,'active',`+permissions+`)`, e.APIKeyID, e.UserID, uuid.NewString())
	execFixture(t, db, `INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES($1,$2,'example',1,'0.1','0','0','0.00000001',$3)`, e.ModelID, uuid.NewString(), timestamp(now))
	return e
}

func checkPersistence(t *testing.T, url string, sqlite bool) {
	ctx := t.Context()
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := seedTerminal(t, db, sqlite)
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
	if stats := writer.Stats(); stats != (Stats{Ingress: 1, Projected: 1, Settled: 1}) {
		t.Fatalf("concurrent replays: %+v", stats)
	}
	check(`SELECT CAST(balance_amount AS TEXT) FROM users WHERE id=$1`, "9999999999999999.89999998", e.UserID)
	check(`SELECT CAST(quota_used_amount AS TEXT) FROM api_keys WHERE id=$1`, "0.10000001", e.APIKeyID)
	check(`SELECT response_model||':'||requested_service_tier||':'||service_tier FROM request_logs WHERE id=$1`, "actual:default:priority", e.ID)
	check(`SELECT count(*) FROM request_settlements WHERE request_id=$1`, "1", e.ID)
	changed := e
	changed.CostAmount = "1"
	if err = writer.Persist(ctx, db, sqlite, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("fact conflict: %v", err)
	}
	changed = e
	changed.ResponseModel = "altered"
	if err = writer.Persist(ctx, db, sqlite, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("projection conflict: %v", err)
	}
	unknown := e
	unknown.ID = uuid.NewString()
	unknown.CostAmount = ""
	unknown.Usage = nil
	persist(unknown)
	check(`SELECT amount_state FROM request_metering_facts WHERE id=$1`, "unknown", unknown.ID)
	check(`SELECT count(*) FROM request_settlements WHERE request_id=$1`, "0", unknown.ID)
	cancelled := e
	cancelled.ID = uuid.NewString()
	cancelled.Outcome = "cancelled"
	cancelled.Price = nil
	cancelled.Usage = nil
	persist(cancelled)
	check(`SELECT amount_state FROM request_metering_facts WHERE id=$1`, "zero_by_policy", cancelled.ID)
	check(`SELECT count(*) FROM request_settlements WHERE request_id=$1 AND cost_amount='0'`, "1", cancelled.ID)
	e.ID = uuid.NewString()
	if err = e.normalize(); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.stage(ctx, db, sqlite, e, payload); err != nil {
		t.Fatal(err)
	}
	changed = e
	changed.ResponseModel = "changed-before-projection"
	if err = writer.Persist(ctx, db, sqlite, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("staged conflict: %v", err)
	}
	check(`SELECT count(*) FROM request_log_ingest WHERE request_log_id=$1`, "1", e.ID)
	check(`SELECT count(*) FROM request_settlement_pending WHERE request_id=$1`, "1", e.ID)
	if err = writer.Recover(ctx, db, sqlite); err != nil {
		t.Fatal(err)
	}
	persist(e)
	check(`SELECT count(*) FROM request_log_ingest WHERE request_log_id=$1`, "0", e.ID)
	check(`SELECT count(*) FROM request_settlement_pending WHERE request_id=$1`, "0", e.ID)
	check(`SELECT CAST(quota_used_amount AS TEXT) FROM api_keys WHERE id=$1`, "0.20000002", e.APIKeyID)
	if stats := writer.Stats(); stats != (Stats{Ingress: 4, Projected: 4, Settled: 3, IngressFailures: 2, ProjectionFailures: 1}) {
		t.Fatalf("replay, conflicts and recovery: %+v", stats)
	}
	if sqlite {
		checkRollback(t, db, e)
		e.ID = uuid.NewString()
		execFixture(t, db, `CREATE TRIGGER fail_projection BEFORE INSERT ON request_logs BEGIN SELECT RAISE(ABORT,'projection unavailable'); END`)
		if err := Persist(ctx, db, true, e); err == nil {
			t.Fatal("projection fault was ignored")
		}
		check(`SELECT count(*) FROM request_settlements WHERE request_id=$1`, "1", e.ID)
		check(`SELECT count(*) FROM request_log_ingest WHERE request_log_id=$1`, "1", e.ID)
		execFixture(t, db, `DROP TRIGGER fail_projection`)
		if err := Recover(ctx, db, true); err != nil {
			t.Fatal(err)
		}
		check(`SELECT count(*) FROM request_logs WHERE id=$1`, "1", e.ID)
		check(`SELECT count(*) FROM request_log_ingest WHERE request_log_id=$1`, "0", e.ID)
		check(`SELECT quota_used_amount FROM api_keys WHERE id=$1`, "0.40000004", e.APIKeyID)
	}
}

func checkRollback(t *testing.T, db *sql.DB, e Event) {
	ctx := t.Context()
	e.ID = uuid.NewString()
	if _, err := db.Exec(`CREATE TRIGGER fail_update BEFORE UPDATE ON api_keys BEGIN SELECT RAISE(ABORT,'injected fault'); END`); err != nil {
		t.Fatal(err)
	}
	if err := Persist(ctx, db, true, e); err == nil {
		t.Fatal("failed debit was acknowledged")
	}
	var balance string
	var pending, receipts, logs int
	if err := db.QueryRow(`SELECT balance_amount,(SELECT count(*) FROM request_settlement_pending),(SELECT count(*) FROM request_settlements),(SELECT count(*) FROM request_logs) FROM users WHERE id=$1`, e.UserID).Scan(&balance, &pending, &receipts, &logs); err != nil || balance != "9999999999999999.79999997" || pending != 1 || receipts != 3 || logs != 5 {
		t.Fatal(err, balance, pending, receipts, logs)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_update`); err != nil {
		t.Fatal(err)
	}
	if err := Recover(ctx, db, true); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT balance_amount FROM users WHERE id=$1`, e.UserID).Scan(&balance); err != nil || balance != "9999999999999999.69999996" {
		t.Fatal(balance, err)
	}
}
