package diagnostics

import (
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
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdminDiagnostics(t *testing.T) {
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
	user := uuid.NewString()
	exec(`INSERT INTO users(id,email,display_name,password_hash) SELECT $1,'user@example.test','User',password_hash FROM users WHERE role='admin'`, user)
	svc, err := auth.New(db, sqlite, cfg)
	must(t, err)
	m := http.NewServeMux()
	svc.Register(m)
	s, err := New(dir, 4096, 0)
	must(t, err)
	defer s.Close()
	s.Register(m, svc)
	call := func(method, path, token, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")

		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != status || status != 200 && strings.Contains(w.Body.String(), "SENSITIVE") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	login := func(name string) string {
		var res struct {
			Token string `json:"access_token"`
		}
		w := call("POST", "auth/login", "", fmt.Sprintf(`{"email":"%s@example.test","password":"test login credentials"}`, name), 200)
		must(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res.Token
	}
	admin, member := login("owner"), login("user")
	id := uuid.NewString()
	e := ledger.Event{ID: id, Operation: "responses", Protocol: "sse", Outcome: "failed", StatusCode: 502, ErrorCode: "upstream_body_error", ErrorSummary: "Bearer SENSITIVE\r\nprompt", ClientModel: "SENSITIVE"}
	c := s.Begin(Settings{Capture: true, MaxBody: 1024, Tail: 128}, e.Operation)
	c.Response(200, http.Header{"X-Trace": {"SENSITIVE"}}, true)
	c.Push([]byte("data: SENSITIVE\n\n"))
	must(t, s.Record(e, c, []byte(`{"input":"SENSITIVE"}`), upstream.Facts{TerminalFrame: "data: SENSITIVE"}))
	path := "request-logs/" + id + "/diagnostics"
	call("GET", path, "", "", 401)
	call("GET", path, member, "", 403)
	call("GET", "request-logs/"+uuid.NewString()+"/diagnostics", admin, "", 404)
	w := call("GET", path, admin, "", 200)
	var v map[string]any
	must(t, json.Unmarshal(w.Body.Bytes(), &v))
	if v["request_id"] != id || v["trigger_kind"] != "stream_terminal_error" || v["request_body"] != `{"input":"SENSITIVE"}` || v["stream_tail"] != "data: SENSITIVE\n\n" || v["terminal_frame"] != "data: SENSITIVE" || v["client_model"] != "SENSITIVE" || v["upstream_headers"].([]any)[0].([]any)[1] != "SENSITIVE" {
		t.Fatal("missing raw diagnostics")
	}
}
