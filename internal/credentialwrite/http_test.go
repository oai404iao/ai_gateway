//go:build linux

package credentialwrite

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type accountImporter struct{ providertest.Provider }

const accountTarget = "https://accounts.test/verify"

func (p accountImporter) Descriptor() provider.Descriptor {
	d := p.Provider.Descriptor()
	d.Targets[provider.Import] = accountTarget
	return d
}

func (p accountImporter) Import(ctx context.Context, sender http.RoundTripper, in provider.ImportInput) (provider.ImportResult, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", accountTarget, nil)
	if err != nil {
		return provider.ImportResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+*in.Tokens.Access)
	res, err := sender.RoundTrip(req)
	if err != nil {
		return provider.ImportResult{}, err
	}
	defer res.Body.Close()
	var data providertest.CredentialData
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&data) != nil || data.WorkspaceID == "" {
		return provider.ImportResult{}, provider.ErrInvalid
	}
	in.Tokens.Identity.Account = &data.WorkspaceID
	in.Tokens.ProviderData, err = json.Marshal(data)
	return provider.ImportResult{Tokens: in.Tokens}, err
}

func TestCredentialLifecycle(t *testing.T) {
	testCredentialLifecycle(t, testutil.SQLite(t), true)
}

func TestCredentialLifecyclePostgres(t *testing.T) {
	testCredentialLifecycle(t, testutil.Postgres(t), false)
}

func testCredentialLifecycle(t *testing.T, db *sql.DB, sqlite bool) {
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	ctx := t.Context()
	check(auth.BootstrapAdmin(ctx, db, sqlite, "owner@example.test", "Owner", "correct horse battery"))
	cfg := testutil.AuthConfig(t)
	svc := testutil.Auth(t, db, sqlite, cfg)
	m := http.NewServeMux()
	svc.Register(m)
	published := 0
	modelCalls := 0
	wantTransport := transport.Go
	network := maintenance.Network{Send: func(o transport.Options, r *http.Request) (*http.Response, error) {
		if o.Kind != wantTransport {
			t.Fatalf("%s: got %s transport, want %s", r.URL.Path, o.Kind, wantTransport)
		}
		if r.URL.String() == accountTarget && r.Header.Get("Authorization") == "Bearer opaque" && strings.HasPrefix(o.PoolScope, "maintenance:") && !strings.Contains(o.PoolScope, providertest.Kind) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"workspace_id":"verified"}`))}, nil
		}
		modelCalls++
		if r.Header.Get("ChatGPT-Account-ID") == "workspace-b" {
			return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader(`{"error":"workspace-mismatch"}`))}, nil
		}
		if r.URL.Path != "/backend-api/codex/models" || r.Header.Get("Authorization") == "" {
			t.Fatal("invalid discovery request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"m"}]}`))}, nil
	}}
	handler{db: db, sqlite: sqlite, svc: svc, reload: func(context.Context) error { published++; return nil }, network: network}.register(m)
	token := ""
	call := func(method, path, body, tag string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if tag != "" {
			r.Header.Set("If-Match", tag)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable credentials")
		}
		if w.Code != status {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		var out map[string]any
		check(json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}
	const path = "routing/upstream-credentials/oauth"

	call("POST", path+"/export", `{}`, "", 401)
	token = call("POST", "auth/login", `{"email":"owner@example.test","password":"correct horse battery"}`, "", 200)["access_token"].(string)
	tag := func(id string) string {
		var v string
		check(db.QueryRow(`SELECT updated_at FROM oauth_credentials WHERE credential_id=$1`, id).Scan(&v))
		return `"` + v + `"`
	}
	call("POST", path+"/export", `{"credential_ids":["bad"],"credential_ids":[]}`, "", 422)
	call("POST", path+"/export", `{"include_proxies":null}`, "", 422)
	const oldInput = `{"label":"fixture","access_token":"fake.eyJzdWIiOiJ1MSJ9.test","refresh_token":"fake-refresh"}`
	input := strings.Replace(oldInput, `{`, `{"provider_kind":"codex",`, 1)
	call("POST", path, oldInput, "", 422)
	call("POST", path, strings.Replace(input, "codex", "missing", 1), "", 422)
	call("POST", path, strings.Replace(input, `{`, `{"transport_kind":"",`, 1), "", 422)
	call("POST", path, strings.Replace(input, `{`, `{"transport_kind":"Rust",`, 1), "", 422)
	call("POST", path, strings.Replace(input, `{`, `{"user_id":"wrong",`, 1), "", 422)
	call("POST", path, strings.Replace(input, `{`, `{"account_id":"workspace-a","provider_data":{"account_id":"workspace-b"},`, 1), "", 422)
	call("POST", path, strings.Replace(input, `{`, `{"user_id":"wrong","provider_data":{"user_id":"u1"},`, 1), "", 422)
	if modelCalls != 0 {
		t.Fatalf("conflicting identities triggered %d model requests", modelCalls)
	}
	ctx = provider.WithRegistry(ctx, builtin.New(accountImporter{}))
	wantTransport = transport.Rust
	imported := call("POST", path, `{"provider_kind":"test_subscription","label":"account","access_token":"opaque","refresh_token":"refresh","transport_kind":"rust"}`, "", 201)["id"].(string)
	var account, models string
	check(db.QueryRow(`SELECT account_id,available_models FROM oauth_credentials c JOIN upstream_credentials u ON u.id=c.credential_id WHERE credential_id=$1 AND u.transport_kind='rust'`, imported).Scan(&account, &models))
	if account != "verified" || models != "[]" || modelCalls != 0 {
		t.Fatalf("account=%q models=%q calls=%d", account, models, modelCalls)
	}
	wantTransport = transport.Go
	a := call("POST", path, input, "", 201)["id"].(string)
	check(db.QueryRow(`SELECT available_models FROM oauth_credentials WHERE credential_id=$1`, a).Scan(&models))
	if models != `["m"]` || modelCalls != 1 {
		t.Fatalf("Codex models=%q calls=%d", models, modelCalls)
	}
	first := tag(a)
	proxyID := uuid.NewString()
	_, err := db.Exec(`INSERT INTO proxies(id,name,proxy_url) VALUES($1,'egress','http://proxy.test:8080')`, proxyID)
	check(err)
	call("PUT", path+"/"+a, fmt.Sprintf(`{"enabled":false,"label":"renamed","proxy_id":%q,"quota_threshold_percent":80,"session_identity_mapping_enabled":false,"transport_kind":"rust"}`, proxyID), first, 200)
	call("DELETE", path+"/"+a, "", first, 409)
	for _, body := range []string{input, strings.Replace(input, `{`, `{"proxy_id":null,"transport_kind":null,`, 1)} {
		if id := call("POST", path, body, "", 200)["id"].(string); id != a {
			t.Fatal("identity changed")
		}
		var preserved bool
		check(db.QueryRow(`SELECT proxy_id IS NOT DISTINCT FROM $1 AND transport_kind='rust' AND NOT enabled AND NOT session_identity_mapping_enabled FROM upstream_credentials WHERE id=$2`, proxyID, a).Scan(&preserved))
		if !preserved {
			t.Fatal("reimport lost credential settings")
		}
	}

	secondInput := strings.Replace(input, "eyJzdWIiOiJ1MSJ9", "eyJzdWIiOiJ1MiJ9", 1)
	b := call("POST", path, strings.Replace(secondInput, `{`, `{"transport_kind":null,`, 1), "", 201)["id"].(string)
	batch := func(op, stamp string) string {
		return fmt.Sprintf(`{"operation":%q,"items":[{"id":"%s","updated_at":%s},{"id":"%s","updated_at":%s}]}`, op, a, tag(a), b, stamp)
	}
	call("POST", path+"/batch", batch("enable", first), "", 409)
	var active bool
	var generation int
	check(db.QueryRow(`SELECT u.enabled,c.refresh_generation FROM oauth_credentials c JOIN upstream_credentials u ON c.credential_id=u.id WHERE c.credential_id=$1`, a).Scan(&active, &generation))
	if active || generation != 2 {
		t.Fatal("batch escaped rollback or reimport re-enabled")
	}
	call("POST", path+"/batch", batch("enable", tag(b)), "", 200)
	call("POST", path+"/export", `{"provider_kind":""}`, "", 422)
	call("POST", path+"/export", `{"version":3,"provider_kind":"absent"}`, "", 422)
	call("POST", path+"/export", fmt.Sprintf(`{"provider_kind":"absent","credential_ids":[%q]}`, a), "", 404)
	other := uuid.NewString()
	_, e := db.Exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls) VALUES($1,'archived','oauth','absent','["https://example.test"]')`, other)
	check(e)
	_, e = db.Exec(`INSERT INTO oauth_credentials(credential_id,label,provider_kind,access_token,refresh_token,last_refreshed_at) VALUES($1,'archived','absent','opaque','refresh','2024-01-01T00:00:00.000000Z')`, other)
	check(e)
	archived := call("POST", path+"/export", `{"provider_kind":"absent","credential_ids":[]}`, "", 200)["credentials"].([]any)
	if len(archived) != 1 || archived[0].(map[string]any)["provider_kind"] != "absent" {
		t.Fatal("provider-scoped export crossed a provider boundary")
	}
	bundle := call("POST", path+"/export", `{}`, "", 200)
	mixed := bundle["credentials"].([]any)
	if bundle["type"] != "ai-gateway-oauth-credentials" || bundle["version"] != 4.0 || bundle["exported_at"] == nil || len(mixed) != 4 || mixed[0].(map[string]any)["provider_kind"] != "test_subscription" || mixed[1].(map[string]any)["provider_kind"] != "absent" || mixed[2].(map[string]any)["provider_kind"] != "codex" {
		t.Fatal("expected a mixed-provider v4 backup")
	}
	old := call("POST", path+"/export", `{"version":3}`, "", 200)
	if old["type"] != "ai-gateway-codex-credentials" || old["version"] != 3.0 || len(old["credentials"].([]any)) != 2 {
		t.Fatal("legacy export must remain Codex-only v3")
	}
	for _, export := range []map[string]any{old, bundle} {
		proxies := export["proxies"].([]any)
		if len(proxies) != 1 || proxies[0].(map[string]any)["proxy_key"] != proxyID {
			t.Fatalf("v%.0f export lost the credential proxy", export["version"])
		}
		for _, raw := range export["credentials"].([]any) {
			row := raw.(map[string]any)
			mapping, hasMapping := row["session_identity_mapping_enabled"]
			kind, hasTransport := row["transport_kind"]
			if hasMapping != (export["version"] == 4.0) || hasTransport != hasMapping {
				t.Fatal("mapping flag and transport should only appear in v4")
			}
			if row["user_id"] == "u1" && (row["proxy_key"] != proxyID || hasMapping && (mapping != false || kind != transport.Rust)) {
				t.Fatal("incorrect exported network or mapping settings")
			}
			if row["user_id"] == "u2" && kind != nil {
				t.Fatal("export froze the inherited transport")
			}
		}
	}
	call("POST", path+"/export", fmt.Sprintf(`{"credential_ids":["%s"]}`, uuid.NewString()), "", 404)
	out := call("POST", path+"/export", fmt.Sprintf(`{"credential_ids":["%s"],"include_proxies":false}`, a), "", 200)
	items := out["credentials"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["refresh_token"] != "fake-refresh" {
		t.Fatal("incorrect export")
	}
	item := items[0].(map[string]any)
	if item["proxy_key"] != nil || len(out["proxies"].([]any)) != 0 || item["transport_kind"] != transport.Rust {
		t.Fatal("excluding proxies should not affect transport")
	}
	if item["provider_kind"] != "codex" || item["provider_data"].(map[string]any)["user_id"] != "u1" {
		t.Fatal("missing provider identity in export")
	}
	_, e = db.Exec(`INSERT INTO credential_identity_mappings(credential_id,identity_type,client_identity,gateway_identity) VALUES($1,'session','first','a'),($2,'session','second','b')`, a, b)
	check(e)
	call("POST", path+"/batch", batch("delete", first), "", 409)
	var count int
	check(db.QueryRow(`SELECT count(*) FROM credential_identity_mappings`).Scan(&count))
	if count != 2 {
		t.Fatal("failed batch removed mappings")
	}
	call("DELETE", path+"/"+a, "", tag(a), 200)
	var cleaned bool
	check(db.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM credential_identity_mappings WHERE credential_id=$1) AND EXISTS(SELECT 1 FROM credential_identity_mappings WHERE credential_id=$2)`, a, b).Scan(&cleaned))
	if !cleaned {
		t.Fatal("delete must remove only the deleted credential's mappings")
	}
	var wiped bool
	check(db.QueryRow(`SELECT c.access_token='deleted' AND c.id_token='deleted' AND c.refresh_token='deleted' AND u.deleted_at IS NOT NULL AND c.deleted_at IS NOT NULL FROM oauth_credentials c JOIN upstream_credentials u ON c.credential_id=u.id WHERE u.id=$1`, a).Scan(&wiped))
	if !wiped {
		t.Fatal("secret retained")
	}
	check(db.QueryRow(`SELECT count(*) FROM audit_logs WHERE CAST(before_redacted AS TEXT) LIKE '%fake-%' OR CAST(after_redacted AS TEXT) LIKE '%fake-%'`).Scan(&count))
	if count != 0 || published != 8 {
		t.Fatalf("audit leaks=%d reload count=%d", count, published)
	}
	bound := strings.Replace(secondInput, `{`, fmt.Sprintf(`{"proxy_id":%q,"transport_kind":"rust",`, proxyID), 1)
	wantTransport = transport.Rust
	call("POST", path, bound, "", 200)
	wantTransport = transport.Go
	revision := func() string {
		t.Helper()
		var rev string
		check(db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1 AND proxy_id=$2 AND transport_kind='rust'`, b, proxyID).Scan(&rev))
		return rev
	}
	rev := revision()
	edit := fmt.Sprintf(`{"enabled":true,"label":"fixture","proxy_id":%q,"quota_threshold_percent":95}`, proxyID)
	call("PUT", path+"/"+b, strings.Replace(edit, `{`, `{"transport_kind":"unknown",`, 1), tag(b), 422)
	call("PUT", path+"/"+b, edit, tag(b), 200)
	if revision() != rev {
		t.Fatal("omitted transport invalidated revision")
	}
	reset := call("PUT", path+"/"+b, strings.Replace(edit, `{`, `{"transport_kind":null,`, 1), tag(b), 200)
	var inherited bool
	check(db.QueryRow(`SELECT transport_kind IS NULL AND revision=$1 FROM upstream_credentials WHERE id=$2`, rev, b).Scan(&inherited))
	var rawBefore, rawAfter []byte
	var before, after map[string]any
	check(db.QueryRow(`SELECT before_redacted,after_redacted FROM audit_logs WHERE correlation_id=$1`, reset["correlation_id"]).Scan(&rawBefore, &rawAfter))
	check(json.Unmarshal(rawBefore, &before))
	check(json.Unmarshal(rawAfter, &after))
	if kind, ok := after["transport_kind"]; !inherited || before["transport_kind"] != transport.Rust || !ok || kind != nil {
		t.Fatal("transport reset changed the credential generation or did not update the audit")
	}
	call("PUT", path+"/"+b, `{"enabled":true,"label":"fixture","proxy_id":null,"quota_threshold_percent":95}`, tag(b), 200)
	var unbound bool
	check(db.QueryRow(`SELECT proxy_id IS NULL FROM upstream_credentials WHERE id=$1`, b).Scan(&unbound))
	if !unbound {
		t.Fatal("explicit direct edit did not remove the proxy")
	}
	importAccount := func(account, claims string, status int) string {
		t.Helper()
		body := fmt.Sprintf(`{"provider_kind":"codex","label":%q,"account_id":%q,"access_token":"fake.%s.test","refresh_token":"fake-refresh"}`, account, account, base64.RawURLEncoding.EncodeToString([]byte(claims)))
		id, _ := call("POST", path, body, "", status)["id"].(string)
		return id
	}
	const email = `{"email":"same@example.test","https://api.openai.com/auth":{"chatgpt_account_is_fedramp":true}}`
	full := importAccount("partial", `{"email":"same@example.test","sub":"known"}`, 201)
	if importAccount("partial", email, 200) != full {
		t.Fatal("partial reimport replaced the credential")
	}
	importAccount("partial", `{}`, 409)
	var user, data string
	var fedramp bool
	check(db.QueryRow(`SELECT user_id,provider_data,is_fedramp,refresh_generation FROM oauth_credentials WHERE credential_id=$1`, full).Scan(&user, &data, &fedramp, &generation))
	var private struct {
		User string `json:"user_id"`
	}
	check(json.Unmarshal([]byte(data), &private))
	if !fedramp || generation != 1 {
		t.Fatalf("fedramp=%t generation=%d", fedramp, generation)
	}
	if user != "known" || private.User != user {
		t.Errorf("partial reimport diverged: structured=%q private=%q", user, private.User)
	}
	exact := importAccount("exact", `{}`, 201)
	if importAccount("exact", email, 200) != exact {
		t.Fatal("email enrichment replaced the credential")
	}
}
