package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	checkSettings(t, "sqlite://"+filepath.Join(dir, "db"), true)
}

func checkSettings(t *testing.T, dsn string, sqlite bool) {
	ctx := t.Context()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const legacy = `{"capture_anomalies":false,"capture_upstream_response":true,"skip_image_operations":false,"max_response_body_bytes":123456,"stream_tail_bytes":7890,"retention_days":21}`
	if _, err := db.Exec(`INSERT INTO system_settings(setting_key,value) VALUES('forwarding_policy',$1)`, `{"diagnostics":`+legacy+`}`); err != nil {
		t.Fatal(err)
	}
	if err = Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	p := auth.Principal{UserID: uuid.NewString(), Role: "user", AuthVersion: 1}
	if _, err = db.Exec(`INSERT INTO users(id,display_name,role) VALUES($1,'admin','admin')`, p.UserID); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	rt := new(routing.Runtime)
	published := 0
	var authErr error
	s := service{db: db, sqlite: sqlite, authenticate: func(*http.Request) (auth.Principal, error) { return p, authErr }, reload: func(ctx context.Context) error { published++; return rt.Reload(ctx, db, sqlite) }}
	s.register(m)
	call := func(method, path, etag, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/console/v1/system/"+path, strings.NewReader(body))
		if etag != "" {
			r.Header.Set("If-Match", etag)
		}
		r.Header.Set("Content-Type", "application/json")
		m.ServeHTTP(w, r)
		if w.Code != status || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	for _, path := range []string{"load", "settings", "connectors"} {
		call("GET", path, "", "", 403)
	}
	call("POST", "reload", "", "", 403)
	authErr = errors.New("denied")
	call("GET", "load", "", "", 401)
	authErr = nil
	p.Role = "admin"
	call("GET", "load", "", "", 200)
	call("GET", "connectors", "", "", 200)
	get := func() string { w := call("GET", "settings", "", "", 200); return w.Header().Get("ETag") }
	w := call("GET", "settings", "", "", 200)
	var policy struct {
		Diagnostics object `json:"diagnostics"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &policy); err != nil || len(policy.Diagnostics) != 6 || policy.Diagnostics["capture_upstream_response"] != true || policy.Diagnostics["max_response_body_bytes"] != float64(123456) || policy.Diagnostics["stream_tail_bytes"] != float64(7890) || policy.Diagnostics["capture_anomalies"] != false || policy.Diagnostics["skip_image_operations"] != false || policy.Diagnostics["retention_days"] != float64(21) {
		t.Fatalf("unexpected diagnostic settings: %v %v", policy.Diagnostics, err)
	}
	var stored string
	if err := db.QueryRow(`SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&stored); err != nil || !strings.Contains(stored, "capture_upstream_response") {
		t.Fatalf("settings read changed stored policy: %v", err)
	}
	tag := w.Header().Get("ETag")
	for _, invalid := range []string{
		strings.Replace(legacy, "123456", "67108865", 1), strings.Replace(legacy, "123456", "0", 1), strings.Replace(legacy, "7890", "4194305", 1), strings.Replace(legacy, "7890", "0", 1), strings.Replace(legacy, "21}", "3651}", 1),
	} {
		call("PATCH", "settings/diagnostics", tag, invalid, 422)
	}
	if tag == "" {
		t.Fatal("no ETag")
	}
	call("PATCH", "settings/general", tag, `{"api_hosts":["https://secret@host"]}`, 422)
	call("PATCH", "settings/general", tag, `{"api_hosts":[],"upstream":{}}`, 422)
	call("PATCH", "settings/unknown", tag, `{}`, 404)
	const body = `{"max_idle_connections":25,"idle_timeout_seconds":10,"max_connection_age_seconds":90}`
	call("PATCH", "settings/websocket", "", body, 422)
	call("PATCH", "settings/websocket", tag, body, 200)
	if rt.Current().Settings.WS.Idle != 25 {
		t.Fatal("settings were not published")
	}
	if err = Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	call("POST", "settings/websocket/reset", tag, "", 409)
	next := get()
	if next == tag {
		t.Fatal("etag did not change")
	}
	call("POST", "settings/websocket/reset", next, "", 200)
	if rt.Current().Settings.WS.Idle != 128 {
		t.Fatal("reset was not published")
	}
	call("POST", "reload", "", "", 200)
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM audit_logs WHERE actor_user_id=$1`, p.UserID).Scan(&count); err != nil || count != 3 || published != 3 {
		t.Fatal(count, published, err)
	}
	call("PATCH", "settings/diagnostics", get(), `{"capture_anomalies":true,"capture_upstream_response":true,"skip_image_operations":true,"max_response_body_bytes":67108864,"stream_tail_bytes":4194304,"retention_days":14}`, 200)
	if d := rt.Current().Settings.Diagnostics; !d.Capture || !d.Full || !d.SkipImages || d.Days != 14 || d.MaxBody != 64<<20 || d.Tail != 4<<20 {
		t.Fatal("diagnostics were not published")
	}
	if err := db.QueryRow(`SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&stored); err != nil || !strings.Contains(stored, "capture_upstream_response") {
		t.Fatalf("diagnostic settings not persisted: %v", err)
	}
	if sqlite {
		old := get()
		if _, err := db.Exec(`CREATE TRIGGER reject_audit BEFORE INSERT ON audit_logs BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
			t.Fatal(err)
		}
		call("PATCH", "settings/websocket", old, body, 500)
		if get() != old || published != 4 {
			t.Fatal("failed audit did not roll back settings")
		}
	}
	p.AuthVersion++
	call("PATCH", "settings/websocket", get(), body, 403)
}
