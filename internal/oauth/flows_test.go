package oauth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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

type mockChild struct {
	digest    string
	exchanges atomic.Int32
	fail      bool
}

func (m *mockChild) Digest() string { return m.digest }
func (m *mockChild) ControlProxy(ctx context.Context, command string, metadata, proxy, out any) error {
	var result any
	switch command {
	case "oauth.endpoints/v1":
		result = map[string]string{"issuer": "https://issuer.example.test/", "responses_base_url": "https://api.example.test/allowed"}
	case "oauth.authorize_url/v1":
		args := metadata.(map[string]string)
		result = "https://issuer.example.test/authorize?code_challenge_method=S256&state=" + args["state"] + "&code_challenge=" + args["challenge"]
	case "oauth.parse_callback/v1":
		u, _ := url.Parse(metadata.(map[string]string)["url"])
		result = map[string]string{"state": u.Query().Get("state"), "code": u.Query().Get("code")}
	case "oauth.exchange/v1":
		n := m.exchanges.Add(1)
		if m.fail {
			return errors.New("secret response")
		}
		result = map[string]string{"access_token": fmt.Sprintf("secret-access-%d", n), "refresh_token": "secret-refresh", "id_token": "secret-id"}
	case "parse_identity":
		result = map[string]string{"user_id": "test-user", "account_id": "workspace"}
	case "parse_expiration":
		result = time.Now().UTC().Add(time.Hour)
	case "models":
		result = []string{"mock-model"}
	default:
		return errors.New("unexpected command")
	}
	b, _ := json.Marshal(result)
	return json.Unmarshal(b, out)
}

func TestFlowSQLite(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	testFlow(t, db, true)
}
func testFlow(t *testing.T, db *sql.DB, sqlite bool) {
	t.Helper()
	admin := auth.Principal{UserID: uuid.NewString(), SessionID: uuid.NewString(), Role: "admin", AuthVersion: 1}
	child := &mockChild{digest: "generation1"}
	principal := admin
	var reloaded atomic.Int32
	h := handler{db: db, sqlite: sqlite, authenticate: func(*http.Request) (auth.Principal, error) { return principal, nil }, child: child, reload: func(context.Context) error { reloaded.Add(1); return nil }}
	mux := http.NewServeMux()
	h.register(mux)
	if _, err := db.Exec(`INSERT INTO users(id,display_name,status,role,user_group_id) VALUES($1,'Owner','active','admin','00000000-0000-0000-0000-000000000102')`, admin.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO user_sessions(id,user_id,refresh_token_hash,expires_at) VALUES($1,$2,$3,$4)`, admin.SessionID, admin.UserID, make([]byte, 32), h.stamp(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	call := func(path, body string) (int, map[string]string) {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var result map[string]string
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "secret") {
			t.Error("unsafe response")
		}
		return w.Code, result
	}
	expect := func(path, body string, status int) map[string]string {
		t.Helper()
		got, result := call(path, body)
		if got != status {
			t.Fatalf("expected %d got %d (%v)", status, got, result)
		}
		return result
	}
	const label = `{"label":"test"}`
	start := func() (string, string) {
		t.Helper()
		r := expect(route, label, 201)
		id := r["flow_id"]
		u, _ := url.Parse(r["authorization_url"])
		var verifier string
		var hash []byte
		if err := db.QueryRow(`SELECT code_verifier,state_hash FROM codex_oauth_flows WHERE id=$1`, id).Scan(&verifier, &hash); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(verifier))
		state := u.Query().Get("state")
		if len(state) < 43 || len(hash) != 32 || len(verifier) < 43 || base64.RawURLEncoding.EncodeToString(digest[:]) != u.Query().Get("code_challenge") {
			t.Fatal("invalid PKCE binding")
		}
		return route + "/" + id + "/complete", `{"callback_url":"http://localhost:1455/auth/callback?code=code&state=` + state + `"}`
	}
	principal.Role = "user"
	expect(route, label, 403)
	principal = admin
	expect(route, `{"label":"test","endpoints":{"issuer":"x"}}`, 422)
	expect(route, `{"label":"test","quota_threshold_percent":101}`, 422)
	path, body := start()
	principal.UserID = uuid.NewString()
	expect(path, body, 410)
	principal = admin
	expect(path, strings.Replace(body, "state=", "state=wrong", 1), 422)
	child.digest = "changed"
	expect(path, body, 422)
	child.digest = "generation1"
	if child.exchanges.Load() != 0 {
		t.Fatal("exchanged before verification")
	}
	created := expect(path, body, 201)
	expect(path, body, 410)
	if uuid.Validate(created["id"]) != nil || uuid.Validate(created["correlation_id"]) != nil {
		t.Fatal("mutation response")
	}
	var old string
	if err := db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, created["id"]).Scan(&old); err != nil {
		t.Fatal(err)
	}
	stale, staleBody := start()
	path, body = start()
	updated := expect(path, body, 200)
	if updated["id"] != created["id"] {
		t.Fatal("replaced credential identity")
	}
	expect(stale, staleBody, 409)
	var generation int
	var revision, access string
	if err := db.QueryRow(`SELECT c.refresh_generation,u.revision,c.access_token FROM upstream_credentials u JOIN codex_oauth_credentials c ON c.channel_id=u.id WHERE u.id=$1`, created["id"]).Scan(&generation, &revision, &access); err != nil {
		t.Fatal(err)
	}
	if generation != 1 || revision == old || access != "secret-access-2" || reloaded.Load() != 2 {
		t.Fatal("stale credential or reload")
	}
	path, body = start()
	child.fail = true
	expect(path, body, 502)
	expect(path, body, 410)
	child.fail = false
	path, body = start()
	statuses := make(chan int, 2)
	for range 2 {
		go func() { status, _ := call(path, body); statuses <- status }()
	}
	a, b := <-statuses, <-statuses
	if min(a, b) != 200 || max(a, b) != 410 || child.exchanges.Load() != 5 {
		t.Fatalf("replay: %d %d %d", a, b, child.exchanges.Load())
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE actor_user_id=$1 AND object_type='codex_oauth_credential' AND CAST(after_redacted AS TEXT) NOT LIKE '%secret%'`, admin.UserID).Scan(&count); err != nil || count != 3 {
		t.Fatalf("audit: %d %v", count, err)
	}
}
