package rankings

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestSQLite(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	checkRankings(t, "sqlite://"+filepath.Join(dir, "db"), true)
}

func TestPostgres(t *testing.T) {
	raw := os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES")
	if raw == "" {
		t.Skip("requires disposable local PostgreSQL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Path != "/postgres" || u.RawQuery != "sslmode=disable" {
		t.Fatal("expected postgres://user@127.0.0.1:port/postgres?sslmode=disable")
	}
	admin, err := sql.Open("pgx", raw)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := "rankings_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
	}()
	u.Path = "/" + name
	checkRankings(t, u.String(), false)
}

func checkRankings(t *testing.T, dsn string, sqlite bool) {
	ctx := t.Context()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
	perm := `'["proxy"]'`
	if !sqlite {
		perm = `ARRAY['proxy']::text[]`
	}
	for i, id := range users {
		keys[i] = uuid.NewString()
		exec(`INSERT INTO users(id,display_name) VALUES($1,$2)`, id, id)
		exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions) VALUES($1,$2,'key',$3,'active',`+perm+`)`, keys[i], id, uuid.NewString())
	}
	model := uuid.NewString()
	exec(`INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES($1,$2,'example',1,'1','0','0','0',$3)`, model, uuid.NewString(), "2026-01-01T00:00:00.000000Z")
	add := func(i int, stamp, source string, amount any) {
		t.Helper()
		exec(`INSERT INTO request_metering_facts(id,user_id,api_key_id,started_at,completed_at,request_source,api_format,api_operation,request_protocol,client_model,outcome,model_id,currency,price_unit_tokens,price_effective_at,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,input_tokens,output_tokens,cost_amount,peak_pricing)
 VALUES($1,$2,$3,$4,$4,$5,'open_ai_responses','responses','sse','a','succeeded',$6,'USD',1,$4,'1','0','0','0',3,2,$7,false)`, uuid.NewString(), users[i], keys[i], stamp, source, model, amount)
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
	add(1, instant, "client", "9999999999999999")
	if err := Refresh(ctx, db, sqlite, now.AddDate(1, 0, 0)); err == nil {
		t.Fatal("unrepresentable total accepted")
	}
	check(`SELECT count(*) FROM spend_leaderboard_periods`, "6")
	check(`SELECT count(*) FROM spend_leaderboard_periods WHERE total_cost_amount='1801439850948198.00000004'`, "3")
}
