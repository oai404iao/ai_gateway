//go:build linux

package credentialwrite

import (
	"context"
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
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	ctx := t.Context()
	db := testutil.SQLite(t)
	check(auth.BootstrapAdmin(ctx, db, true, "owner@example.test", "Owner", "correct horse battery"))
	cfg := testutil.AuthConfig(t)
	svc := testutil.Auth(t, db, true, cfg)
	m := http.NewServeMux()
	svc.Register(m)
	published := 0
	modelCalls := 0
	network := maintenance.Network{Send: func(o transport.Options, r *http.Request) (*http.Response, error) {
		if r.URL.String() == accountTarget && r.Header.Get("Authorization") == "Bearer opaque" && strings.HasPrefix(o.PoolScope, "maintenance:") && !strings.Contains(o.PoolScope, providertest.Kind) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"workspace_id":"verified"}`))}, nil
		}
		modelCalls++
		if r.Header.Get("ChatGPT-Account-ID") == "workspace-b" {
			return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader(`{"error":"workspace-mismatch"}`))}, nil
		}
		if o.Kind != "go" || r.URL.Path != "/backend-api/codex/models" || r.Header.Get("Authorization") == "" {
			t.Fatal("invalid discovery request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"m"}]}`))}, nil
	}}
	handler{db: db, sqlite: true, svc: svc, reload: func(context.Context) error { published++; return nil }, network: network}.register(m)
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
	call("POST", path, strings.Replace(input, `{`, `{"user_id":"wrong",`, 1), "", 422)
	call("POST", path, strings.Replace(input, `{`, `{"account_id":"workspace-a","provider_data":{"account_id":"workspace-b"},`, 1), "", 422)
	call("POST", path, strings.Replace(input, `{`, `{"user_id":"wrong","provider_data":{"user_id":"u1"},`, 1), "", 422)
	if modelCalls != 0 {
		t.Fatalf("conflicting identities triggered %d model requests", modelCalls)
	}
	ctx = provider.WithRegistry(ctx, builtin.New(accountImporter{}))
	imported := call("POST", path, `{"provider_kind":"test_subscription","label":"account","access_token":"opaque","refresh_token":"refresh"}`, "", 201)["id"].(string)
	var account, models string
	check(db.QueryRow(`SELECT account_id,available_models FROM oauth_credentials WHERE credential_id=$1`, imported).Scan(&account, &models))
	if account != "verified" || models != "[]" || modelCalls != 0 {
		t.Fatalf("account=%q models=%q calls=%d", account, models, modelCalls)
	}
	a := call("POST", path, input, "", 201)["id"].(string)
	check(db.QueryRow(`SELECT available_models FROM oauth_credentials WHERE credential_id=$1`, a).Scan(&models))
	if models != `["m"]` || modelCalls != 1 {
		t.Fatalf("Codex models=%q calls=%d", models, modelCalls)
	}
	first := tag(a)
	call("PUT", path+"/"+a, `{"enabled":false,"label":"renamed","proxy_id":null,"quota_threshold_percent":80}`, first, 200)
	call("DELETE", path+"/"+a, "", first, 409)
	if id := call("POST", path, input, "", 200)["id"].(string); id != a {
		t.Fatal("identity changed")
	}

	b := call("POST", path, strings.Replace(input, "eyJzdWIiOiJ1MSJ9", "eyJzdWIiOiJ1MiJ9", 1), "", 201)["id"].(string)
	batch := func(stamp string) string {
		return fmt.Sprintf(`{"operation":"enable","items":[{"id":"%s","updated_at":%s},{"id":"%s","updated_at":%s}]}`, a, tag(a), b, stamp)
	}
	call("POST", path+"/batch", batch(first), "", 409)
	var active bool
	var generation int
	check(db.QueryRow(`SELECT u.enabled,c.refresh_generation FROM oauth_credentials c JOIN upstream_credentials u ON c.credential_id=u.id WHERE c.credential_id=$1`, a).Scan(&active, &generation))
	if active || generation != 1 {
		t.Fatal("batch escaped rollback or reimport re-enabled")
	}
	call("POST", path+"/batch", batch(tag(b)), "", 200)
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
	call("POST", path+"/export", fmt.Sprintf(`{"credential_ids":["%s"]}`, uuid.NewString()), "", 404)
	out := call("POST", path+"/export", fmt.Sprintf(`{"credential_ids":["%s"],"include_proxies":false}`, a), "", 200)
	items := out["credentials"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["refresh_token"] != "fake-refresh" {
		t.Fatal("incorrect export")
	}
	item := items[0].(map[string]any)
	if item["provider_kind"] != "codex" || item["provider_data"].(map[string]any)["user_id"] != "u1" {
		t.Fatal("missing provider identity in export")
	}
	call("DELETE", path+"/"+a, "", tag(a), 200)
	var wiped bool
	check(db.QueryRow(`SELECT c.access_token='deleted' AND c.id_token='deleted' AND c.refresh_token='deleted' AND u.deleted_at IS NOT NULL AND c.deleted_at IS NOT NULL FROM oauth_credentials c JOIN upstream_credentials u ON c.credential_id=u.id WHERE u.id=$1`, a).Scan(&wiped))
	if !wiped {
		t.Fatal("secret retained")
	}
	var count int
	check(db.QueryRow(`SELECT count(*) FROM audit_logs WHERE before_redacted LIKE '%fake-%' OR after_redacted LIKE '%fake-%'`).Scan(&count))
	if count != 0 || published != 7 {
		t.Fatalf("audit leaks=%d reload count=%d", count, published)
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
