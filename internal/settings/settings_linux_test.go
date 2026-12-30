package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestSettings(t *testing.T) {
	checkSettings(t, testutil.SQLite(t), true)
}

func TestSettingsPostgres(t *testing.T) {
	checkSettings(t, testutil.Postgres(t), false)
}

func checkSettings(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	const custom = `{"capture_anomalies":false,"capture_upstream_response":true,"skip_image_operations":false,"max_response_body_bytes":123456,"stream_tail_bytes":7890,"retention_days":21}`
	_, values, err := forwarding.Parse([]byte(forwarding.Defaults()))
	if err != nil {
		t.Fatal(err)
	}
	values["diagnostics"] = json.RawMessage(custom)
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	now := map[bool]string{true: "ag_now()", false: "now()"}[sqlite]
	if _, err = db.Exec(`UPDATE system_settings SET value=$1,updated_at=`+now+` WHERE setting_key='forwarding_policy'`, string(raw)); err != nil {
		t.Fatal(err)
	}
	p := auth.Principal{UserID: uuid.NewString(), SessionID: uuid.NewString(), Role: "user", AuthVersion: 1}
	if _, err = db.Exec(`INSERT INTO users(id,display_name,role) VALUES($1,'admin','admin')`, p.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO user_sessions(id,user_id,refresh_token_hash,expires_at) VALUES($1,$2,$3,'2099-01-01T00:00:00.000000Z')`, p.SessionID, p.UserID, make([]byte, 32)); err != nil {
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
		r := httptest.NewRequestWithContext(ctx, method, "/console/v1/system/"+path, strings.NewReader(body))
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
	for _, path := range []string{"load", "settings", "providers"} {
		call("GET", path, "", "", 403)
	}
	call("POST", "reload", "", "", 403)
	authErr = errors.New("session query failed")
	call("GET", "load", "", "", 500)
	authErr = nil
	p.Role = "admin"
	call("GET", "load", "", "", 200)
	ctx = provider.WithRegistry(ctx, providertest.Registry())
	type view struct {
		ID        string          `json:"id"`
		Ops       []string        `json:"operations"`
		Kinds     []string        `json:"credential_kinds"`
		Anonymous bool            `json:"allow_anonymous"`
		Caps      map[string]bool `json:"capabilities"`
		Specs     map[string]struct {
			Kinds  []string `json:"credential_kinds"`
			Stream string   `json:"stream"`
		} `json:"operation_specs"`
	}
	var views []view
	if err := json.Unmarshal(call("GET", "providers", "", "", 200).Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(views, func(v view) bool { return v.ID == providertest.Kind })
	if i < 0 {
		t.Fatal("subscription provider not listed")
	}
	v := views[i]
	if !slices.Equal(v.Ops, []string{"responses"}) || !slices.Equal(v.Kinds, []string{"oauth"}) || v.Anonymous || !v.Caps["oauth"] || !v.Caps["quota_read"] || v.Caps["quota_reset"] || v.Caps["model_discovery"] || !slices.Equal(v.Specs["responses"].Kinds, v.Kinds) || v.Specs["responses"].Stream != "optional" {
		t.Fatalf("bad descriptor: %+v", v)
	}
	ctx = t.Context()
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
	duplicate := httptest.NewRequestWithContext(ctx, "PATCH", "/console/v1/system/settings/general", strings.NewReader(`{"api_hosts":[]}`))
	duplicate.Header.Set("Content-Type", "application/json")
	duplicate.Header.Add("If-Match", tag)
	duplicate.Header.Add("If-Match", tag)
	rejected := httptest.NewRecorder()
	m.ServeHTTP(rejected, duplicate)
	if rejected.Code != 422 {
		t.Fatalf("duplicate If-Match: %d", rejected.Code)
	}
	ctx = routing.WithRuntime(ctx, rt)
	rt.State().SetInputLimit(128 << 20)
	for _, limits := range []string{`{"proxy_body_bytes":134217729,"websocket_message_bytes":1,"image_edit_body_bytes":1,"image_edit_file_bytes":1}`, `{"proxy_body_bytes":1,"websocket_message_bytes":134217729,"image_edit_body_bytes":1,"image_edit_file_bytes":1}`} {
		call("PATCH", "settings/request-limits", tag, limits, 422)
	}
	if get() != tag || published != 0 {
		t.Fatal("conflict published")
	}
	rt.State().SetInputLimit(1)
	if err := rt.Reload(ctx, db, sqlite); err == nil || !strings.Contains(err.Error(), "max_decoded_input_bytes") {
		t.Fatalf("incompatible snapshot: %v", err)
	}
	rt.State().SetInputLimit(128 << 20)
	if err := rt.Reload(t.Context(), db, sqlite); err != nil {
		t.Fatal(err)
	}
	active := rt.Current().Settings.Limits
	var viewPolicy routing.Settings
	if err := json.Unmarshal(w.Body.Bytes(), &viewPolicy); err != nil || viewPolicy.Limits != active || active.Body != 128<<20 || active.WS != 16<<20 || active.Edit != 128<<20 || active.File != 128<<20 {
		t.Errorf("default limits: GET=%+v active=%+v err=%v", viewPolicy.Limits, active, err)
	}
	for _, invalid := range []string{
		strings.Replace(custom, "123456", "67108865", 1), strings.Replace(custom, "123456", "0", 1), strings.Replace(custom, "7890", "4194305", 1), strings.Replace(custom, "7890", "0", 1), strings.Replace(custom, "21}", "3651}", 1),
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
	if rt.Current().Settings.Limits != active {
		t.Fatal("unrelated PATCH changed limits", rt.Current().Settings.Limits)
	}
	if rt.Current().Settings.WS.Idle != 25 {
		t.Fatal("settings were not published")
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
	cfg, err := routing.LoadPolicy(ctx, db)
	if err != nil || cfg.Upstream.DefaultTransport != "go" {
		t.Fatal(cfg.Upstream.DefaultTransport, err)
	}
	upstream := values["upstream"].(object)
	legacy, err := json.Marshal(upstream)
	if err != nil {
		t.Fatal(err)
	}
	call("PATCH", "settings/upstream", get(), strings.Replace(string(legacy), "default_transport", "maintenance_transport", 1), 422)
	setTransport := func(value string, status int) {
		t.Helper()
		upstream["default_transport"] = value
		raw, err := json.Marshal(upstream)
		if err != nil {
			t.Fatal(err)
		}
		call("PATCH", "settings/upstream", get(), string(raw), status)
	}
	setTransport("codex", 422)
	setTransport("rust", 200)
	cfg, err = routing.LoadPolicy(ctx, db)
	if err != nil || cfg.Upstream.DefaultTransport != "rust" || rt.Current().Settings.Upstream.DefaultTransport != cfg.Upstream.DefaultTransport {
		t.Fatal(cfg.Upstream.DefaultTransport, err)
	}
	if sqlite {
		old := get()
		if _, err := db.Exec(`CREATE TRIGGER reject_audit BEFORE INSERT ON audit_logs BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
			t.Fatal(err)
		}
		call("PATCH", "settings/websocket", old, body, 500)
		if get() != old || published != 5 {
			t.Fatal("failed audit did not roll back settings")
		}
	}
	p.AuthVersion++
	call("PATCH", "settings/websocket", get(), body, 403)
	p.AuthVersion--
	if _, err = db.Exec(`UPDATE user_sessions SET revoked_at=`+now+` WHERE id=$1`, p.SessionID); err != nil {
		t.Fatal(err)
	}
	call("PATCH", "settings/general", get(), `{"api_hosts":[]}`, 403)
}
