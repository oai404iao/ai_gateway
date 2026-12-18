package adminwrite

import (
	"context"
	"crypto/ed25519"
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

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/identity"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdminWrites(t *testing.T) {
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
	privateKey, err := x509.MarshalPKCS8PrivateKey(priv)
	must(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	must(t, err)
	cfg := auth.Config{Issuer: "gw", Audience: "console", KeyID: "identity", SigningKeyPath: filepath.Join(dir, "private"), VerificationKeyPath: filepath.Join(dir, "public"), AccessTokenTTLSeconds: 600, RefreshTokenTTLSeconds: 1800}
	must(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey}), 0600))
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
	var runtime routing.Runtime
	identity.Register(m, db, sqlite, svc, func(ctx context.Context) error { return runtime.Reload(ctx, db, sqlite) })
	reloads := 0
	Register(m, db, sqlite, svc, func(ctx context.Context) error { reloads++; return runtime.Reload(ctx, db, sqlite) })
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
	write := func(method, path, body, etag, token string, status int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if etag != "" {
			req.Header.Set("If-Match", etag)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		var v map[string]any
		must(t, json.Unmarshal(w.Body.Bytes(), &v))
		return v
	}
	tag := func(path string) string { t.Helper(); return call(path, admin, "", 200).Header().Get("ETag") }
	userPath := "users/" + user
	initial := tag(userPath)
	if sqlite {
		exec(`CREATE TRIGGER abort_admin_audit BEFORE INSERT ON audit_logs BEGIN SELECT RAISE(ABORT,'test'); END`)
		write("PATCH", userPath, `{"balance_amount":"123.12345678"}`, initial, admin, 500)
		exec(`DROP TRIGGER abort_admin_audit`)
		if tag(userPath) != initial || reloads != 0 {
			t.Fatal("audit failure committed user change")
		}
	}
	write("PATCH", userPath, `{"display_name":"X","status":null}`, initial, admin, 422)
	write("PATCH", userPath, `{"balance_amount":"123.12345678"}`, initial, member, 403)
	write("PATCH", userPath, `{"balance_amount":"0.000000001"}`, initial, admin, 422)
	write("PATCH", userPath, `{"role":"user","role":"admin"}`, initial, admin, 422)
	write("PATCH", userPath, `{"balance_amount":"123.12345678"}`, initial, admin, 200)
	write("PATCH", userPath, `{"status":"suspended"}`, initial, admin, 409)
	var owner string
	must(t, db.QueryRow(`SELECT id FROM users WHERE role='admin' AND NOT is_system`).Scan(&owner))
	write("DELETE", "users/"+owner, "", tag("users/"+owner), admin, 409)
	batch := func(v string) string {
		return fmt.Sprintf(`{"items":[{"id":"%s","updated_at":%s},{"id":"%s","updated_at":%s}],"changes":{"balance":{"operation":"decrease","amount":"0.00000001"}}}`, user, tag(userPath), owner, v)
	}
	write("POST", "users/batch", batch(`"2001-01-01T00:00:00Z"`), "", admin, 409)
	write("POST", "users/batch", batch(tag("users/"+owner)), "", admin, 200)
	var balance string
	must(t, db.QueryRow(`SELECT CAST(balance_amount AS TEXT) FROM users WHERE id=$1`, user).Scan(&balance))
	if balance != "123.12345677" {
		t.Fatal(balance)
	}
	input := fmt.Sprintf(`{"name":"Custom","allowed_group_ids":[],"allowed_channel_ids":["%s"],"enabled":true}`, channel)
	p := write("POST", "api-key-policies", input, "", admin, 201)["id"].(string)
	policyPath := "api-key-policies/" + p
	write("PUT", policyPath, strings.Replace(input, "Custom", "Updated", 1), tag(policyPath), admin, 200)
	groupBody := fmt.Sprintf(`{"name":"Custom","default_api_key_policy_id":"%s","visible_codex_quota_group_ids":["%s"]}`, p, group)
	g := write("POST", "user-groups", groupBody, "", admin, 201)["id"].(string)
	groupPath := "user-groups/" + g
	write("PUT", groupPath, strings.Replace(groupBody, "Custom", "Updated", 1), tag(groupPath), admin, 200)
	write("PATCH", userPath, fmt.Sprintf(`{"user_group_id":"%s","default_api_key_policy_id":null}`, g), tag(userPath), admin, 200)
	write("DELETE", groupPath, "", tag(groupPath), admin, 200)
	write("DELETE", "user-groups/"+defaultUser, "", tag("user-groups/"+defaultUser), admin, 409)
	keyBody := fmt.Sprintf(`{"name":"key","user_id":"%s","permissions":["proxy"],"allowed_group_ids":["%s"],"allowed_channel_ids":[]}`, user, group)
	var key struct{ ID, Secret string }
	must(t, json.Unmarshal(call("api-keys", admin, keyBody, 201).Body.Bytes(), &key))
	keyPath := "api-keys/" + key.ID
	update := fmt.Sprintf(`{"name":"changed","status":"active","permissions":["models.read"],"allowed_group_ids":[],"allowed_channel_ids":["%s"],"quota_limit_amount":"1.1000"}`, channel)
	write("PUT", keyPath, update, tag(keyPath), admin, 200)
	current := runtime.Current().Authenticate(key.Secret)
	if current == nil || len(current.Channels) != 1 || current.Channels[0] != channel || len(current.Groups) != 0 || current.Permissions[0] != "models.read" {
		t.Fatal("grants not published")
	}
	write("DELETE", keyPath, "", tag(keyPath), admin, 200)
	if runtime.Current().Authenticate(key.Secret) != nil {
		t.Fatal("deleted key authenticates")
	}
	write("PATCH", userPath, `{"status":"suspended"}`, tag(userPath), admin, 200)
	call("me", member, "", 401)
	write("DELETE", userPath, "", tag(userPath), admin, 200)
	call(userPath, admin, "", 404)
	var n int
	must(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE actor_type='user' AND (CAST(before_redacted AS TEXT) LIKE $1 OR CAST(after_redacted AS TEXT) LIKE $2)`, "%"+key.Secret+"%", "%"+key.Secret+"%").Scan(&n))
	if n != 0 {
		t.Fatal("audit leaked secret")
	}
	if reloads != 12 {
		t.Fatal(reloads)
	}
}
