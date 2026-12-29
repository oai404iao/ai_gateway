package settings

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestLoadDuringRequestAndDrain(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := testutil.SQLite(t)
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
	rt.State().SetAdmissionLimits(2, 1)
	rt.State().SetInputLimit(192 << 20)
	svc := &relay.Service{DB: db, SQLite: true, Runtime: rt, ImageDir: t.TempDir(), MaxDownstreamWS: 7,
		UploadIdleTimeout: 12 * time.Second, DownstreamWSIdle: 42 * time.Second}
	svc.ImageSpool.MaxBytes, svc.ImageSpool.MinFreeBytes = 8192, 5<<30
	_, err = db.Exec(`INSERT INTO request_intents(id,user_id,api_key_id,started_at,api_operation,client_model) SELECT id,user_id,id,'2026-01-01T00:00:00.000000Z','responses','old' FROM api_keys LIMIT 1`)
	must(err)
	must(svc.Ledger.Start(t.Context(), db, true))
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
		for _, key := range []string{"runtime", "http_pool", "websocket", "request_log", "queues", "accounting"} {
			v, ok := body[key].(object)
			if !ok {
				t.Fatalf("missing load object %s", key)
			}
			res[key] = v
		}
		res["image_body_spool"], _ = body["image_body_spool"].(object)
		return res
	}
	checkFields := func(got, want object) {
		t.Helper()
		for key, value := range want {
			if v, ok := got[key]; !ok || !reflect.DeepEqual(v, value) {
				t.Errorf("%s = %v (present %t), want %v", key, v, ok, value)
			}
		}
	}
	checkPool := func(pool object, active, retired, transports, idle, leases float64) {
		t.Helper()
		want := object{
			"active_resources": active, "retired_resources_total": retired, "go_transports": transports,
			"go_idle_connections": idle, "go_leases": leases, "rust_idle_connections": nil, "rust_leases": nil,
		}
		if !maps.Equal(pool, want) {
			t.Fatalf("http_pool = %v, want %v", pool, want)
		}
	}
	before := readLoad()
	checkFields(before["websocket"], object{
		"max_downstream_sessions": 7.0, "rejected_downstream_sessions_total": 0.0,
		"downstream_idle_timeout_seconds": 42.0, "downstream_idle_timeouts_total": 0.0,
	})
	checkFields(before["image_body_spool"], object{
		"capacity_bytes": 8192.0, "min_free_bytes": float64(5 << 30), "reserved_bytes": 0.0,
	})
	checkPool(before["http_pool"], 1, 0, 0, 0, 0)
	initial := before["accounting"]
	t.Log(initial)
	if initial["active_intents"] != float64(0) || initial["pending_financial_retries"] != float64(0) || initial["reconciliation_required"] != float64(1) || initial["accounting_available"] != true {
		t.Fatal(initial)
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
	checkPool(got["http_pool"], 1, 0, 1, 0, 1)
	active := got["runtime"]
	checkFields(active, object{
		"max_in_flight_requests": 2.0, "max_image_requests": 1.0, "max_decoded_input_bytes": float64(192 << 20),
		"decoded_input_bytes": float64(r.ContentLength), "upload_idle_timeout_seconds": 12.0, "upload_timeouts_total": 0.0,
		"draining_requests": 0.0, "drain_stops_total": object{},
	})
	for _, k := range []string{"tracked_api_keys", "requests_in_current_windows", "in_flight_requests", "routing_in_flight_requests"} {
		if active[k] != float64(1) {
			t.Errorf("%s: %v", k, active)
		}
	}
	if active["tracked_channels"] != float64(2) || active["half_open_channels"] != float64(0) || got["websocket"]["pool_capacity"] != float64(128) || got["accounting"]["active_intents"] != float64(1) || got["accounting"]["pending_financial_retries"] != float64(0) {
		t.Fatal(got)
	}
	key := &routing.Key{ID: "second"}
	release, code, _ := svc.State.Admit(key, "images_edit")
	if code != "" {
		t.Fatal(code)
	}
	defer release()
	svc.State.Admit(key, "responses")
	svc.State.SkipProbeRound()
	checkFields(readLoad()["runtime"], object{"in_flight_requests": 2.0, "in_flight_image_requests": 1.0, "routing_in_flight_requests": 1.0})
	release()
	svc.State.AdmitInput(key, "responses", 192<<20)
	checkFields(readLoad()["runtime"], object{
		"in_flight_image_requests": 0.0, "rejected_in_flight_total": 1.0, "rejected_images_total": 0.0,
		"rejected_input_total": 1.0, "skipped_probe_rounds_total": 1.0,
	})
	_, err = db.Exec(`CREATE TRIGGER reject_projection BEFORE INSERT ON request_logs BEGIN SELECT RAISE(ABORT,'projection unavailable'); END`)
	must(err)
	close(finish)
	if code := <-done; code != 200 {
		t.Fatal(code)
	}
	must(svc.Drain(t.Context()))
	got = readLoad()
	checkFields(got["runtime"], object{"decoded_input_bytes": 0.0})
	checkPool(got["http_pool"], 1, 0, 1, 1, 0)
	logs := got["request_log"]
	a := got["accounting"]
	if len(got["queues"]) != 1 || logs["queue_capacity"] != float64(256) || logs["write_failures_total"] != float64(1) || logs["written_total"] != float64(0) || a["settled_total"] != float64(1) || a["accounting_available"] != true || a["active_intents"] != float64(0) || got["runtime"]["in_flight_requests"] != float64(0) {
		t.Fatal(got)
	}
	_, err = db.Exec(`UPDATE upstream_accesses SET enabled=0,updated_at=ag_now()`)
	must(err)
	must(svc.Publish(t.Context()))
	checkPool(readLoad()["http_pool"], 0, 1, 0, 0, 0)
	s.relay = nil
	unknown := readLoad()
	checkFields(unknown["runtime"], object{"max_in_flight_requests": nil, "decoded_input_bytes": nil, "drain_stops_total": nil, "upload_timeouts_total": nil})
	checkFields(unknown["websocket"], object{"max_downstream_sessions": nil, "downstream_idle_timeouts_total": nil})
	for key, value := range unknown["http_pool"] {
		if value != nil {
			t.Errorf("%s = %v without relay, want null", key, value)
		}
	}
}
