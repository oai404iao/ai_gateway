package network

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/topology"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdminNetwork(t *testing.T) {
	testAdmin(t, testutil.SQLite(t), true)
}

func TestAdminNetworkPostgres(t *testing.T) {
	testAdmin(t, testutil.Postgres(t), false)
}

func testAdmin(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	cfg := testutil.AuthConfig(t)
	must(t, auth.BootstrapAdmin(ctx, db, sqlite, "owner@example.test", "Owner", "test login credentials"))
	exec := func(q string, args ...any) { t.Helper(); _, err := db.Exec(q, args...); must(t, err) }
	user, group, channel, access := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,display_name,password_hash) SELECT $1,'user@example.test','User',password_hash FROM users WHERE role='admin'`, user)
	svc := testutil.Auth(t, db, sqlite, cfg)
	m := http.NewServeMux()
	svc.Register(m)
	var runtime routing.Runtime
	topology.Register(m, db, sqlite, svc, &runtime)
	reloads := 0
	Register(m, db, sqlite, svc, func(ctx context.Context) error { reloads++; return runtime.Reload(ctx, db, sqlite) })
	call := func(method, path, token, tag, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if tag != "" {
			r.Header.Set("If-Match", tag)
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String(), "SENSITIVE") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	login := func(name string) string {
		var res struct {
			Token string `json:"access_token"`
		}
		w := call("POST", "auth/login", "", "", fmt.Sprintf(`{"email":"%s@example.test","password":"test login credentials"}`, name), 200)
		must(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res.Token
	}
	admin, member := login("owner"), login("user")
	const credential = "routing/upstream-credentials"
	const proxy = "network/proxies"
	const template = "transforms/templates"
	for route := range resources {
		call("POST", route, "", "", "{}", 401)
		call("POST", route, member, "", "{}", 403)
	}
	create := func(path, body string) string {
		t.Helper()
		w := call("POST", path, admin, "", body, 201)
		var v map[string]string
		must(t, json.Unmarshal(w.Body.Bytes(), &v))
		if len(v["id"]) != 36 || len(v["correlation_id"]) != 36 {
			t.Fatal("invalid mutation response")
		}
		return v["id"]
	}
	tag := func(path string) string {
		t.Helper()
		w := call("GET", path, admin, "", "", 200)
		if w.Header().Get("ETag") == "" {
			t.Fatal("missing ETag")
		}
		return w.Header().Get("ETag")
	}
	const key = `{"name":"key","kind":"header","header_name":"X-API-Key","allowed_base_urls":["HTTPS://EXAMPLE.TEST:443/v1/"],"secret":"SENSITIVE","enabled":true}`
	withTransport := func(body, value string) string {
		return strings.Replace(body, `{`, `{"transport_kind":`+value+`,`, 1)
	}
	for _, bad := range []string{
		withTransport(key, `"Rust"`),
		withTransport(key, `""`),
		withTransport(key, `false`),
		strings.Replace(key, `"name":`, `"quota_threshold_percent":101,"name":`, 1),
		strings.Replace(key, `"name":`, `"provider_kind":null,"name":`, 1),
		strings.Replace(key, "X-API-Key", "Authorization", 1),
		strings.Replace(key, "X-API-Key", "X-Forwarded-For", 1),
		strings.Replace(key, `"SENSITIVE"`, `null`, 1),
		strings.Replace(key, "header\"", "host_oauth\"", 1),
		strings.Replace(key, "HTTPS://", "https://u:p@", 1),
		strings.Replace(key, "SENSITIVE", `x\r\ny`, 1)} {
		call("POST", credential, admin, "", bad, 422)
	}
	if sqlite {
		exec(`CREATE TRIGGER abort_audit BEFORE INSERT ON audit_logs BEGIN SELECT RAISE(ABORT,'test'); END`)
		call("POST", credential, admin, "", key, 500)
		exec(`DROP TRIGGER abort_audit`)
		var n int
		must(t, db.QueryRow(`SELECT count(*) FROM upstream_credentials`).Scan(&n))
		if n != 0 || reloads != 0 {
			t.Fatal("rollback failed")
		}
	}
	for _, input := range []string{
		strings.Replace(key, `"key"`, `"omitted"`, 1),
		withTransport(strings.Replace(key, `"key"`, `"inherited"`, 1), `null`),
	} {
		path := credential + "/" + create(credential, input)
		if !strings.Contains(call("GET", path, admin, "", "", 200).Body.String(), `"transport_kind":null`) {
			t.Fatal("inherited transport was stored as an explicit override")
		}
	}
	kid := create(credential, withTransport(key, `"rust"`))
	path := credential + "/" + kid
	old := tag(path)
	update := strings.Replace(key, `"secret":"SENSITIVE",`, "", 1)
	call("PUT", path, admin, "", update, 422)
	call("PUT", path, admin, old, strings.Replace(update, `{`, `{"quota_threshold_percent":85,`, 1), 200)
	gotCred := call("GET", path, admin, "", "", 200).Body.String()
	if !strings.Contains(gotCred, `"quota_threshold_percent":85`) || !strings.Contains(gotCred, `"session_identity_mapping_enabled":false`) || !strings.Contains(gotCred, `"transport_kind":"rust"`) {
		t.Fatalf("credential settings unexpected: %s", gotCred)
	}
	var revBefore, revAfter string
	must(t, db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, kid).Scan(&revBefore))
	call("PUT", path, admin, tag(path), strings.Replace(update, `{`, `{"session_identity_mapping_enabled":true,`, 1), 200)
	gotCred = call("GET", path, admin, "", "", 200).Body.String()
	if !strings.Contains(gotCred, `"session_identity_mapping_enabled":true`) {
		t.Fatalf("credential session_identity_mapping_enabled not updated: %s", gotCred)
	}
	must(t, db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, kid).Scan(&revAfter))
	if revBefore == revAfter {
		t.Fatal("credential revision did not change when toggling session_identity_mapping_enabled")
	}
	call("PUT", path, admin, tag(path), withTransport(update, `"invalid"`), 422)
	for _, value := range []string{`"rust"`, `"go"`, `null`} {
		call("PUT", path, admin, tag(path), withTransport(update, value), 200)
		var rev string
		must(t, db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, kid).Scan(&rev))
		gotCred = call("GET", path, admin, "", "", 200).Body.String()
		if rev != revAfter || !strings.Contains(gotCred, `"transport_kind":`+value) {
			t.Fatalf("transport %s: revision changed=%v, credential=%s", value, rev != revAfter, gotCred)
		}
	}
	call("DELETE", path, admin, old, "", 409)
	var secret, header string
	var scopes []byte
	must(t, db.QueryRow(`SELECT secret,header_name,allowed_base_urls FROM upstream_credentials WHERE id=$1`, kid).Scan(&secret, &header, &scopes))
	if secret != "SENSITIVE" || header != "x-api-key" || string(scopes) != `["https://example.test/v1"]` {
		t.Fatal("credential changed unexpectedly")
	}
	const draft = `{"name":"proxy","proxy_url":"socks5://proxy.test:1080","enabled":true,"username":"user","password":"SENSITIVE","no_proxy_hosts":["*.EXAMPLE.TEST","::1"]}`
	for _, bad := range []string{
		strings.Replace(draft, "*.EXAMPLE.TEST", "*", 1),
		strings.Replace(draft, "proxy.test", "private@proxy.test", 1),
		strings.Replace(draft, "socks5", "socks4", 1),
		strings.Replace(draft, `"password":"SENSITIVE",`, "", 1)} {
		call("POST", proxy, admin, "", bad, 422)
	}
	pid := create(proxy, draft)
	pp := proxy + "/" + pid
	ptag := tag(pp)
	preserve := strings.Replace(draft, `"username":"user","password":"SENSITIVE",`, "", 1)
	call("PUT", pp, admin, ptag, strings.Replace(preserve, "proxy.test", "other.test", 1), 422)
	call("PUT", pp, admin, ptag, preserve, 200)
	must(t, db.QueryRow(`SELECT password FROM proxies WHERE id=$1`, pid).Scan(&secret))
	if secret != "SENSITIVE" {
		t.Fatal("omitted password lost")
	}
	call("PUT", pp, admin, tag(pp), strings.Replace(draft, `"username":"user","password":"SENSITIVE"`, `"username":null,"password":null`, 1), 200)
	var cleared bool
	must(t, db.QueryRow(`SELECT (username IS NULL AND password IS NULL) FROM proxies WHERE id=$1`, pid).Scan(&cleared))
	if !cleared {
		t.Fatal("credentials not cleared")
	}
	exec(`INSERT INTO routing_groups(id,name) VALUES($1,'Test')`, group)
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	exec(`INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES($1,'Test','general','https://example.test/v1')`, access)
	exec(`UPDATE upstream_credentials SET proxy_id=$1,updated_at=`+now+` WHERE id=$2`, pid, kid)
	exec(`INSERT INTO upstream_channels(id,group_id,access_id,name,credential_id,enabled,upstream_session_header) VALUES($1,$2,$3,'Test',$4,FALSE,'X-Session-Id')`, channel, group, access, kid)
	if !strings.Contains(call("GET", "routing/logical-channels/"+channel, admin, "", "", 200).Body.String(), `"session_identity_mapping_enabled":true`) {
		t.Fatal("logical channel did not reflect credential session_identity_mapping_enabled")
	}
	call("PUT", path, admin, tag(path), strings.Replace(update, "X-API-Key", "x-sESSion-ID", 1), 422)
	must(t, db.QueryRow(`SELECT header_name FROM upstream_credentials WHERE id=$1`, kid).Scan(&header))
	if header != "x-api-key" {
		t.Fatal("conflicting credential change was not rolled back")
	}
	call("PUT", path, admin, tag(path), strings.Replace(update, "v1/", "v10/", 1), 422)
	exec(`INSERT INTO credential_identity_mappings(credential_id,identity_type,client_identity,gateway_identity) VALUES($1,'turn','client','gateway')`, kid)
	call("DELETE", path, admin, tag(path), "", 409)
	call("DELETE", pp, admin, tag(pp), "", 409)
	exec(`UPDATE upstream_channels SET credential_id=NULL,updated_at=`+now+` WHERE id=$1`, channel)
	exec(`UPDATE upstream_credentials SET proxy_id=NULL,updated_at=`+now+` WHERE id=$1`, kid)
	call("DELETE", pp, admin, tag(pp), "", 200)
	call("DELETE", path, admin, tag(path), "", 200)
	call("GET", path, admin, "", "", 404)
	must(t, db.QueryRow(`SELECT (secret IS NULL AND NOT enabled AND deleted_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM credential_identity_mappings WHERE credential_id=$1)) FROM upstream_credentials WHERE id=$1`, kid).Scan(&cleared))
	if !cleared {
		t.Fatal("credential or identity mappings retained after deletion")
	}
	const doc = `{"name":"template","enabled":true,"document":{"version":1,"api_format":"open_ai_responses"}}`
	call("POST", template, admin, "", strings.Replace(doc, "open_ai_responses", "unknown", 1), 422)
	tid := create(template, doc)
	tp := template + "/" + tid
	exec(`INSERT INTO channel_capabilities(id,channel_id,operation,config_template_id) VALUES($1,$2,'responses',$3)`, uuid.NewString(), channel, tid)
	conflict := strings.Replace(doc, `"version":1`, `"version":1,"request_headers":{"rename":{"X-Old":"x-SeSSion-Id"}}`, 1)
	call("PUT", tp, admin, tag(tp), conflict, 422)
	call("PUT", tp, admin, tag(tp), `{"name":"other","enabled":true}`, 200)
	if !strings.Contains(call("GET", tp, admin, "", "", 200).Body.String(), "open_ai_responses") {
		t.Fatal("omitted document lost")
	}
	call("PUT", tp, admin, tag(tp), `{"name":"other","enabled":true,"document":{}}`, 200)
	var audits int
	must(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE actor_role='admin' AND object_type IN ('proxy','upstream_credential','config_template') AND CAST(before_redacted AS TEXT) NOT LIKE '%SENSITIVE%' AND CAST(after_redacted AS TEXT) NOT LIKE '%SENSITIVE%'`).Scan(&audits))
	if audits != 16 || reloads != 16 {
		t.Fatal(audits, reloads)
	}
}
