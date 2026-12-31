package topologywrite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/network"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/topology"
)

func TestChannelPolicySQLite(t *testing.T) {
	testChannelPolicy(t, testutil.SQLite(t), true)
}

func TestChannelPolicyPostgres(t *testing.T) {
	testChannelPolicy(t, testutil.Postgres(t), false)
}

type bodyEnd func()

func (f bodyEnd) Read([]byte) (int, error) {
	f()
	return 0, io.EOF
}

func testChannelPolicy(t *testing.T, db *sql.DB, sqlite bool) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string, args ...any) { t.Helper(); _, err := db.Exec(q, args...); check(err) }
	var rt routing.Runtime
	ctx := routing.WithRuntime(t.Context(), &rt)
	check(auth.BootstrapAdmin(ctx, db, sqlite, "owner@example.test", "Owner", "correct horse battery"))
	svc := testutil.Auth(t, db, sqlite, testutil.AuthConfig(t))
	mux := http.NewServeMux()
	svc.Register(mux)
	topology.Register(mux, db, sqlite, svc, &rt)
	publish, cancel := context.WithCancel(ctx)
	defer cancel()
	reload := func(context.Context) error { return rt.Reload(publish, db, sqlite) }
	Register(mux, db, sqlite, svc, reload)
	network.Register(mux, db, sqlite, svc, reload)
	token := ""
	end := bodyEnd(func() {})
	call := func(method, path, body, tag string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(routing.WithOutcome(ctx, w.Header()), method, "/console/v1/"+path, io.MultiReader(strings.NewReader(body), end))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("If-Match", tag)
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	post := func(path, body, field string, status int) string {
		t.Helper()
		var out map[string]any
		check(json.Unmarshal(call("POST", path, body, "", status).Body.Bytes(), &out))
		return out[field].(string)
	}
	token = post("auth/login", `{"email":"owner@example.test","password":"correct horse battery"}`, "access_token", 200)
	group := post("routing/groups", `{"name":"group","enabled":true}`, "id", 201)
	access := post("routing/accesses", `{"name":"access","enabled":true,"provider_kind":"general","base_url":"https://example.test"}`, "id", 201)
	const channels = "routing/logical-channels"
	base := fmt.Sprintf(`{"name":"main","group_id":%q,"access_id":%q,"enabled":true,"credential_id":null`, group, access)
	const filtered = `,"filter_client_metadata":true`
	codex := post("routing/accesses", `{"name":"codex","enabled":true,"provider_kind":"codex","base_url":"https://example.test"}`, "id", 201)
	exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls,transport_kind) VALUES($1,'codex','oauth','codex','["https://example.test"]','rust')`, codex)
	call("POST", channels, fmt.Sprintf(`{"name":"codex","group_id":%q,"access_id":%q,"enabled":true,"credential_id":%q,"upstream_session_header":"sESSION-ID"}`, group, codex, codex), "", 422)
	for _, field := range []string{
		`"filter_client_metadata":null`, `"filter_client_metadata":1`, `"filter_client_metadata":"false"`,
		`"allowed_clients":null`, `"allowed_clients":"pi"`, `"allowed_clients":["pi",null]`, `"allowed_clients":["pi","pi"]`, `"allowed_clients":["other-client"]`,
		`"lock_session":null`, `"lock_session":1`, `"upstream_session_header":""`, `"upstream_session_header":"X: bad"`, `"upstream_session_header":"cOoKiE"`, `"upstream_session_header":true`,
		`"upstream_session_header":"x-Idempotency-KEY"`,
		`"upstream_user_agent":null`, `"upstream_user_agent":1`, `"upstream_user_agent":"Agent\r\nX: y"`, `"upstream_user_agent":"Agent\n"`,
		`"upstream_user_agent":"\u0000"`, `"upstream_user_agent":"A\tB"`, `"upstream_user_agent":"\u007f"`, `"upstream_user_agent":"测试"`,
		`"upstream_user_agent":"` + strings.Repeat("A", 1025) + `"`,
	} {
		call("POST", channels, base+","+field+"}", "", 422)
	}
	id := post(channels, base+"}", "id", 201)
	path := channels + "/" + id
	get := func(path string) *httptest.ResponseRecorder { t.Helper(); return call("GET", path, "", "", 200) }
	verify := func(w *httptest.ResponseRecorder, clients, lock, filter, header, ua string) {
		t.Helper()
		for _, field := range []string{`"allowed_clients":` + clients, `"lock_session":` + lock, `"filter_client_metadata":` + filter, `"upstream_session_header":` + header, `"upstream_user_agent":` + ua} {
			if !strings.Contains(w.Body.String(), field) {
				t.Fatalf("missing %s in %s", field, w.Body)
			}
		}
	}
	first := get(path)
	verify(first, `[]`, `false`, `false`, `null`, `""`)
	tag := first.Header().Get("ETag")
	const selected = `,"allowed_clients":["other","dsh","omp","zcode","grok_build","pi","opencode","claude_code","codex"]`
	const locked = `,"lock_session":true`
	const agent = `,"upstream_user_agent":" \tGateway/1 (test)  "`
	const header = `,"upstream_session_header":"X-Example-Session"`
	for _, fields := range []string{
		selected + locked + filtered, selected + header + filtered, locked + header + filtered,
		selected + locked + header, selected + locked + header + `,"filter_client_metadata":null`,
		selected + locked + header + `,"filter_client_metadata":"true"`,
	} {
		call("PUT", path, base+fields+agent+"}", tag, 422)
	}
	policy := base + selected + locked + header + filtered
	call("PUT", path, policy+"}", tag, 422)
	call("PUT", path, policy+`,"upstream_user_agent":null}`, tag, 422)
	call("PUT", path, policy+`,"upstream_user_agent":true}`, tag, 422)
	update := policy + agent + "}"
	call("PUT", path, update, "", 422)
	call("PUT", path, update, tag, 200)
	call("PUT", path, update, tag, 409)
	exec(`INSERT INTO upstream_credentials(id,name,kind,header_name,secret,allowed_base_urls) VALUES($1,'header','header','x-EXAMPLE-session','synthetic','["https://example.test"]')`, id)
	call("PUT", path, strings.Replace(update, `"credential_id":null`, `"credential_id":"`+id+`"`, 1), get(path).Header().Get("ETag"), 422)
	capBody := fmt.Sprintf(`{"channel_id":%q,"settings":{"operation":"responses","enabled":true,"available_models":["wire"],"request_compression":"default","test_model":null,"test_pricing_model_id":null,"auto_disable_allowed":false}}`, id)
	const templateUA = `{"version":1,"api_format":"open_ai_responses","request_headers":{"set":{"User-Agent":"Template/2"}}}`
	capID := post("routing/capabilities", strings.Replace(capBody, `{`, `{"override_document":`+templateUA+`,`, 1), "id", 201)
	stamp := get("routing/capabilities/" + capID).Header().Get("ETag")
	const override = `{"version":1,"api_format":"open_ai_responses","request_headers":{"set":{"x-example-session":"value"}}}`
	call("PUT", "routing/capabilities/"+capID, strings.Replace(capBody, `{`, `{"override_document":`+override+`,`, 1), stamp, 422)
	call("POST", "routing/capabilities/batch", fmt.Sprintf(`{"items":[{"id":%q,"updated_at":%s}],"changes":{"append_model":"new"}}`, capID, stamp), "", 200)
	const ordered = `["codex","claude_code","opencode","pi","grok_build","zcode","omp","dsh","other"]`
	for _, resource := range []string{path, channels, path + "/workspace", "routing/topology-summary"} {
		verify(get(resource), ordered, `true`, `true`, `"X-Example-Session"`, `"Gateway/1 (test)"`)
	}
	copyPath := channels + "/" + post(channels, strings.Replace(update, `"main"`, `"copy"`, 1), "id", 201)
	copyView := get(copyPath)
	verify(copyView, ordered, `true`, `true`, `"X-Example-Session"`, `"Gateway/1 (test)"`)
	call("DELETE", copyPath, "", copyView.Header().Get("ETag"), 200)
	call("GET", copyPath, "", "", 404)
	codexID := post(channels, fmt.Sprintf(`{"name":"codex","group_id":%q,"access_id":%q,"enabled":true,"credential_id":%q,"filter_client_metadata":true,"upstream_user_agent":"Codex channel"}`, group, codex, codex), "id", 201)
	verify(get(channels+"/"+codexID), `[]`, `false`, `true`, `null`, `"Codex channel"`)

	const caps = "routing/capabilities"
	withMode := func(body, mode string) string {
		return strings.Replace(body, `"settings":{`, `"settings":{"responses_continuation":`+mode+`,`, 1)
	}
	call("PUT", caps+"/"+capID, withMode(capBody, `"auto"`), get(caps+"/"+capID).Header().Get("ETag"), 422)
	legacy := strings.Replace(capBody, id, codexID, 1)
	for _, value := range []string{`null`, `""`, `"invalid"`, `1`} {
		call("POST", caps, withMode(legacy, value), "", 422)
	}
	observe := withMode(legacy, `"observe"`)
	capability := post(caps, observe, "id", 201)
	detail := caps + "/" + capability
	version := func() string { return get(detail).Header().Get("ETag") }
	prior := version()
	call("PUT", detail, legacy, prior, 200)
	call("PUT", detail, withMode(legacy, `"off"`), prior, 409)
	call("POST", caps+"/batch", fmt.Sprintf(`{"items":[{"id":%q,"updated_at":%s}],"changes":{"append_model":"new"}}`, capability, version()), "", 200)
	for _, path := range []string{detail, caps, channels + "/" + codexID + "/workspace"} {
		if !strings.Contains(get(path).Body.String(), `"responses_continuation":"observe"`) {
			t.Fatal(path)
		}
	}
	call("PUT", detail, withMode(legacy, `"auto"`), version(), 200)
	codexPath := channels + "/" + codexID
	rebound := strings.Replace(base, `"main"`, `"codex"`, 1) + `,"allowed_clients":[],"lock_session":false,"filter_client_metadata":false,"upstream_session_header":null,"upstream_user_agent":""}`
	call("PUT", codexPath, rebound, get(codexPath).Header().Get("ETag"), 200)
	call("PUT", detail, legacy, version(), 200)
	call("PUT", detail, observe, version(), 422)
	call("PUT", detail, withMode(legacy, `"auto"`), version(), 200)
	call("PUT", detail, withMode(legacy, `"off"`), version(), 200)
	if !strings.Contains(get(detail).Body.String(), `"responses_continuation":"off"`) {
		t.Fatal("explicit off lost")
	}

	const credentials = "routing/upstream-credentials"
	if !strings.Contains(get(credentials+"/"+codex).Body.String(), `"transport_kind":"rust"`) {
		t.Fatal("OAuth credential override missing from routing view")
	}
	const credential = `{"name":"agent","kind":"header","header_name":"UsEr-AgEnT","secret":"fixture","enabled":true,"allowed_base_urls":["https://example.test"]}`
	credID := post(credentials, credential, "id", 201)
	credPath := credentials + "/" + credID
	bound := fmt.Sprintf(`{"name":"bound","group_id":%q,"access_id":%q,"enabled":true,"credential_id":%q`, group, access, credID)
	call("POST", channels, bound+agent+"}", "", 422)
	post(channels, bound+"}", "id", 201)
	call("PUT", credPath, strings.Replace(credential, "UsEr-AgEnT", "X-Auth", 1), get(credPath).Header().Get("ETag"), 200)
	fixed := strings.Replace(bound, `"bound"`, `"fixed"`, 1)
	post(channels, fixed+`,"upstream_user_agent":"`+strings.Repeat("A", 1024)+`"}`, "id", 201)
	call("PUT", credPath, credential, get(credPath).Header().Get("ETag"), 422)

	exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status) SELECT $1,id,'test','test-only','active' FROM users WHERE email='owner@example.test'`, id)
	digest := make([]byte, 32)
	exec(`INSERT INTO session_channel_bindings(api_key_id,session_digest,channel_id,locked,revision) VALUES($1,$2,$1,true,7)`, id, digest)
	blank := policy + `,"upstream_user_agent":" \t "}`
	call("PUT", path, blank, get(path).Header().Get("ETag"), 200)
	verify(get(path), ordered, `true`, `true`, `"X-Example-Session"`, `""`)
	call("PUT", path, strings.Replace(blank, filtered, `,"filter_client_metadata":false`, 1), get(path).Header().Get("ETag"), 200)
	verify(get(path), ordered, `true`, `false`, `"X-Example-Session"`, `""`)
	check(db.QueryRow(`SELECT revision FROM session_channel_bindings WHERE api_key_id=$1 AND session_digest=$2 AND channel_id=$1 AND locked AND revision=7`, id, digest).Scan(new(int)))

	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	exec(`UPDATE channel_capabilities SET override_document=$1,updated_at=`+now, override)
	stamp = get("routing/capabilities/" + capID).Header().Get("ETag")
	call("POST", "routing/capabilities/batch", fmt.Sprintf(`{"items":[{"id":%q,"updated_at":%s}],"changes":{"append_model":"blocked"}}`, capID, stamp), "", 422)
	if get("routing/capabilities/"+capID).Header().Get("ETag") != stamp {
		t.Fatal("conflicting batch changed the capability")
	}

	clear := base + `,"allowed_clients":[],"lock_session":false,"filter_client_metadata":false,"upstream_session_header":null,"upstream_user_agent":""}`
	tag = get(path).Header().Get("ETag")
	old := rt.View()
	exec(`ALTER TABLE audit_logs RENAME TO unavailable_audit`)
	call("PUT", path, clear, tag, 500)
	exec(`ALTER TABLE unavailable_audit RENAME TO audit_logs`)
	verify(get(path), ordered, `true`, `false`, `"X-Example-Session"`, `""`)
	if ok, _ := rt.Confirm(old); !ok {
		t.Fatal("rolled-back mutation changed the published view")
	}
	cancel()
	w := call("PUT", path, clear, tag, 503)
	if ok, _ := rt.Confirm(old); ok || rt.View() != nil || w.Header().Get("X-Configuration-Outcome") != "pending" {
		t.Fatal("failed publication did not close the dispatch gate")
	}
	cleared := get(path)
	verify(cleared, `[]`, `false`, `false`, `null`, `""`)
	check(rt.Reload(ctx, db, sqlite))
	end = func() { exec(`UPDATE user_sessions SET revoked_at=created_at`) }
	call("PUT", path, update, cleared.Header().Get("ETag"), 403)
	var count int
	check(db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE object_type='logical_channel' AND action='update' AND actor_type='user'`).Scan(&count))
	if count != 5 {
		t.Fatalf("expected only the five committed updates in audit log, got %d", count)
	}
}
