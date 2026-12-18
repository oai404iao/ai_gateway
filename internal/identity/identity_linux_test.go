package identity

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
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdminIdentity(t *testing.T) {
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
	var runtime routing.Runtime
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
	for _, resource := range []string{"users", "user-groups", "api-key-policies", "api-keys"} {
		call(resource, "", "", 401)
		call(resource, member, "", 403)
		call(resource, admin, "", 200)
	}
	first := call("users?limit=1", admin, "", 200)
	var page struct {
		Total int
		Next  string `json:"next_cursor"`
		Items []map[string]any
	}
	must(t, json.Unmarshal(first.Body.Bytes(), &page))
	if page.Total != 2 || page.Next == "" || len(page.Items) != 1 {
		t.Fatal("wrong first page")
	}
	next := call("users?cursor="+page.Next, admin, "", 200)
	if strings.Contains(next.Body.String(), page.Items[0]["id"].(string)) {
		t.Fatal("cursor repeated row")
	}
	call("api-keys?cursor="+page.Next, admin, "", 422)
	call("users?role=user&cursor="+page.Next, admin, "", 422)
	filtered := call("users?q=%25", admin, "", 200)
	if !strings.Contains(filtered.Body.String(), user) || strings.Contains(filtered.Body.String(), "Owner") {
		t.Fatal("wildcard not escaped")
	}
	for _, path := range []string{"users/" + user, "api-key-policies/" + policy, "user-groups/00000000-0000-0000-0000-000000000101"} {
		w := call(path, admin, "", 200)
		if w.Header().Get("ETag") == "" || strings.Contains(w.Body.String(), "password_hash") {
			t.Fatal("missing ETag or leaked hash")
		}
	}
	input := fmt.Sprintf(`{"user_id":"%s","name":"Client","permissions":["proxy","models.read"],"allowed_group_ids":["%s"],"allowed_channel_ids":["%s"],"quota_limit_amount":"12.34000000","requests_per_minute":20}`, user, group, channel)
	call("api-keys", member, input, 403)
	for _, bad := range []string{
		strings.Replace(input, `"name":`, `"name":"duplicate","name":`, 1),
		strings.Replace(input, `"name":`, `"Name":`, 1),
		strings.Replace(input, channel, uuid.NewString(), 1), strings.Replace(input, group, uuid.NewString(), 1), strings.Replace(input, "proxy", "admin", 1), strings.Replace(input, "models.read", "proxy", 1), strings.Replace(input, "12.34000000", "0.000000001", 1)} {
		call("api-keys", admin, bad, 422)
	}
	if sqlite {
		exec(`CREATE TRIGGER abort_audit BEFORE INSERT ON audit_logs BEGIN SELECT RAISE(ABORT,'test'); END`)
		call("api-keys", admin, input, 500)
		exec(`DROP TRIGGER abort_audit`)
	}
	var count int
	must(t, db.QueryRow(`SELECT (SELECT count(*) FROM api_keys)+(SELECT count(*) FROM api_key_channel_grants)`).Scan(&count))
	if count != 0 || reloads != 0 {
		t.Fatal("mutation escaped rollback")
	}
	w := call("api-keys", admin, input, 201)
	var created struct{ ID, Secret string }
	must(t, json.Unmarshal(w.Body.Bytes(), &created))
	if !strings.HasPrefix(created.Secret, "sk-") || len(created.Secret) != 67 || !validID(created.ID) {
		t.Fatal("invalid secret or id")
	}
	k := runtime.Current().Authenticate(created.Secret)
	if k == nil || !slices.Equal(k.Groups, []string{group}) || !slices.Equal(k.Channels, []string{channel}) || k.RPM != 20 || k.Quota.FloatString(2) != "12.34" {
		t.Fatal("published permissions mismatch")
	}
	for _, path := range []string{"api-keys/" + created.ID, "api-keys?user_id=" + user + "&status=active&q=Client"} {
		if !strings.Contains(call(path, admin, "", 200).Body.String(), created.Secret) || strings.Contains(call(path, member, "", 403).Body.String(), created.Secret) {
			t.Fatal("secret access mismatch")
		}
	}
	revoke := "api-keys/" + created.ID + "/revoke"
	call(revoke, member, `{"reason":"denied"}`, 403)
	call(revoke, admin, `{"reason":" "}`, 422)
	call(revoke, admin, `{"reason":"retired"}`, 200)
	call(revoke, admin, `{"reason":"retired"}`, 409)
	if runtime.Current().Authenticate(created.Secret) != nil || reloads != 2 {
		t.Fatal("revoked key still usable")
	}
	must(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE object_id=$1 AND actor_user_id IN (SELECT id FROM users WHERE role='admin') AND action IN ('create','revoke') AND CAST(after_redacted AS TEXT) NOT LIKE '%sk-%'`, created.ID).Scan(&count))
	if count != 2 {
		t.Fatal("missing or unredacted audit")
	}
}
