package auth_test

import (
	"crypto/ed25519"
	"crypto/sha256"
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

	"github.com/golang-jwt/jwt/v5"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/store"
)

const loginBody = `{"email":"Owner@example.test","password":"correct horse battery"}`
const userID = "15151515-1515-4515-8515-151515151515"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	db     *sql.DB
	mux    *http.ServeMux
	public ed25519.PublicKey
}

func setup(t *testing.T) fixture {
	t.Helper()
	data := t.TempDir()
	check(t, os.Chmod(data, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(data, "gateway.sqlite"))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	hash, err := auth.HashPassword("correct horse battery")
	check(t, err)
	_, err = db.Exec(`INSERT INTO users(id,email,display_name,password_hash,status,role,auth_version,password_change_required,balance_amount,created_at,updated_at) VALUES($1,'owner@example.test','Owner',$2,'active','admin',1,FALSE,'1.234','2025-01-01T00:00:00.000000Z','2025-01-01T00:00:00.000000Z')`, userID, hash)
	check(t, err)
	pub, priv, err := ed25519.GenerateKey(nil)
	check(t, err)
	dir := t.TempDir()
	private, err := x509.MarshalPKCS8PrivateKey(priv)
	check(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	check(t, err)
	cfg := auth.Config{Issuer: "gateway", Audience: "console", KeyID: "test", SigningKeyPath: filepath.Join(dir, "secret.pem"), VerificationKeyPath: filepath.Join(dir, "public.pem"), AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	check(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0600))
	check(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	service, err := auth.New(db, true, cfg)
	check(t, err)
	mux := http.NewServeMux()
	service.Register(mux)
	return fixture{db, mux, pub}
}

type session struct {
	Token string `json:"access_token"`
	Type  string `json:"token_type"`
	TTL   int    `json:"expires_in"`
	User  struct {
		Change bool `json:"password_change_required"`
	} `json:"user"`
	Cookie *http.Cookie `json:"-"`
}

func (f fixture) call(t *testing.T, route, body string, session session, want int) *httptest.ResponseRecorder {
	t.Helper()
	method := "POST"
	if route == "me" {
		method = "GET"
	}
	r := httptest.NewRequest(method, "/console/v1/"+route, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if session.Token != "" {
		r.Header.Set("Authorization", "Bearer "+session.Token)
	}
	if session.Cookie != nil {
		r.AddCookie(session.Cookie)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: got status %d (expected %d), cache=%q", route, w.Code, want, w.Header().Get("Cache-Control"))
	}
	return w
}

func readSession(t *testing.T, w *httptest.ResponseRecorder) session {
	t.Helper()
	var s session
	check(t, json.Unmarshal(w.Body.Bytes(), &s))
	cs := w.Result().Cookies()
	if len(cs) != 1 || cs[0].Name != "__Host-ai_gateway_refresh" || !cs[0].Secure || !cs[0].HttpOnly || cs[0].Path != "/" || cs[0].SameSite != http.SameSiteLaxMode || cs[0].MaxAge <= 0 || s.Token == "" || s.Type != "Bearer" {
		t.Fatal("invalid session response")
	}
	s.Cookie = cs[0]
	return s
}

func TestLoginRotateReplayLogout(t *testing.T) {
	f := setup(t)
	s := readSession(t, f.call(t, "auth/login", loginBody, session{}, 200))
	if s.TTL != 900 || s.User.Change {
		t.Fatal("wrong session scope")
	}
	token, err := jwt.Parse(s.Token, func(*jwt.Token) (any, error) { return f.public, nil }, jwt.WithIssuer("gateway"), jwt.WithAudience("console"), jwt.WithValidMethods([]string{"EdDSA"}))
	check(t, err)
	c := token.Claims.(jwt.MapClaims)
	if token.Header["kid"] != "test" || c["aud"] != "console" || c["sub"] != userID || c["role"] != "admin" || c["session_purpose"] != "normal" || c["auth_version"] != float64(1) {
		t.Fatal("access contract changed")
	}
	var hash []byte
	check(t, f.db.QueryRow(`SELECT refresh_token_hash FROM user_sessions WHERE id=$1`, c["sid"]).Scan(&hash))
	expected := sha256.Sum256([]byte(s.Cookie.Value))
	if string(hash) != string(expected[:]) {
		t.Fatal("refresh hash does not match cookie")
	}
	me := f.call(t, "me", "", s, 200)
	if !strings.Contains(me.Body.String(), `"balance_amount":"1.23400000"`) || strings.Contains(me.Body.String(), "password") {
		t.Fatal("incorrect profile")
	}
	next := readSession(t, f.call(t, "auth/refresh", "", s, 200))
	if next.Cookie.Value == s.Cookie.Value {
		t.Fatal("refresh did not rotate")
	}
	f.call(t, "me", "", next, 200)
	f.call(t, "auth/refresh", "", s, 401)
	f.call(t, "me", "", next, 401)
	f.call(t, "auth/refresh", "", next, 401)
	s = readSession(t, f.call(t, "auth/login", loginBody, session{}, 200))
	logout := f.call(t, "auth/logout", "", s, 204)
	if logout.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("refresh cookie not cleared")
	}
	f.call(t, "me", "", s, 401)
}

func TestRestrictedSession(t *testing.T) {
	f := setup(t)
	_, err := f.db.Exec(`UPDATE users SET password_change_required=TRUE,temporary_password_issued_at=ag_now(),temporary_password_expires_at=$1,updated_at=ag_now()`, time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05.000000Z"))
	check(t, err)
	s := readSession(t, f.call(t, "auth/login", loginBody, session{}, 200))
	if s.TTL > 60 || s.Cookie.MaxAge > 60 || !s.User.Change {
		t.Fatal("temporary password scope not enforced")
	}
	f.call(t, "me", "", s, 403)
	f.call(t, "auth/complete-password-reset", `{"new_password":"correct horse battery"}`, s, 422)
	next := readSession(t, f.call(t, "auth/complete-password-reset", `{"new_password":"a newly selected password"}`, s, 200))
	f.call(t, "me", "", next, 200)
	f.call(t, "auth/refresh", "", s, 401)
	f.call(t, "auth/login", loginBody, session{}, 401)
	var n int
	check(t, f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='complete_password_reset' AND actor_user_id=$1`, userID).Scan(&n))
	if n != 1 {
		t.Fatalf("reset audit count %d", n)
	}
}

func TestInvalidLoginAndAccess(t *testing.T) {
	f := setup(t)
	f.call(t, "auth/login", `{"unknown":true}`, session{}, 422)
	f.call(t, "auth/login", strings.Repeat(" ", 17000), session{}, 413)
	f.call(t, "auth/refresh", "", session{}, 401)
	s := readSession(t, f.call(t, "auth/login", loginBody, session{}, 200))
	f.call(t, "me", "", session{Token: s.Token + "x"}, 401)
	_, err := f.db.Exec(`UPDATE users SET auth_version=auth_version+1,updated_at=ag_now()`)
	check(t, err)
	f.call(t, "me", "", s, 401)
	for i := 0; i < 10; i++ {
		f.call(t, "auth/login", strings.Replace(loginBody, "Owner", "missing", 1), session{}, 401)
	}
	f.call(t, "auth/login", strings.Replace(loginBody, "Owner", "missing", 1), session{}, 429)
}

func TestAdminCLI(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	_, err := f.db.Exec(`UPDATE users SET role='user',updated_at=ag_now()`)
	check(t, err)
	if auth.ResetAdminPassword(ctx, f.db, true, "owner@example.test", "not an administrator") == nil {
		t.Fatal("reset a non-admin")
	}
	check(t, auth.BootstrapAdmin(ctx, f.db, true, "admin@example.test", "Admin", "correct horse battery"))
	if auth.BootstrapAdmin(ctx, f.db, true, "second@example.test", "Second", "another good password") == nil {
		t.Fatal("second bootstrap succeeded")
	}
	body := strings.Replace(loginBody, "Owner", "admin", 1)
	s := readSession(t, f.call(t, "auth/login", body, session{}, 200))
	check(t, auth.ResetAdminPassword(ctx, f.db, true, "ADMIN@example.test", "a different password"))
	f.call(t, "me", "", s, 401)
	f.call(t, "auth/refresh", "", s, 401)
	f.call(t, "auth/login", body, session{}, 401)
	f.call(t, "auth/login", strings.Replace(body, "correct horse battery", "a different password", 1), session{}, 200)
	var n int
	check(t, f.db.QueryRow(`SELECT count(*) FROM audit_logs a JOIN users u ON a.object_id=u.id WHERE a.actor_type='system' AND a.action IN ('reset_password','bootstrap') AND u.user_group_id='00000000-0000-0000-0000-000000000102' AND u.auth_version=2 AND CAST(a.after_redacted AS TEXT) NOT LIKE '%argon2%'`).Scan(&n))
	if n != 2 {
		t.Fatalf("administrator audit count %d", n)
	}
}
