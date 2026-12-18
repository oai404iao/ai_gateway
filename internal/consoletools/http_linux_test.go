package consoletools

import (
	"crypto/ed25519"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestConsoleTools(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "gateway.db"))
	must(t, err)
	defer db.Close()
	testAdmin(t, db, true)
}

func testAdmin(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(nil)
	must(t, err)
	key, err := x509.MarshalPKCS8PrivateKey(priv)
	must(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	must(t, err)
	cfg := auth.Config{Issuer: "gw", Audience: "console", KeyID: "identity", SigningKeyPath: filepath.Join(dir, "private"), VerificationKeyPath: filepath.Join(dir, "public"), AccessTokenTTLSeconds: 600, RefreshTokenTTLSeconds: 1800}
	must(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600))
	must(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	must(t, auth.BootstrapAdmin(ctx, db, sqlite, "owner@example.test", "Owner", "test login credentials"))
	exec := func(q string, args ...any) { t.Helper(); _, err := db.Exec(q, args...); must(t, err) }
	user, group, channel, access, policy := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO api_key_policies(id,name) VALUES($1,'Policy')`, policy)
	exec(`INSERT INTO users(id,email,display_name,password_hash,default_api_key_policy_id) SELECT $1,'user@example.test','Test%User',password_hash,$2 FROM users WHERE role='admin'`, user, policy)
	exec(`INSERT INTO routing_groups(id,name) VALUES($1,'Test')`, group)
	exec(`INSERT INTO upstream_accesses(id,name,connector_kind,base_url) VALUES($1,'Test','general','https://example.test')`, access)
	exec(`INSERT INTO upstream_channels(id,group_id,access_id,name) VALUES($1,$2,$3,'Test')`, channel, group, access)
	svc, err := auth.New(db, sqlite, cfg)
	must(t, err)
	m := http.NewServeMux()
	svc.Register(m)
	Register(m, db, sqlite, svc)
	call := func(path, token, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	login := func(name string) string {
		var res struct {
			Token string `json:"access_token"`
		}
		w := call("auth/login", "", fmt.Sprintf(`{"email":"%s@example.test","password":"test login credentials"}`, name), 200)
		must(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res.Token
	}
	admin, member := login("owner"), login("user")
	exec(`INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES($1,'wire','Test model',1000000,'2','1','0','3',$2)`, uuid.NewString(), time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"))
	exec(`INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls) VALUES($1,'Test credential','bearer','hidden-secret','["https://example.test"]')`, uuid.NewString())
	call("search?q=test", "", "", 401)
	call("search?q=test", member, "", 403)
	call("search?q=test&limit=1&limit=2", admin, "", 400)
	search := func(q string) []item {
		t.Helper()
		res := call("search?"+q, admin, "", 200)
		var result struct {
			Items []item `json:"items"`
		}
		must(t, json.Unmarshal(res.Body.Bytes(), &result))
		if result.Items == nil || strings.Contains(res.Body.String(), "hidden-secret") {
			t.Fatal("invalid items")
		}
		return result.Items
	}
	if len(search("q=+")) != 0 || len(search("q=hidden-secret")) != 0 || len(search("q=%25")) != 1 {
		t.Fatal("search must match literal visible fields only")
	}
	matches := search("q=+TeST+&limit=99")
	if len(matches) != 7 {
		t.Fatalf("unexpected search results: %v", matches)
	}
	for i, k := range []string{"model", "logical_channel", "routing_group", "upstream_access", "upstream_credential", "user", "user"} {
		if matches[i].Kind != k || !strings.HasSuffix(matches[i].Href, matches[i].ID) {
			t.Fatal(matches)
		}
	}
	if len(search("q=test&limit=0")) != 1 {
		t.Fatal("limit not clamped")
	}
	var calls atomic.Int32
	var mode atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	defer target.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Scheme != "http" || r.URL.Host != lookupHost || r.URL.Path != "/json/" || r.URL.Query().Get("fields") != fields || r.URL.Query().Get("lang") != "en" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected lookup request")
		}
		auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("test-user:test-password"))
		if mode.Load() == 1 {
			auth = ""
		}
		if r.Header.Get("Proxy-Authorization") != auth {
			t.Error("unexpected proxy credentials")
		}
		switch mode.Load() {
		case 2:
			http.Redirect(w, r, target.URL, 302)
			return
		case 3:
			w.WriteHeader(500)
			fmt.Fprint(w, "test-password")
			return
		case 4:
			fmt.Fprint(w, strings.Repeat("x", maxBody+1))
			return
		case 5:
			w.Header().Set("X-TTL", "60")
			w.WriteHeader(429)
			return
		}
		w.Header().Set("X-RL", "44")
		w.Header().Set("X-TTL", "60")
		fmt.Fprint(w, `{"status":"success","query":"203.0.113.10","regionName":" California ","district":" ","lat":34.5,"proxy":true,"message":"ignored","extra":"ignored"}`)
	}))
	defer proxy.Close()
	id := uuid.NewString()
	hosts := `'["ip-api.com"]'`
	if !sqlite {
		hosts = `ARRAY['ip-api.com']`
	}
	exec(`INSERT INTO proxies(id,name,proxy_url,username,password,enabled,no_proxy_hosts) VALUES($1,'draft',$2,'test-user','test-password',false,`+hosts+`)`, id, proxy.URL)
	draft := fmt.Sprintf(`{"proxy_id":"%s","proxy_url":"%s/"}`, id, proxy.URL)
	const testPath = "network/proxies/test"
	call(testPath, "", draft, 401)
	call(testPath, member, draft, 403)
	test := func(raw string, status int) map[string]any {
		t.Helper()
		res := call(testPath, admin, raw, status)
		if strings.Contains(res.Body.String(), "test-password") || strings.Contains(res.Body.String(), "test-user") {
			t.Fatal("leaked credentials")
		}
		var obj map[string]any
		must(t, json.Unmarshal(res.Body.Bytes(), &obj))
		return obj
	}
	if got := test(strings.Replace(draft, proxy.URL, target.URL, 1), 422); got["error"] != "proxy_test_credentials_required" {
		t.Fatal(got)
	}
	test(strings.Replace(draft, id, uuid.NewString(), 1), 404)
	test(strings.Replace(draft, "{", `{"url":"http://other.invalid",`, 1), 422)
	test(strings.Replace(draft, "{", `{"proxy_url":"http://other.invalid",`, 1), 422)
	if calls.Load() != 0 {
		t.Fatal("invalid inputs dialed proxy")
	}
	result := test(draft, 200)
	if result["region_name"] != "California" || result["district"] != nil || result["ip"] != "203.0.113.10" || result["proxy"] != true || result["rate_limit_remaining"] != float64(44) || len(result) != 25 {
		t.Fatal(result)
	}
	mode.Store(1)
	test(strings.Replace(draft, "{", `{"username":null,"password":null,`, 1), 200)
	for _, n := range []int32{2, 3, 4} {
		mode.Store(n)
		test(draft, 502)
	}
	mode.Store(5)
	test(draft, 429)
	before := calls.Load()
	test(draft, 429)
	if calls.Load() != before {
		t.Fatal("cooldown bypassed")
	}
}
