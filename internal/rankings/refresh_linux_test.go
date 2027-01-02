package rankings

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	sqlite "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestSQLite(t *testing.T) {
	checkRankings(t, testutil.SQLite(t), true)
}

func TestSQLiteAdmissionDuringRefresh(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "gateway.db")
	started := make(chan context.Context, 1)
	var pause sync.Once
	sqlite.AutoExtension(func(c *sqlite.Conn) error {
		if c.Filename("main").String() != path {
			return nil
		}
		return c.CreateFunction("test_cost", 0, sqlite.INNOCUOUS, func(result sqlite.Context, _ ...sqlite.Value) {
			pause.Do(func() {
				ctx := c.GetInterrupt()
				started <- ctx
				<-ctx.Done()
			})
			result.ResultText("1")
		})
	})
	db, err := store.Open(t.Context(), "sqlite://"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := ledger.Event{ID: uuid.NewString(), UserID: uuid.NewString(), APIKeyID: uuid.NewString(), StartedAt: time.Now(), Operation: "responses", ClientModel: "test"}
	if _, err := db.Exec(`INSERT INTO users(id,display_name) VALUES(?, 'test')`, e.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status) VALUES(?,?,'key',?,'active')`, e.APIKeyID, e.UserID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE request_metering_facts RENAME TO facts;
 CREATE VIEW request_metering_facts AS SELECT 'client' AS request_source,ag_now() AS started_at,id AS user_id,
 test_cost() AS cost_amount,'final' AS usage_state,1 AS input_tokens,0 AS output_tokens FROM users`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Refresh(ctx, db, true, e.StartedAt) }()
	select {
	case scan := <-started:
		if _, ok := scan.Deadline(); !ok {
			t.Error("refresh has no deadline")
		}
	case err := <-done:
		t.Fatalf("refresh ended before reading facts: %v", err)
	}
	var p ledger.Pipeline
	if err := p.Admit(ctx, db, true, e); err != nil {
		t.Errorf("admit during refresh: %v", err)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("canceled refresh succeeded")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM spend_leaderboard_periods`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("canceled refresh published %d periods: %v", n, err)
	}
	if err := Refresh(t.Context(), db, true, e.StartedAt); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM spend_leaderboard_entries WHERE cost_amount='1'`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("published %d entries: %v", n, err)
	}
}

func TestSQLitePublicationCommitDeadline(t *testing.T) {
	db := testutil.SQLite(t)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var deadline time.Time
	err = conn.Raw(func(c any) error {
		raw := c.(driver.Conn).Raw()
		raw.CommitHook(func() bool {
			deadline, _ = raw.GetInterrupt().Deadline()
			return true
		})
		return nil
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := Refresh(t.Context(), db, true, now); err != nil {
		t.Fatal(err)
	}
	if !deadline.After(now) || time.Until(deadline) > time.Second {
		t.Fatalf("SQLite COMMIT deadline = %v, want the one-second publication deadline", deadline)
	}
}

func TestSQLitePublicationTimeout(t *testing.T) {
	db := testutil.SQLite(t)
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	if err := Refresh(t.Context(), db, true, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER slow_publish AFTER INSERT ON spend_leaderboard_periods BEGIN
 SELECT max(n) FROM (WITH RECURSIVE slow(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM slow) SELECT n FROM slow);
 END`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := Refresh(ctx, db, true, now.AddDate(1, 0, 0)); !errors.Is(err, sqlite.INTERRUPT) || ctx.Err() != nil {
		t.Fatalf("publication did not stop before admission deadline: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM spend_leaderboard_periods`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("after interrupted publish: %d periods, %v", n, err)
	}
}

func TestPostgres(t *testing.T) {
	checkRankings(t, testutil.Postgres(t), false)
}

func checkRankings(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query, want string) {
		t.Helper()
		var actual string
		if err := db.QueryRowContext(ctx, query).Scan(&actual); err != nil || actual != want {
			t.Fatalf("%s: got %s, want %s, err %v", query, actual, want, err)
		}
	}
	refresh := func() {
		t.Helper()
		if err := Refresh(ctx, db, sqlite, now); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	check(`SELECT count(*) FROM spend_leaderboard_periods WHERE period_start='2026-06-01' AND total_cost_amount='0'`, "3")
	users := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	keys := make([]string, len(users))
	for i, id := range users {
		keys[i] = uuid.NewString()
		exec(`INSERT INTO users(id,display_name) VALUES($1,$2)`, id, id)
		exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status) VALUES($1,$2,'key',$3,'active')`, keys[i], id, uuid.NewString())
	}
	model := uuid.NewString()
	exec(`INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES($1,$2,'example',1,'1','0','0','0',$3)`, model, uuid.NewString(), "2026-01-01T00:00:00.000000Z")
	tokens, state := int64(3), "final"
	add := func(i int, stamp, source string, amount any) {
		t.Helper()
		exec(`INSERT INTO request_metering_facts(id,user_id,api_key_id,started_at,completed_at,request_source,api_format,api_operation,request_protocol,client_model,outcome,model_id,currency,price_unit_tokens,price_effective_at,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,input_tokens,output_tokens,cost_amount,peak_pricing,usage_state)
 VALUES($1,$2,$3,$4,$4,$5,'open_ai_responses','responses','sse','a','succeeded',$6,'USD',1,$4,'1','0','0','0',$7,2,$8,false,$9)`, uuid.NewString(), users[i], keys[i], stamp, source, model, tokens, amount, state)
	}
	const instant = "2026-05-31T16:00:00.000000Z"
	add(0, "2026-05-31T15:59:59.999999Z", "client", "0.00000001")
	add(0, instant, "client", "900719925474099.00000001")
	add(1, instant, "client", "900719925474099.00000002")
	add(0, instant, "client", nil)
	add(2, instant, "client", nil)
	add(3, instant, "scheduled_test", "9")
	refresh()
	refresh()
	check(`SELECT count(*) FROM spend_leaderboard_periods`, "6")
	check(`SELECT count(*) FROM spend_leaderboard_periods WHERE total_cost_amount='1801439850948198.00000003' AND period_start='2026-06-01'`, "3")
	check(`SELECT count(*) FROM spend_leaderboard_entries WHERE period_start='2026-06-01'`, "6")
	check(`SELECT CAST(user_id AS TEXT) FROM spend_leaderboard_entries WHERE period='day' AND period_start='2026-06-01' AND rank=1`, users[1])
	check(`SELECT count(*) FROM spend_leaderboard_entries WHERE rank=2 AND request_count=2 AND priced_request_count=1 AND total_tokens=10`, "3")
	check(`SELECT CAST(period_end AS TEXT) FROM spend_leaderboard_periods WHERE period='week' AND period_start='2026-06-01'`, "2026-06-08")
	add(0, instant, "client", "0.00000001")
	refresh()
	check(`SELECT CAST(user_id AS TEXT) FROM spend_leaderboard_entries WHERE period='day' AND period_start='2026-06-01' AND rank=1`, users[0])
	tokens, state = 9223372036854775807, "partial"
	for range 2 {
		add(0, instant, "client", nil)
	}
	state = "final"
	for range 2 {
		add(1, instant, "client", nil)
	}
	refresh()
	check(`SELECT count(*) FROM spend_leaderboard_entries WHERE request_count=5 AND total_tokens=15`, "3")
	check(`SELECT count(*) FROM spend_leaderboard_entries WHERE request_count=3 AND total_tokens=9223372036854775807`, "3")
	add(1, instant, "client", "9999999999999999")
	if err := Refresh(ctx, db, sqlite, now.AddDate(1, 0, 0)); err == nil {
		t.Fatal("unrepresentable total accepted")
	}
	check(`SELECT count(*) FROM spend_leaderboard_periods`, "6")
	check(`SELECT count(*) FROM spend_leaderboard_periods WHERE total_cost_amount='1801439850948198.00000004'`, "3")
}
