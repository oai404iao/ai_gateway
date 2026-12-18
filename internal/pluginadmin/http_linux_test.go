package pluginadmin

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const rowID = "12345678-0000-4000-8000-123456789012"

type stub struct{}

func (stub) Digest() string { return strings.Repeat("a", 64) }
func (stub) Control(_ context.Context, command string, meta, out any) error {
	switch command {
	case "settings.describe/v1":
		return json.Unmarshal([]byte(`{"schema_version":1,"fields":[{"key":"workspace_path"}],"defaults":{"workspace_path":"/workspace"}}`), out)
	case "settings.validate/v1":
		in := meta.(input)
		data, _ := json.Marshal(object{"valid": in.Schema == 1 && len(in.Values) == 1 && strings.HasPrefix(string(in.Values["workspace_path"]), `"/`)})
		return json.Unmarshal(data, out)
	case "settings.compile/v1":
		data, _ := json.Marshal(object{"config": meta.(input).Values})
		return json.Unmarshal(data, out)
	}
	return fmt.Errorf("unexpected command %s", command)
}

func TestPluginSettings(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "gateway.sqlite"))
	must(t, err)
	defer db.Close()
	exercise(t, db, true)
}
func exercise(t *testing.T, db *sql.DB, sqlite bool) {
	var err error
	must(t, auth.BootstrapAdmin(t.Context(), db, sqlite, "owner@example.test", "Owner", "temporary test password"))
	_, err = db.Exec(`INSERT INTO users(id,email,display_name,password_hash) SELECT '` + rowID + `','user@example.test','Member',password_hash FROM users WHERE role='admin'`)
	must(t, err)
	pub, key, err := ed25519.GenerateKey(nil)
	must(t, err)
	priv, err := x509.MarshalPKCS8PrivateKey(key)
	must(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	must(t, err)
	dir := t.TempDir()
	cfg := auth.Config{Issuer: "test", Audience: "console", KeyID: "test", SigningKeyPath: filepath.Join(dir, "private"), VerificationKeyPath: filepath.Join(dir, "public"), AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	must(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}), 0600))
	must(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	svc, err := auth.New(db, sqlite, cfg)
	must(t, err)
	mux := http.NewServeMux()
	svc.Register(mux)
	reloads := 0
	var child control = stub{}
	if exe := os.Getenv("GATEWAY_TEST_CONNECTOR"); exe != "" {
		data, err := os.ReadFile(exe)
		must(t, err)
		c, err := connector.New(t.Context(), exe, fmt.Sprintf("%x", sha256.Sum256(data)))
		must(t, err)
		defer c.Close()
		child = c
	}
	h := handler{db: db, sqlite: sqlite, auth: svc, child: child, reload: func(context.Context) error { reloads++; return nil }}
	h.register(mux)
	login := func(user string) string {
		t.Helper()
		req := httptest.NewRequest("POST", "/console/v1/auth/login", strings.NewReader(`{"email":"`+user+`@example.test","password":"temporary test password"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var res struct {
			Token string `json:"access_token"`
		}
		must(t, json.Unmarshal(w.Body.Bytes(), &res))
		if res.Token == "" {
			t.Fatal("login rejected", w.Code)
		}
		return res.Token
	}
	admin, user := login("owner"), login("user")
	call := func(method, route, bearer, authz, tag, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, root+route, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		if authz != "" {
			req.Header.Set("X-Plugin-Authorization", authz)
		}
		if tag != "" {
			req.Header.Set("If-Match", tag)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned %d, wanted %d", method, route, w.Code, status)
		}
		return w
	}
	reauth := func() string {
		w := call("POST", "/reauth", admin, "", "", `{"password":"temporary test password"}`, 200)
		var result struct {
			Token string `json:"token"`
		}
		must(t, json.Unmarshal(w.Body.Bytes(), &result))
		return result.Token
	}
	call("GET", "", user, "", "", "", 403)
	call("GET", "/general/settings", admin, "", "", "", 404)
	call("GET", "/codex", admin, "", "", "", 200)
	call("GET", "", admin, "", "", "", 200)
	call("GET", "/other", admin, "", "", "", 404)
	call("POST", "/reauth", admin, "", "", `{"password":"bad test password"}`, 401)
	const route = "/codex/settings"
	first := call("GET", route, admin, "", "", "", 200)
	etag := first.Header().Get("ETag")
	var current view
	must(t, json.Unmarshal(first.Body.Bytes(), &current))
	if etag == "" || current.Schema != 1 || current.Digest != child.Digest() {
		t.Fatal("settings descriptor")
	}
	var workspace struct {
		Tag string `json:"settings_etag"`
	}
	w := call("GET", "/codex/workspace", admin, "", "", "", 200)
	must(t, json.Unmarshal(w.Body.Bytes(), &workspace))
	if workspace.Tag != etag {
		t.Fatal("workspace mismatch")
	}
	current.Values["workspace_path"] = json.RawMessage(`"/sensitive-workspace"`)
	payload, err := json.Marshal(current.input)
	must(t, err)
	token := reauth()
	other := login("owner")
	call("PUT", route, other, token, etag, string(payload), 401)
	call("PUT", route, admin, token, etag, string(payload), 401)
	call("PUT", route, admin, reauth(), etag, `{"schema_version":1,"values":{}}`, 422)
	token = reauth()
	call("PUT", route, admin, token, etag, string(payload), 200)
	call("PUT", route, admin, token, etag, string(payload), 401)
	call("PUT", route, admin, reauth(), etag, string(payload), 409)
	updated := call("GET", route, admin, "", "", "", 200)
	if updated.Header().Get("ETag") == etag || !strings.Contains(updated.Body.String(), "/sensitive-workspace") || reloads != 1 {
		t.Fatal("not published")
	}
	var after string
	must(t, db.QueryRow(`SELECT after_redacted FROM audit_logs WHERE object_type='plugin' AND action='update' AND actor_role='admin'`).Scan(&after))
	if strings.Contains(after, "sensitive-workspace") || strings.Contains(after, token) {
		t.Fatal("unsafe audit")
	}
	h.reload = func(context.Context) error { return fmt.Errorf("reload failed") }
	call("PUT", route, admin, reauth(), updated.Header().Get("ETag"), string(payload), 503)
	if w = call("GET", "/codex", admin, "", "", "", 200); !strings.Contains(w.Body.String(), `"status":"unavailable"`) {
		t.Fatal("misleading runtime status")
	}
	h.child = nil
	call("GET", "/codex", admin, "", "", "", 404)
	list := call("GET", "", admin, "", "", "", 200)
	var plugins []plugin
	must(t, json.Unmarshal(list.Body.Bytes(), &plugins))
	if len(plugins) != 1 || plugins[0].ID != "general" || !plugins[0].BuiltIn {
		t.Fatal("unexpected inventory without connector")
	}
	for i := 0; i < 5; i++ {
		call("POST", "/reauth", admin, "", "", `{"password":"bad test password"}`, 401)
	}
	call("POST", "/reauth", admin, "", "", `{"password":"bad test password"}`, 429)
}
