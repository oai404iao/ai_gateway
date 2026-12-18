package report

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestReports(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	checkReports(t, "sqlite://"+filepath.Join(dir, "db"), true)
}

func checkReports(t *testing.T, dsn string, sqlite bool) {
	db, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, key := uuid.NewString(), uuid.NewString()
	now := time.Now().UTC().Add(-time.Minute)
	if _, err = db.Exec(`INSERT INTO users(id,display_name) VALUES($1,'owner')`, id); err != nil {
		t.Fatal(err)
	}
	perm := `'["proxy"]'`
	if !sqlite {
		perm = `ARRAY['proxy']::text[]`
	}
	if _, err = db.Exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions) VALUES($1,$2,'key',$3,'active',`+perm+`)`, key, id, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	e := ledger.Event{UserID: id, APIKeyID: key, Operation: "responses", Outcome: "cancelled", ClientModel: "model", StartedAt: now, CompletedAt: now, StatusCode: 200}
	for range 2 {
		e.ID = uuid.NewString()
		if err = ledger.Persist(t.Context(), db, sqlite, e); err != nil {
			t.Fatal(err)
		}
	}
	p := auth.Principal{UserID: id, Role: "user"}
	m := http.NewServeMux()
	register(m, func(r *http.Request) (auth.Principal, error) { return p, nil }, service{db, sqlite})
	get := func(path string, status int) object {
		t.Helper()
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", "/console/v1/"+path, nil))
		var out object
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %d %s", path, w.Code, w.Body.String())
		}
		return out
	}
	for _, path := range []string{"request-logs", "request-logs/" + e.ID, "audit-logs", "system/statistics/costs"} {
		get(path, 403)
	}
	get("statistics/channel-group-status", 200)
	get("statistics/spend-leaderboard", 200)
	get("statistics/spend-leaderboard?period=week&period_start=2026-12-01", 422)
	get("statistics/costs?user_id="+id, 400)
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
	get("request-logs?outcome=bad", 422)
	get("request-logs?model=", 422)
	get("request-logs?started_after=2026-01-01T00:00:00Z&started_before=2025-01-01T00:00:00Z", 422)
	get("request-logs/"+e.ID, 200)
	page := get("request-logs?limit=1", 200)
	cursor := page["next_cursor"].(string)
	next := get("request-logs?cursor="+cursor, 200)
	if len(next["items"].([]any)) != 1 || next["next_cursor"] != nil {
		t.Fatal(next)
	}
	get("request-logs?cursor="+cursor+"&model=other", 422)
}
