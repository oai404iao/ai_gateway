package invitations_test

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

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/invitations"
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
	invitations.Register(f.mux, db, true, svc, func(context.Context) error { f.reload++; return nil })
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

const codeSettings = `"name":"early access","enabled":true,"max_uses":1,"user_group_id":"00000000-0000-0000-0000-000000000101","initial_balance_amount":"20.125"`
const rawCode = "My-long-test-code"

func TestCodeLifecycle(t *testing.T) {
	f := setup(t)
	route := "registration-invitation-codes"
	body := `{` + codeSettings + `,"invitation_code":" ` + rawCode + ` "}`
	created := f.call(t, "POST", route, body, "", 201)
	if created["invitation_code"] != rawCode {
		t.Fatal("code normalization")
	}
	id := created["id"].(string)
	f.call(t, "POST", route, body, "", 409)
	var ts string
	check(t, f.db.QueryRow(`SELECT updated_at FROM registration_invitation_codes WHERE id=$1`, id).Scan(&ts))
	dt, err := time.Parse(time.RFC3339Nano, ts)
	check(t, err)
	tag := dt.UTC().Format(time.RFC3339Nano)
	patch := `{` + strings.Replace(codeSettings, "early access", "new name", 1) + `}`
	if _, ok := f.call(t, "PUT", route+"/"+id, patch, tag, 200)["invitation_code"]; ok {
		t.Fatal("code returned after creation")
	}
	f.call(t, "PUT", route+"/"+id, patch, tag, 409)
	register := `{"email":"new@example.test","display_name":"New","password":"a different password","invitation_code":"` + rawCode + `"}`
	f.call(t, "POST", "auth/register", strings.Replace(register, rawCode, strings.ToLower(rawCode), 1), "", 422)
	f.call(t, "POST", "auth/register", strings.Replace(register, "new@example.test", "test@example.test", 1), "", 409)
	session := f.call(t, "POST", "auth/register", register, "", 200)
	f.token = session["access_token"].(string)
	me := f.call(t, "GET", "me", "", "", 200)
	if me["balance_amount"] != "20.12500000" || me["role"] != "user" {
		t.Fatal("wrong initial user values")
	}
	f.call(t, "POST", route, body, "", 403)
	f.call(t, "POST", "auth/register", strings.ReplaceAll(register, "new@example.test", "extra@example.test"), "", 422)
	var used int
	check(t, f.db.QueryRow(`SELECT used_count FROM registration_invitation_codes WHERE id=$1`, id).Scan(&used))
	if used != 1 {
		t.Fatal("wrong code use count")
	}
	checkAudits(t, f.db, rawCode, "a different password")
}

func checkAudits(t *testing.T, db *sql.DB, secrets ...string) {
	t.Helper()
	rows, err := db.Query(`SELECT CAST(before_redacted AS TEXT),CAST(after_redacted AS TEXT) FROM audit_logs`)
	check(t, err)
	defer rows.Close()
	n := 0
	for rows.Next() {
		var before, after string
		check(t, rows.Scan(&before, &after))
		for _, v := range append(secrets, "$argon2") {
			if strings.Contains(before+after, v) {
				t.Fatal("secret in audit log")
			}
		}
		n++
	}
	check(t, rows.Err())
	if n < 4 {
		t.Fatal("audit history incomplete")
	}
}

func TestInvitationLifecycle(t *testing.T) {
	f := setup(t)
	actor := f.token
	invite := f.call(t, "POST", "users", `{"display_name":"invitee","email":"invitee@example.test","role":"user"}`, "", 201)
	uid := invite["user_id"].(string)
	base := "users/" + uid
	first := invite["invitation_token"].(string)
	body := `{"current_password":"correct horse battery"}`
	f.call(t, "POST", base+"/temporary-password", body, "", 422)
	next := f.call(t, "POST", base+"/invitation", "", "", 201)["invitation_token"].(string)
	activate := func(token string, status int) map[string]any {
		return f.call(t, "POST", "auth/activate-invitation", `{"invitation_token":"`+token+`","password":"chosen password"}`, "", status)
	}
	activate(first, 401)
	session := activate(next, 200)
	activate(next, 401)
	f.call(t, "POST", base+"/invitation", "", "", 422)
	f.token = session["access_token"].(string)
	f.call(t, "GET", "me", "", "", 200)
	f.call(t, "POST", base+"/temporary-password", body, "", 403)
	f.token = actor
	f.call(t, "POST", base+"/temporary-password", strings.Replace(body, "correct", "incorrect", 1), "", 403)
	temporary := f.call(t, "POST", base+"/temporary-password", body, "", 201)["temporary_password"].(string)
	f.token = session["access_token"].(string)
	f.call(t, "GET", "me", "", "", 401)
	login := f.call(t, "POST", "auth/login", `{"email":"invitee@example.test","password":"`+temporary+`"}`, "", 200)
	f.token = login["access_token"].(string)
	f.call(t, "GET", "me", "", "", 403)
	f.call(t, "POST", "auth/complete-password-reset", `{"new_password":"permanent user password"}`, "", 200)
	checkAudits(t, f.db, first, next, temporary, "correct horse battery", "chosen password")
}

func TestConcurrentRedemption(t *testing.T) {
	f := setup(t)
	f.call(t, "POST", "registration-invitation-codes", `{`+codeSettings+`,"invitation_code":"`+rawCode+`"}`, "", 201)
	start := make(chan struct{})
	responses := make(chan int, 2)
	for _, name := range []string{"alice", "bob"} {
		go func() {
			<-start
			req := httptest.NewRequest("POST", "/console/v1/auth/register", strings.NewReader(`{"email":"`+name+`@example.test","display_name":"`+name+`","password":"enrollment password","invitation_code":"`+rawCode+`"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			f.mux.ServeHTTP(w, req)
			responses <- w.Code
		}()
	}
	close(start)
	a, b := <-responses, <-responses
	if min(a, b) != 200 || max(a, b) != 422 {
		t.Fatalf("expected one signup, one rejection, got %d %d", a, b)
	}
	var users, uses, events int
	check(t, f.db.QueryRow(`SELECT (SELECT count(*) FROM users WHERE display_name IN ('alice','bob')),(SELECT used_count FROM registration_invitation_codes WHERE name='early access'),(SELECT count(*) FROM audit_logs WHERE action='register')`).Scan(&users, &uses, &events))
	if users != 1 || uses != 1 || events != 1 {
		t.Fatal("last use not atomic")
	}
}
