package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func policyClient(t *testing.T, db *sql.DB, sqlite bool, rt *routing.Runtime) func(string, string, string, string, int) *httptest.ResponseRecorder {
	t.Helper()
	p := auth.Principal{UserID: uuid.NewString(), SessionID: uuid.NewString(), Role: "admin", AuthVersion: 1}
	_, err := db.Exec(`INSERT INTO users(id,display_name,role) VALUES($1,'policy-admin','admin')`, p.UserID)
	require(t, err)
	if _, err = db.Exec(`INSERT INTO user_sessions(id,user_id,refresh_token_hash,expires_at) VALUES($1,$2,$3,'2099-01-01T00:00:00.000000Z')`, p.SessionID, p.UserID, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	s := service{db: db, sqlite: sqlite, authenticate: func(*http.Request) (auth.Principal, error) { return p, nil }, reload: func(ctx context.Context) error { return rt.Reload(ctx, db, sqlite) }}
	m := http.NewServeMux()
	s.register(m)
	return func(method, path, tag, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(routing.WithRuntime(t.Context(), rt), method, "/console/v1/system/settings"+path, strings.NewReader(body))
		r.Header.Set("If-Match", tag)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w
	}
}

func affinityHeader(size int) string {
	name := "x-stainless-" + strings.Repeat("a", size-len("x-stainless-"))
	return `{"enabled":true,"max_entries":32,"default_ttl_seconds":90,"rules":[{"name":"rule","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"request_header","name":"` + name + `"}],"value_regex":null,"ttl_seconds":null}]}`
}

func TestAffinityHeaderLimit(t *testing.T) {
	db := testutil.SQLite(t)
	rt := new(routing.Runtime)
	call := policyClient(t, db, true, rt)
	get := func() string { return call("GET", "", "", "", 200).Header().Get("ETag") }
	call("PATCH", "/affinity", get(), affinityHeader(256), 200)
	tag := get()
	active := rt.View()
	call("PATCH", "/affinity", tag, affinityHeader(257), 422)
	if tag != get() || rt.View() != active {
		t.Fatal("overlong key changed policy")
	}
	_, err := db.Exec(`UPDATE system_settings SET value=json_set(value,'$.session_affinity',json(?)),updated_at=ag_now() WHERE setting_key='forwarding_policy'`, affinityHeader(257))
	require(t, err)
	call("GET", "", "", "", 500)
	if rt.Reload(t.Context(), db, true) == nil || rt.View() != active {
		t.Fatal("stored overlong header accepted")
	}
}

func TestAutomaticDisableStatuses(t *testing.T) {
	db := testutil.SQLite(t)
	_, err := db.Exec(`UPDATE system_settings SET value=json_set(value,'$.automatic_disable.error_status_codes',json('[200,401,429,503]')),updated_at=ag_now() WHERE setting_key='forwarding_policy'`)
	require(t, err)
	rt := new(routing.Runtime)
	require(t, rt.Reload(t.Context(), db, true))
	call := policyClient(t, db, true, rt)
	get := func() string { return call("GET", "", "", "", 200).Header().Get("ETag") }
	call("PATCH", "/general", get(), `{"api_hosts":[]}`, 200)
	if got := rt.View().Settings.Disable.Status; !reflect.DeepEqual(got, []int{200, 401, 429, 503}) {
		t.Fatal("unrelated edit changed stored codes", got)
	}
	const policy = `{"request_retry":{"enabled":true,"max_retries":1,"retryable_status_codes":[401,429]},"passive_health":{"connection_failure_threshold":3,"cooldown_seconds":30},"automatic_disable":{"enabled":true,"error_status_codes":[%s],"error_message_keywords":[]}}`
	tag := get()
	for _, codes := range []string{"200", "401", "503,429"} {
		call("PATCH", "/reliability", tag, fmt.Sprintf(policy, codes), 422)
	}
	call("PATCH", "/reliability", tag, fmt.Sprintf(policy, "300,403,503,599"), 200)
	if got := rt.View().Settings.Disable.Status; !reflect.DeepEqual(got, []int{300, 403, 503, 599}) {
		t.Fatal("unexpected disable policy", got)
	}
}

func TestModelsSyncRequiresAllURLs(t *testing.T) {
	for _, key := range []string{"api_url", "vercel_api_url", "litellm_api_url"} {
		t.Run(key, func(t *testing.T) {
			db := testutil.SQLite(t)
			call := policyClient(t, db, true, new(routing.Runtime))
			get := call("GET", "", "", "", 200)
			var policy struct {
				Sync object `json:"models_sync"`
			}
			require(t, json.Unmarshal(get.Body.Bytes(), &policy))
			delete(policy.Sync, key)
			patch, err := json.Marshal(policy.Sync)
			require(t, err)
			var before, after, at, next string
			require(t, db.QueryRow(getSettings).Scan(&before, &at))
			call("PATCH", "/models-sync", get.Header().Get("ETag"), string(patch), 422)
			require(t, db.QueryRow(getSettings).Scan(&after, &next))
			if before != after || at != next {
				t.Fatal("incomplete replacement changed stored policy")
			}
		})
	}
}

func TestLegacyModelsSync(t *testing.T) {
	db := testutil.SQLite(t)
	const legacy = `{"api_url":"https://custom.example/models","request_timeout_seconds":15,"max_response_bytes":10485760,"max_model_metadata_bytes":65536,"max_selections":100}`
	_, err := db.Exec(`UPDATE system_settings SET value=json_set(value,'$.models_sync',json(?)),updated_at=ag_now() WHERE setting_key='forwarding_policy'`, legacy)
	require(t, err)
	rt := new(routing.Runtime)
	require(t, rt.Reload(t.Context(), db, true))
	call := policyClient(t, db, true, rt)
	var want object
	require(t, json.Unmarshal([]byte(legacy), &want))
	var effective forwarding.Settings
	require(t, json.Unmarshal([]byte(forwarding.Defaults()), &effective))
	require(t, json.Unmarshal([]byte(legacy), &effective.Sync))
	check := func() string {
		t.Helper()
		get := call("GET", "", "", "", 200)
		var view struct {
			Sync object `json:"models_sync"`
		}
		require(t, json.Unmarshal(get.Body.Bytes(), &view))
		if !reflect.DeepEqual(view.Sync, want) {
			t.Errorf("GET models_sync = %v, want %v", view.Sync, want)
		}
		var raw []byte
		require(t, db.QueryRow(`SELECT json_extract(value,'$.models_sync') FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&raw))
		var stored object
		require(t, json.Unmarshal(raw, &stored))
		if !reflect.DeepEqual(stored, want) {
			t.Errorf("stored models_sync = %v, want %v", stored, want)
		}
		if sync := rt.View().Settings.Sync; sync != effective.Sync {
			t.Errorf("runtime models_sync = %+v, want %+v", sync, effective.Sync)
		}
		return get.Header().Get("ETag")
	}
	call("PATCH", "/general", check(), `{"api_hosts":["https://gateway.example"]}`, 200)
	call("POST", "/general/reset", check(), "", 200)
	tag := check()
	effective.Sync.VercelURL = "https://custom.example/vercel"
	effective.Sync.LiteLLMURL = "https://custom.example/litellm"
	want["vercel_api_url"] = effective.Sync.VercelURL
	want["litellm_api_url"] = effective.Sync.LiteLLMURL
	patch, err := json.Marshal(want)
	require(t, err)
	call("PATCH", "/models-sync", tag, string(patch), 200)
	check()
}

func TestEffectiveTimeouts(t *testing.T) {
	db := testutil.SQLite(t)
	rt := new(routing.Runtime)
	call := policyClient(t, db, true, rt)
	fixture, err := os.ReadFile("../../e2e/go_parity/seed_sqlite.sql")
	require(t, err)
	_, err = db.Exec(strings.ReplaceAll(string(fixture), ":mock", "'http://127.0.0.1:1'"))
	require(t, err)
	get := func() string { return call("GET", "", "", "", 200).Header().Get("ETag") }
	const upstream = `{"default_transport":"go","connect_timeout_seconds":10,"response_header_timeout_seconds":5,"images_response_header_timeout_seconds":10,"standalone_web_search_response_header_timeout_seconds":4,"stream_idle_timeout_seconds":90}`
	call("PATCH", "/upstream", get(), upstream, 200)
	route := [2]string{"responses", "parity-model"}
	if c := rt.View().Routes[route].Candidates[0]; c.Connect != 10*time.Second || c.Head != 5*time.Second {
		t.Fatal("inherited timeouts", c.Connect, c.Head)
	}
	_, err = db.Exec(`UPDATE upstream_accesses SET connect_timeout_ms=5000,updated_at=ag_now()`)
	require(t, err)
	require(t, rt.Reload(t.Context(), db, true))
	if c := rt.View().Routes[route].Candidates[0]; c.Connect != 5*time.Second || c.Head != c.Connect {
		t.Fatal("explicit connect and inherited header", c.Connect, c.Head)
	}
	_, err = db.Exec(`UPDATE upstream_accesses SET connect_timeout_ms=NULL,response_header_timeout_ms=5000,updated_at=ag_now()`)
	require(t, err)
	call("POST", "/upstream/reset", get(), "", 200)
	if c := rt.View().Routes[route].Candidates[0]; c.Connect != 10*time.Second || c.Head != 5*time.Second {
		t.Fatal("reset lost access override", c.Connect, c.Head)
	}
	active := rt.View()
	tag := get()
	for _, head := range []string{"0", "1.5", "2147483648"} {
		call("PATCH", "/upstream", tag, strings.Replace(upstream, `seconds":5,`, `seconds":`+head+`,`, 1), 422)
	}
	if tag != get() || rt.View() != active {
		t.Fatal("invalid timeout changed policy")
	}
}

func TestRejectBrokenPolicy(t *testing.T) { checkBrokenPolicy(t, testutil.SQLite(t), true) }

func TestRejectBrokenPolicyPostgres(t *testing.T) {
	checkBrokenPolicy(t, testutil.Postgres(t), false)
}
func checkBrokenPolicy(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	rt := new(routing.Runtime)
	call := policyClient(t, db, sqlite, rt)
	require(t, rt.Reload(ctx, db, sqlite))
	active := rt.Current()
	tag := call("GET", "", "", "", 200).Header().Get("ETag")
	defaults := forwarding.Defaults()
	for _, tc := range []struct{ name, value string }{
		{"file-only", `{"request_limits":{"image_edit_file_bytes":100663296}}`},
		{"body-only", `{"request_limits":{"proxy_body_bytes":33554432}}`},
		{"edit-only", `{"request_limits":{"image_edit_body_bytes":16777216}}`},
		{"missing", strings.Replace(defaults, `"auto_recover": false,`, "", 1)},
		{"unknown", strings.Replace(defaults, `"api_hosts":`, `"unknown":true,"api_hosts":`, 1)},
		{"null", strings.Replace(defaults, `"capture_anomalies": false`, `"capture_anomalies": null`, 1)},
		{"type", strings.Replace(defaults, `"mode": "off"`, `"mode": false`, 1)},
		{"idle-timeout", strings.Replace(defaults, `"idle_timeout_seconds": 300`, `"idle_timeout_seconds": 3601`, 1)},
		{"oversized-file", strings.Replace(defaults, `"image_edit_file_bytes": 134217728`, `"image_edit_file_bytes": 1073741825`, 1)},
		{"deleted", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := map[bool]string{true: "ag_now()", false: "now()"}[sqlite]
			_, err := db.Exec(`DELETE FROM system_settings WHERE setting_key='forwarding_policy'`)
			require(t, err)
			if tc.value != "" {
				_, err = db.Exec(`INSERT INTO system_settings(setting_key,value,updated_at) VALUES('forwarding_policy',$1,`+now+`)`, tc.value)
				require(t, err)
			}
			stored := func() string {
				var raw string
				require(t, db.QueryRow(`SELECT COALESCE((SELECT CAST(value AS TEXT) FROM system_settings WHERE setting_key='forwarding_policy'),'missing')`).Scan(&raw))
				return raw
			}
			before := stored()
			call("GET", "", "", "", 500)
			call("PATCH", "/general", tag, `{"api_hosts":[]}`, 500)
			call("POST", "/general/reset", tag, "", 500)
			if stored() != before {
				t.Fatal("invalid policy repaired")
			}
			if _, err := routing.LoadPolicy(ctx, db); err == nil {
				t.Fatal("maintenance accepted corrupt policy")
			}
			fresh := new(routing.Runtime)
			if fresh.Reload(ctx, db, sqlite) == nil || fresh.Current() != nil {
				t.Fatal("accepted at startup")
			}
			if rt.Reload(ctx, db, sqlite) == nil || rt.View() != active {
				t.Fatal("lost active snapshot")
			}
		})
	}
	if rt.Publish(ctx, db, sqlite) == nil || rt.View() != nil || rt.Current() != active {
		t.Fatal("unpublished change allowed dispatch")
	}
	if ok, _ := rt.Confirm(active); ok {
		t.Fatal("stale permit")
	}
}

func TestWebSocketLifetimes(t *testing.T) {
	for _, tc := range []struct{ idle, age int }{{300, 120}, {15, 30}, {300, 300}} {
		t.Run(fmt.Sprintf("idle_%d_age_%d", tc.idle, tc.age), func(t *testing.T) {
			rt := new(routing.Runtime)
			call := policyClient(t, testutil.SQLite(t), true, rt)
			tag := call("GET", "", "", "", 200).Header().Get("ETag")
			body := fmt.Sprintf(`{"max_idle_connections":1,"idle_timeout_seconds":%d,"max_connection_age_seconds":%d}`, tc.idle, tc.age)
			call("PATCH", "/websocket", tag, body, 200)
			if ws := rt.View().Settings.WS; ws.TTL != tc.idle || ws.Age != tc.age {
				t.Fatal(ws)
			}
		})
	}
}

func TestGeneralKeepsDispatch(t *testing.T) {
	db := testutil.SQLite(t)
	ctx := t.Context()
	rt := new(routing.Runtime)
	call := policyClient(t, db, true, rt)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"model":"wire","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer up.Close()
	fixture, err := os.ReadFile("../../e2e/go_parity/seed_sqlite.sql")
	require(t, err)
	_, err = db.Exec(strings.ReplaceAll(string(fixture), ":mock", "'"+up.URL+"'"))
	require(t, err)
	require(t, rt.Reload(ctx, db, true))
	svc := &relay.Service{DB: db, SQLite: true, Runtime: rt}
	data := svc.Handler()
	defer svc.Close()
	send := func(status int, n int32) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"parity-model","messages":[]}`))
		r.Header.Set("Authorization", "Bearer local-parity-only")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		data.ServeHTTP(w, r)
		if w.Code != status || calls.Load() != n {
			t.Fatalf("code=%d calls=%d", w.Code, calls.Load())
		}
	}
	get := func() string { return call("GET", "", "", "", 200).Header().Get("ETag") }
	before, at, err := read(db.QueryRow(getSettings))
	require(t, err)
	tag := get()
	after, at2, err := read(db.QueryRow(getSettings))
	require(t, err)
	if at != at2 || tag != `"`+at+`"` || !reflect.DeepEqual(before, after) {
		t.Fatal("GET changed storage")
	}
	initial := rt.Current().Settings
	if initial.Test.Mode != "off" || initial.Test.Recover || initial.Diagnostics.Capture || initial.Diagnostics.Full || initial.WS.Idle != 128 || !initial.Retry.Enabled || initial.Retry.Max != 1 || initial.Upstream.Connect != 10 || initial.Upstream.Head != 30 || initial.Upstream.Idle != 90 {
		t.Fatal("unsafe defaults")
	}
	send(200, 1)
	call("PATCH", "/general", tag, `{"api_hosts":[]}`, 200)
	send(200, 2)
	after, _, err = read(db.QueryRow(getSettings))
	require(t, err)
	fresh := new(routing.Runtime)
	require(t, fresh.Reload(ctx, db, true))
	maintenance, err := routing.LoadPolicy(ctx, db)
	require(t, err)
	initial.AffinityRaw = nil
	for _, cfg := range []routing.Settings{rt.Current().Settings, fresh.Current().Settings, maintenance} {
		cfg.AffinityRaw = nil
		if !reflect.DeepEqual(cfg, initial) || !reflect.DeepEqual(before, after) {
			t.Fatal("unrelated policy changed")
		}
	}
	t.Logf("general PATCH calls before=1 after=1 total=%d schedule=%s", calls.Load(), initial.Test.Mode)
	end := rt.BeginChange()
	call("PATCH", "/testing", get(), `{"mode":"global","interval_minutes":1,"auto_recover":false,"prompt":"probe"}`, 503)
	end(routing.NotCommitted)
	if !strings.Contains(call("GET", "", "", "", 200).Body.String(), `"mode":"global"`) || rt.Current().Settings.Test.Mode != "off" {
		t.Fatal("stored and active policies not distinguished")
	}
	send(503, 2)
	require(t, rt.Reload(ctx, db, true))
	if rt.View().Settings.Test.Mode != "global" {
		t.Fatal("reload did not publish stored policy")
	}
	for _, bad := range []string{`{}`, `{"api_hosts":null}`, `{"api_hosts":[null]}`, `{"api_hosts":false}`, `{"api_hosts":[],"extra":0}`} {
		call("PATCH", "/general", get(), bad, 422)
	}
	call("PATCH", "/websocket", get(), `{"max_idle_connections":0,"idle_timeout_seconds":10,"max_connection_age_seconds":90}`, 200)
	if rt.Current().Settings.WS.Idle != 0 || svc.Load().WebSocket.Capacity != 0 {
		t.Fatal("explicit zero ignored")
	}
	call("POST", "/websocket/reset", get(), "", 200)
	call("PATCH", "/testing", get(), `{"mode":"failure_only","interval_minutes":1,"auto_recover":false,"prompt":"test"}`, 200)
	call("POST", "/testing/reset", get(), "", 200)
	call("PATCH", "/diagnostics", get(), `{"capture_anomalies":true,"capture_upstream_response":true,"skip_image_operations":false,"max_response_body_bytes":20,"stream_tail_bytes":10,"retention_days":1}`, 200)
	call("POST", "/diagnostics/reset", get(), "", 200)
	reset, _, err := read(db.QueryRow(getSettings))
	require(t, err)
	if !reflect.DeepEqual(before, reset) {
		t.Fatal("reset differs from new database")
	}
	call("PATCH", "/request-limits", get(), `{"proxy_body_bytes":1024,"websocket_message_bytes":1024,"image_edit_body_bytes":67108864,"image_edit_file_bytes":134217728}`, 200)
	if limits := rt.View().Settings.Limits; limits.Edit != 64<<20 || limits.File != 128<<20 {
		t.Fatal(limits)
	}
	rt.State().SetInputLimit(1024)
	tag = get()
	call("POST", "/request-limits/reset", tag, "", 422)
	if get() != tag {
		t.Fatal("reset bypassed budget")
	}
}
