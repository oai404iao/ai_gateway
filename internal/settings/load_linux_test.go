package settings

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/journal"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestLoadDuringRequestAndDrain(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(dir, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "db"))
	must(err)
	defer db.Close()
	must(Ensure(t.Context(), db))
	j, err := journal.Open(filepath.Join(dir, "journal"))
	must(err)
	defer j.Close()
	arrived, finish := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `{"model":"actual","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	fixture, err := os.ReadFile("../../e2e/go_parity/seed_sqlite.sql")
	must(err)
	tx, err := db.Begin()
	must(err)
	defer tx.Rollback()
	for stmt := range strings.SplitSeq(strings.ReplaceAll(string(fixture), ":mock", "'"+upstream.URL+"'"), ";") {
		if strings.TrimSpace(stmt) != "" {
			_, err = tx.Exec(stmt)
			must(err)
		}
	}
	must(tx.Commit())
	rt := new(routing.Runtime)
	must(rt.Reload(t.Context(), db, true))
	svc := &relay.Service{DB: db, SQLite: true, Journal: j, Runtime: rt}
	data := svc.Handler()
	defer svc.Close()
	m := http.NewServeMux()
	s := service{db: db, sqlite: true, relay: svc, authenticate: func(*http.Request) (auth.Principal, error) {
		return auth.Principal{UserID: "admin", Role: "admin"}, nil
	}}
	s.register(m)
	readLoad := func() map[string]object {
		t.Helper()
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", "/console/v1/system/load", nil))
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		var body object
		must(json.Unmarshal(w.Body.Bytes(), &body))
		res := map[string]object{}
		for _, key := range []string{"runtime", "websocket", "request_log", "queues"} {
			res[key] = body[key].(object)
		}
		return res
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"parity-model","messages":[]}`))
	r.Header.Set("Authorization", "Bearer local-parity-only")
	r.Header.Set("Content-Type", "application/json")
	done := make(chan int, 1)
	go func() { w := httptest.NewRecorder(); data.ServeHTTP(w, r); done <- w.Code }()
	defer func() {
		select {
		case <-finish:
		default:
			close(finish)
		}
	}()
	select {
	case <-arrived:
	case code := <-done:
		t.Fatalf("request refused: %d", code)
	case <-time.After(5 * time.Second):
		t.Fatal("no upstream request")
	}
	got := readLoad()
	active := got["runtime"]
	for _, k := range []string{"tracked_api_keys", "requests_in_current_windows", "in_flight_requests", "routing_in_flight_requests"} {
		if active[k] != float64(1) {
			t.Errorf("%s: %v", k, active)
		}
	}
	if active["tracked_channels"] != float64(2) || active["half_open_channels"] != nil || got["websocket"]["pool_capacity"] != float64(128) || got["request_log"]["spool_pending_bytes"].(float64) <= 0 {
		t.Fatal(got)
	}
	close(finish)
	if code := <-done; code != 200 {
		t.Fatal(code)
	}
	got = readLoad()
	logs := got["request_log"]
	if logs["recorded_total"] != float64(1) || logs["spooled_total"] != float64(1) || logs["spool_append_failures_total"] != float64(0) || got["queues"]["request_log_notifications"].(object)["depth"] != float64(1) || got["runtime"]["in_flight_requests"] != float64(0) {
		t.Fatal(got)
	}
	must(svc.Drain(t.Context()))
	if readLoad()["request_log"]["spool_pending_bytes"] != float64(0) {
		t.Fatal("journal still pending")
	}
}
