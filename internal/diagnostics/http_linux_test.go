package diagnostics

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdminDiagnostics(t *testing.T) {
	testAdmin(t, testutil.SQLite(t), true)
}

func TestAdminDiagnosticsPostgres(t *testing.T) {
	testAdmin(t, testutil.Postgres(t), false)
}

func testAdmin(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	cfg := testutil.AuthConfig(t)
	must(t, auth.BootstrapAdmin(ctx, db, sqlite, "owner@example.test", "Owner", "test login credentials"))
	exec := func(q string, args ...any) { t.Helper(); _, err := db.Exec(q, args...); must(t, err) }
	user := uuid.NewString()
	exec(`INSERT INTO users(id,email,display_name,password_hash) SELECT $1,'user@example.test','User',password_hash FROM users WHERE role='admin'`, user)
	svc := testutil.Auth(t, db, sqlite, cfg)
	m := http.NewServeMux()
	svc.Register(m)
	s, err := New(t.TempDir(), 4096, 7)
	must(t, err)
	defer s.Close()
	s.Register(m, svc)
	call := func(method, path, token, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")

		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != status || status != 200 && strings.Contains(w.Body.String(), "SENSITIVE") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	login := func(name string) string {
		var res struct {
			Token string `json:"access_token"`
		}
		w := call("POST", "auth/login", "", fmt.Sprintf(`{"email":"%s@example.test","password":"test login credentials"}`, name), 200)
		must(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res.Token
	}
	admin, member := login("owner"), login("user")
	id := uuid.NewString()
	e := ledger.Event{ID: id, Operation: "responses", Protocol: "sse", Outcome: "failed", StatusCode: 502, ErrorCode: "upstream_body_error", ErrorSummary: "Bearer SENSITIVE\r\nprompt", ClientModel: "SENSITIVE"}
	c := s.Begin(Settings{Capture: true, MaxBody: 1024, Tail: 128}, e.Operation)
	c.Response(200, http.Header{"X-Trace": {"SENSITIVE"}}, true)
	c.Push([]byte("data: SENSITIVE\n\n"))
	must(t, s.RecordLifecycle(e, c, []byte(`{"input":"SENSITIVE"}`), upstream.Facts{TerminalFrame: "data: SENSITIVE"}, Lifecycle{}))
	path := "request-logs/" + id + "/diagnostics"
	call("GET", path, "", "", 401)
	call("GET", path, member, "", 403)
	w := call("GET", path, admin, "", 200)
	call("GET", "request-logs/"+uuid.NewString()+"/diagnostics", admin, "", 404)
	var v map[string]any
	must(t, json.Unmarshal(w.Body.Bytes(), &v))
	if v["request_id"] != id || v["trigger_kind"] != "stream_terminal_error" || v["request_body"] != `{"input":"SENSITIVE"}` || v["stream_tail"] != "data: SENSITIVE\n\n" || v["terminal_frame"] != "data: SENSITIVE" || v["client_model"] != "SENSITIVE" || v["upstream_headers"].([]any)[0].([]any)[1] != "SENSITIVE" {
		t.Fatal("missing raw diagnostics")
	}
	if len(v["lifecycle"].(map[string]any)["attempts"].([]any)) != 0 {
		t.Fatal("expected empty attempt list alongside raw diagnostics")
	}

	e.ID, e.ClientModel, e.Outcome = uuid.NewString(), "chat", "cancelled"
	path = "request-logs/" + e.ID + "/diagnostics"
	first, drain := 0, 17
	life := Lifecycle{TTFEMS: &first, DrainMS: &drain, DrainReason: "client_disconnected", UsageSource: "terminal"}
	start := time.Now().UTC()
	life.AddAttempt(AttemptSummary{Number: 1, ChannelID: "a", StartedAt: start, StatusCode: 503, RetryReason: "unavailable"})
	life.AddAttempt(AttemptSummary{Number: 2, ChannelID: "b", StartedAt: start, DispatchState: "responded", StatusCode: 200})
	must(t, s.RecordLifecycle(e, nil, []byte("SENSITIVE"), upstream.Facts{TerminalFrame: "SENSITIVE"}, life))
	call("GET", path, member, "", 403)
	w = call("GET", path, admin, "", 200)
	if strings.Contains(w.Body.String(), "SENSITIVE") {
		t.Fatal("summary exposed raw data")
	}
	var summary map[string]any
	must(t, json.Unmarshal(w.Body.Bytes(), &summary))
	l := summary["lifecycle"].(map[string]any)
	attempts := l["attempts"].([]any)
	if _, hasTTFT := l["ttft_ms"]; hasTTFT || l["ttfe_ms"] != float64(0) {
		t.Fatalf("expected absent TTFT and measured zero TTFE: %v", l)
	}
	if summary["trigger_kind"] != "lifecycle" || len(summary["upstream_headers"].([]any)) != 0 || l["drain_ms"] != float64(17) || l["drain_reason"] != "client_disconnected" || l["usage_source"] != "terminal" {
		t.Fatalf("unexpected lifecycle: %v", summary)
	}
	if len(attempts) != 2 || l["attempts_truncated"] != false || attempts[0].(map[string]any)["retry_reason"] != "unavailable" || attempts[1].(map[string]any)["channel_id"] != "b" || attempts[1].(map[string]any)["dispatch_state"] != "responded" {
		t.Fatalf("unexpected attempts: %v", attempts)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	pending := uuid.NewString()
	must(t, s.RecordLifecycle(ledger.Event{ID: pending}, nil, nil, upstream.Facts{}, Lifecycle{}))
	busy := func(t *testing.T, ctx context.Context, target string) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, "GET", "/console/v1/request-logs/"+target+"/diagnostics", nil)
		r.Header.Set("Authorization", "Bearer "+admin)
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { defer close(done); m.ServeHTTP(w, r) }()
		select {
		case <-done:
			if w.Code != 503 || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "SENSITIVE") {
				t.Fatalf("busy diagnostics: status %d", w.Code)
			}
		case <-time.After(time.Second):
			t.Fatal("diagnostic handler blocked behind disk write")
		}
	}
	t.Run("pending", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		busy(t, ctx, pending)
		if ctx.Err() == nil {
			t.Fatal("did not wait for pending record")
		}
	})
	t.Run("other", func(t *testing.T) { busy(t, t.Context(), id) })
}
