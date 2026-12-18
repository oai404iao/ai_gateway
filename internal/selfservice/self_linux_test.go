package selfservice_test

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/selfservice"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	db     *sql.DB
	mux    *http.ServeMux
	token  string
	reload int
}

func setup(t *testing.T) *fixture {
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite://"+filepath.Join(dir, "test.db"))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	check(t, auth.BootstrapAdmin(ctx, db, true, "test@example.test", "owner", "correct horse battery"))
	pub, key, err := ed25519.GenerateKey(nil)
	check(t, err)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	check(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	check(t, err)
	cfg := auth.Config{Issuer: "issuer", Audience: "console", KeyID: "key", SigningKeyPath: filepath.Join(dir, "private.pem"), VerificationKeyPath: filepath.Join(dir, "public.pem"), AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	check(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0600))
	check(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	svc, err := auth.New(db, true, cfg)
	check(t, err)
	f := &fixture{db: db, mux: http.NewServeMux()}
	svc.Register(f.mux)
	selfservice.Register(f.mux, db, true, svc, func(context.Context) error { f.reload++; return nil })
	f.token = f.call(t, "POST", "auth/login", `{"email":"test@example.test","password":"correct horse battery"}`, "", 200)["access_token"].(string)
	return f
}
func (f *fixture) call(t *testing.T, method, path, body, etag string, status int) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.token)
	if etag != "" {
		req.Header.Set("If-Match", `"`+etag+`"`)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s: got %d want %d", method, path, w.Code, status)
	}
	var result map[string]any
	if status != 204 {
		check(t, json.Unmarshal(w.Body.Bytes(), &result))
	}
	return result
}
func (f *fixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	_, err := f.db.Exec(q, args...)
	check(t, err)
}
func TestKeyLifecycle(t *testing.T) {
	f := setup(t)
	group, policy := uuid.NewString(), uuid.NewString()
	body := `{"name":"self","allowed_group_ids":["` + group + `"],"allowed_channel_ids":[],"quota_limit_amount":"2.50"}`
	f.call(t, "POST", "me/api-keys", body, "", 422)
	f.exec(t, `INSERT INTO routing_groups(id,name) VALUES($1,'selected')`, group)
	f.exec(t, `INSERT INTO api_key_policies(id,name,allowed_group_ids) VALUES($1,'policy',$2)`, policy, `["`+group+`"]`)
	f.exec(t, `UPDATE users SET default_api_key_policy_id=$1,updated_at=ag_now() WHERE email='test@example.test'`, policy)
	opts := f.call(t, "GET", "me/api-key-options", "", "", 200)
	if len(opts["groups"].([]any)) != 1 {
		t.Fatal("missing selected group")
	}
	f.call(t, "POST", "me/api-keys", strings.Replace(body, group, uuid.NewString(), 1), "", 422)
	result := f.call(t, "POST", "me/api-keys", body, "", 201)
	id := result["id"].(string)
	path := "me/api-keys/" + id
	tag := func() string {
		var v string
		check(t, f.db.QueryRow(`SELECT updated_at FROM api_keys WHERE id=$1`, id).Scan(&v))
		return etag(t, v)
	}
	f.exec(t, `UPDATE api_key_policies SET enabled=FALSE,updated_at=ag_now() WHERE id=$1`, policy)
	update := strings.Replace(body, `"name":`, `"status":"disabled","name":`, 1)
	prev := tag()
	f.call(t, "PUT", path, update, prev, 200)
	f.call(t, "PUT", path, update, prev, 409)
	f.call(t, "PUT", path, strings.Replace(update, group, uuid.NewString(), 1), tag(), 422)
	f.call(t, "POST", path+"/revoke", `{"reason":"finished"}`, "", 200)
	f.call(t, "PUT", path, update, tag(), 409)
	f.call(t, "DELETE", path, "", tag(), 200)
	f.call(t, "POST", path+"/revoke", `{"reason":"already gone"}`, "", 404)
	var audits int
	check(t, f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE object_id=$1 AND CAST(after_redacted AS TEXT) NOT LIKE '%sk-%'`, id).Scan(&audits))
	if audits != 4 || f.reload != 4 {
		t.Fatalf("audits %d reload %d", audits, f.reload)
	}
}
func TestSessions(t *testing.T) {
	f := setup(t)
	f.call(t, "GET", "me/api-hosts", "", "", 200)
	f.call(t, "PATCH", "me", `{"display_name":"New Owner"}`, "", 200)
	f.call(t, "DELETE", "me/sessions/"+uuid.NewString(), "", "", 404)
	f.call(t, "DELETE", "me/sessions", "", "", 204)
	f.call(t, "POST", "me/password", `{"current_password":"incorrect horse","new_password":"a replacement password"}`, "", 401)
	f.call(t, "POST", "me/password", `{"current_password":"correct horse battery","new_password":"a replacement password"}`, "", 204)
	f.call(t, "GET", "me/api-hosts", "", "", 401)
}

func TestDirectGrantDoesNotExpandToGroup(t *testing.T) {
	f := setup(t)
	g, c, a, p := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.exec(t, `INSERT INTO routing_groups(id,name) VALUES($1,'private')`, g)
	f.exec(t, `INSERT INTO upstream_accesses(id,name,connector_kind,base_url) VALUES($1,'test','general','https://example.test')`, a)
	f.exec(t, `INSERT INTO upstream_channels(id,group_id,access_id,name) VALUES($1,$2,$3,'direct')`, c, g, a)
	f.exec(t, `INSERT INTO api_key_policies(id,name) VALUES($1,'direct policy')`, p)
	f.exec(t, `INSERT INTO api_key_policy_channel_grants(policy_id,channel_id) VALUES($1,$2)`, p, c)
	f.exec(t, `UPDATE users SET default_api_key_policy_id=$1,updated_at=ag_now() WHERE email='test@example.test'`, p)
	opts := f.call(t, "GET", "me/api-key-options", "", "", 200)
	if len(opts["groups"].([]any)) != 0 || len(opts["channels"].([]any)) != 1 {
		t.Fatal("direct scope mismatch")
	}
	f.call(t, "POST", "me/api-keys", `{"name":"invalid","allowed_group_ids":["`+g+`"],"allowed_channel_ids":[]}`, "", 422)
	body := `{"name":"direct","allowed_group_ids":[],"allowed_channel_ids":["` + c + `"]}`
	result := f.call(t, "POST", "me/api-keys", body, "", 201)
	id := result["id"].(string)
	var ts, created string
	check(t, f.db.QueryRow(`SELECT k.updated_at,d.created_at FROM api_keys k JOIN api_key_channel_grants d ON d.api_key_id=k.id WHERE k.id=$1 AND d.channel_id=$2`, id, c).Scan(&ts, &created))
	f.exec(t, `DELETE FROM api_key_policy_channel_grants WHERE policy_id=$1`, p)
	f.call(t, "PUT", "me/api-keys/"+id, strings.Replace(body, `"name":`, `"status":"active","name":`, 1), etag(t, ts), 200)
	var kept string
	check(t, f.db.QueryRow(`SELECT created_at FROM api_key_channel_grants WHERE api_key_id=$1`, id).Scan(&kept))
	if kept != created {
		t.Fatal("unchanged grant was reissued")
	}
}
func etag(t *testing.T, v string) string {
	tm, err := time.Parse(time.RFC3339Nano, v)
	check(t, err)
	return tm.UTC().Format("2006-01-02T15:04:05.000000Z")
}
