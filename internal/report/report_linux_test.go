package report

import (
	"database/sql"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestReports(t *testing.T) {
	checkReports(t, testutil.SQLite(t), true)
}

func TestReportsPostgres(t *testing.T) {
	checkReports(t, testutil.Postgres(t), false)
}

func TestChannelStatusUsesTargetOperation(t *testing.T) {
	db, dsn := testutil.ParityDB(t, "https://example.test/v1", "chat_completion")
	sqlite := strings.HasPrefix(dsn, "sqlite:")
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	if _, err := db.Exec(`UPDATE channel_capabilities SET status_statistics_enabled=TRUE,updated_at=` + now + ` WHERE operation='responses'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO request_logs(id,user_id,api_key_id,channel_id,channel_group_id,started_at,completed_at,api_format,client_model,api_operation,target_operation,outcome)
 SELECT $1,k.user_id,k.id,c.id,ch.group_id,$2,$2,'open_ai_chat_completions','upstream-alias','chat_completion','responses','succeeded'
 FROM channel_capabilities c JOIN upstream_channels ch ON ch.id=c.channel_id CROSS JOIN api_keys k WHERE c.operation='responses' AND k.name='parity'`, uuid.NewString(), stamp(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	result, err := (service{db, sqlite}).status(query{Request: httptest.NewRequest("GET", "/", nil)})
	if err != nil {
		t.Fatal(err)
	}
	models := result.(object)["models"].([]object)
	if len(models) != 1 || models[0]["api_format"] != "open_ai_responses" || models[0]["request_count"] != int64(1) {
		t.Fatal(models)
	}
}

func checkReports(t *testing.T, db *sql.DB, sqlite bool) {
	id, key := uuid.NewString(), uuid.NewString()
	now := time.Now().UTC().Add(-time.Minute)
	if _, err := db.Exec(`INSERT INTO users(id,display_name) VALUES($1,'owner')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status) VALUES($1,$2,'key',$3,'active')`, key, id, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	e := ledger.Event{UserID: id, APIKeyID: key, Operation: "chat_completion", TargetOperation: "responses", Dispatch: "ws_full", Outcome: "failed", ClientModel: "model", StartedAt: now, CompletedAt: now, StatusCode: 503}
	e.UpstreamOutcome, e.DeliveryOutcome, e.UsageState, e.UpstreamStatusCode = "failed", "delivered", "missing", 503
	e.ProviderKind, e.AllowExtraCredits, e.ExpectedFundingSource = "codex", new(true), "extra_credits"
	var pipeline ledger.Pipeline
	logs := requestlog.New(db, sqlite, &pipeline)
	for range 2 {
		e.ID = uuid.NewString()
		if err := e.Meter(); err != nil {
			t.Fatal(err)
		}
		if err := pipeline.Admit(t.Context(), db, sqlite, e); err != nil {
			t.Fatal(err)
		}
		if err := pipeline.Persist(t.Context(), db, sqlite, e); err != nil {
			t.Fatal(err)
		}
		logs.TryEnqueue(requestlog.NewEntry(e, requestlog.Client{}))
	}
	logs.Drain(t.Context())
	p := auth.Principal{UserID: id, Role: "user"}
	m := http.NewServeMux()
	register(m, func(r *http.Request) (auth.Principal, error) { return p, nil }, service{db, sqlite})
	get := func(path string, status int) object {
		t.Helper()
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", "/console/v1/"+path, nil))
		var out object
		if w.Code != status || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %d %s %s", path, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
		return out
	}
	for _, path := range []string{"request-logs", "request-logs/" + e.ID, "audit-logs", "system/statistics/costs"} {
		get(path, 403)
	}
	get("statistics/channel-group-status", 200)
	get("statistics/spend-leaderboard", 200)
	get("statistics/spend-leaderboard?period=week&period_start=2026-12-01", 422)
	get("statistics/costs?user_id="+id, 422)
	get("statistics/costs/summary?started_after="+stamp(now.Add(-time.Second))+"&started_before="+stamp(now.Add(time.Second)), 200)
	v := get("statistics/costs", 200)
	if v["summary"].(object)["request_count"] != float64(2) || len(v["channels"].([]any)) != 0 {
		t.Fatal(v)
	}
	p.UserID = uuid.NewString()
	p.Role = "admin"
	if get("statistics/costs", 200)["summary"].(object)["request_count"] != float64(0) {
		t.Fatal("owner scope bypassed")
	}
	get("system/statistics/costs", 200)
	get("audit-logs?q=test", 200)
	for _, path := range []string{
		"request-logs?unknown=1",
		"request-logs?model=%zz",
		"request-logs?limit=1&limit=2",
		"request-logs?limit=abc",
		"request-logs/" + e.ID + "?limit=1",
		"audit-logs?q=a&q=b",
		"statistics/channel-group-status?unknown=1",
		"statistics/spend-leaderboard?limit=%zz",
		"statistics/costs?started_after=bad",
		"statistics/costs/summary",
		"statistics/costs/summary?started_after=2026-01-01T00:00:00Z&started_before=2026-01-02T00:00:00Z&unknown=1",
		"system/statistics/costs?user_id=bad",
	} {
		if got := get(path, 422); got["error"] != "invalid query" {
			t.Fatalf("%s: %v", path, got)
		}
	}
	if got := get("request-logs?outcome=bad", 422); got["error"] != "validation failed" {
		t.Fatal(got)
	}
	get("request-logs?model=", 422)
	get("request-logs?started_after=2026-01-01T00:00:00Z&started_before=2025-01-01T00:00:00Z", 422)
	log := get("request-logs/"+e.ID, 200)
	if log["api_operation"] != "chat_completion" || log["target_operation"] != "responses" || log["dispatch"] != "ws_full" {
		t.Fatal(log)
	}
	if log["upstream_outcome"] != "failed" || log["delivery_outcome"] != "delivered" || log["usage_state"] != "missing" || log["upstream_status_code"] != float64(503) {
		t.Fatal(log)
	}
	charged, ok := log["charged_amount"].(string)
	decimal := regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	amount, parsed := new(big.Rat).SetString(charged)
	if !ok || !decimal.MatchString(charged) || !parsed || amount.Sign() != 0 {
		t.Fatalf("expected a zero decimal string, got %#v", log["charged_amount"])
	}
	if log["provider_kind"] != "codex" || log["allow_extra_credits"] != true || log["expected_funding_source"] != "extra_credits" {
		t.Fatal(log)
	}
	for _, key := range []string{"actual_funding_source", "credits_cost", "credits_unit", "calculated_amount"} {
		if v, ok := log[key]; !ok || v != nil {
			t.Fatalf("expected unknown %s: %v", key, log)
		}
	}
	page := get("request-logs?limit=1", 200)
	cursor := page["next_cursor"].(string)
	next := get("request-logs?cursor="+cursor, 200)
	if len(next["items"].([]any)) != 1 || next["next_cursor"] != nil {
		t.Fatal(next)
	}
	get("request-logs?cursor="+cursor+"&model=other", 422)

	for _, state := range []string{"partial", "final"} {
		for range 2 {
			e := ledger.Event{ID: uuid.NewString(), UserID: id, APIKeyID: key, Operation: "responses", Outcome: "succeeded", DeliveryOutcome: "delivered", UpstreamOutcome: "completed", ClientModel: state, StartedAt: now, CompletedAt: now, StatusCode: 200, UsageState: state, Usage: &ledger.Usage{InputTokens: 9223372036854775807, OutputTokens: 1}}
			if err := e.Meter(); err != nil {
				t.Fatal(err)
			}
			if err := pipeline.Admit(t.Context(), db, sqlite, e); err != nil {
				t.Fatal(err)
			}
			if err := pipeline.Persist(t.Context(), db, sqlite, e); err != nil {
				t.Fatal(err)
			}
		}
	}
	stats := get("system/statistics/costs", 200)
	summary := stats["summary"].(object)
	if summary["request_count"] != float64(6) || summary["total_tokens"] != float64(9223372036854775807) || summary["output_tokens"] != float64(2) || summary["average_tpm"].(float64) <= 0 {
		t.Fatal(summary)
	}
}
