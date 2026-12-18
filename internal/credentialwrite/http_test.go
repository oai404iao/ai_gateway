//go:build linux

package credentialwrite

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestCredentialLifecycle(t *testing.T) {
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir := t.TempDir()
	check(os.Chmod(dir, 0700))
	ctx := t.Context()
	db, e := store.Open(ctx, "sqlite://"+dir+"/data")
	check(e)
	defer db.Close()
	check(auth.BootstrapAdmin(ctx, db, true, "owner@example.test", "Owner", "correct horse battery"))
	pub, priv, e := ed25519.GenerateKey(nil)
	check(e)
	secret, e := x509.MarshalPKCS8PrivateKey(priv)
	check(e)
	public, e := x509.MarshalPKIXPublicKey(pub)
	check(e)
	cfg := auth.Config{Issuer: "gateway", Audience: "console", KeyID: "test", SigningKeyPath: dir + "/key", VerificationKeyPath: dir + "/pub", AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	check(os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret}), 0600))
	check(os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	svc, e := auth.New(db, true, cfg)
	check(e)
	m := http.NewServeMux()
	svc.Register(m)
	published := 0
	mock := &mockControl{user: "u1"}
	handler{db: db, sqlite: true, svc: svc, reload: func(context.Context) error { published++; return nil }, child: mock}.register(m)
	token := ""
	call := func(method, path, body, tag string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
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
	const path = "routing/upstream-credentials/codex"
	call("POST", path+"/export", `{}`, "", 401)
	token = call("POST", "auth/login", `{"email":"owner@example.test","password":"correct horse battery"}`, "", 200)["access_token"].(string)
	tag := func(id string) string {
		var v string
		check(db.QueryRow(`SELECT updated_at FROM codex_oauth_credentials WHERE channel_id=$1`, id).Scan(&v))
		return `"` + v + `"`
	}
	call("POST", path+"/export", `{"credential_ids":["bad"],"credential_ids":[]}`, "", 422)
	call("POST", path+"/export", `{"include_proxies":null}`, "", 422)
	const input = `{"label":"fixture","access_token":"fake-access","refresh_token":"fake-refresh"}`
	call("POST", path, `{"label":"fixture","access_token":"fake-access","refresh_token":"fake-refresh","user_id":"wrong"}`, "", 422)
	a := call("POST", path, input, "", 201)["id"].(string)
	first := tag(a)
	call("PUT", path+"/"+a, `{"enabled":false,"label":"renamed","proxy_id":null,"quota_threshold_percent":80}`, first, 200)
	call("DELETE", path+"/"+a, "", first, 409)
	if id := call("POST", path, input, "", 200)["id"].(string); id != a {
		t.Fatal("identity changed")
	}
	mock.user = "u2"
	b := call("POST", path, input, "", 201)["id"].(string)
	batch := func(stamp string) string {
		return fmt.Sprintf(`{"operation":"enable","items":[{"id":"%s","updated_at":%s},{"id":"%s","updated_at":%s}]}`, a, tag(a), b, stamp)
	}
	call("POST", path+"/batch", batch(first), "", 409)
	var active bool
	var generation int
	check(db.QueryRow(`SELECT enabled,refresh_generation FROM codex_oauth_credentials WHERE channel_id=$1`, a).Scan(&active, &generation))
	if active || generation != 1 {
		t.Fatal("batch escaped rollback or reimport re-enabled")
	}
	call("POST", path+"/batch", batch(tag(b)), "", 200)
	call("POST", path+"/export", fmt.Sprintf(`{"credential_ids":["%s"]}`, uuid.NewString()), "", 404)
	out := call("POST", path+"/export", fmt.Sprintf(`{"credential_ids":["%s"],"include_proxies":false}`, a), "", 200)
	items := out["credentials"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["refresh_token"] != "fake-refresh" {
		t.Fatal("incorrect export")
	}
	call("DELETE", path+"/"+a, "", tag(a), 200)
	var wiped bool
	check(db.QueryRow(`SELECT c.access_token='deleted' AND c.id_token='deleted' AND c.refresh_token='deleted' AND u.deleted_at IS NOT NULL AND c.deleted_at IS NOT NULL FROM codex_oauth_credentials c JOIN upstream_credentials u ON c.channel_id=u.id WHERE u.id=$1`, a).Scan(&wiped))
	if !wiped {
		t.Fatal("secret retained")
	}
	var count int
	check(db.QueryRow(`SELECT count(*) FROM audit_logs WHERE before_redacted LIKE '%fake-%' OR after_redacted LIKE '%fake-%'`).Scan(&count))
	if count != 0 || published != 6 {
		t.Fatalf("audit leaks=%d reload count=%d", count, published)
	}
}

type mockControl struct{ user string }

func (m *mockControl) Control(ctx context.Context, cmd string, in, out any) error {
	return m.ControlProxy(ctx, cmd, in, nil, out)
}

func (m *mockControl) ControlProxy(_ context.Context, cmd string, _, _, out any) error {
	var data any
	switch cmd {
	case "oauth.endpoints/v1":
		data = map[string]string{"responses_base_url": "https://mock.invalid/api"}
	case "parse_identity":
		data = map[string]string{"user_id": m.user}
	case "parse_expiration":
		data = nil
	case "models":
		data = []string{"m"}
	default:
		return invalid
	}
	b, _ := json.Marshal(data)
	return json.Unmarshal(b, out)
}
