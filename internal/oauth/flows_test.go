package oauth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

func jwt(claims string) string {
	return "fixture." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".test"
}
func response(data any) (*http.Response, error) {
	b, err := json.Marshal(data)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, err
}

func TestFlowSQLite(t *testing.T) {
	testFlow(t, testutil.SQLite(t), true)
}
func testFlow(t *testing.T, db *sql.DB, sqlite bool) {
	t.Helper()
	admin := auth.Principal{UserID: uuid.NewString(), SessionID: uuid.NewString(), Role: "admin", AuthVersion: 1}
	var exchanges atomic.Int32
	var fail bool
	wantTransport := transport.Rust
	claims := `{"sub":"test-user","email":"user@example.test","https://api.openai.com/auth":{"chatgpt_account_id":"workspace"}}`
	network := maintenance.Network{Send: func(o transport.Options, r *http.Request) (*http.Response, error) {
		if o.Kind != wantTransport || o.Proxy != nil {
			t.Errorf("%s: expected direct %s, got %s (proxy=%t)", r.URL.Path, wantTransport, o.Kind, o.Proxy != nil)
		}
		switch r.URL.Path {
		case "/oauth/token":
			n := exchanges.Add(1)
			if r.Method != "POST" || r.FormValue("grant_type") != "authorization_code" || r.FormValue("code") != "code" || r.FormValue("code_verifier") == "" {
				t.Error("invalid exchange")
			}
			if fail {
				return nil, errors.New("secret response")
			}
			return response(map[string]string{"access_token": jwt(fmt.Sprintf(`{"n":%d}`, n)), "refresh_token": "secret-refresh", "id_token": jwt(claims)})
		case "/backend-api/codex/models":
			if r.Header.Get("ChatGPT-Account-ID") != "workspace" || r.URL.Query().Get("client_version") == "" {
				t.Error("invalid discovery")
			}
			return response(map[string]any{"models": []map[string]string{{"slug": "mock-model"}}})
		}
		return nil, errors.New("unexpected route")
	}}
	principal := admin
	var reloaded atomic.Int32
	h := handler{db: db, sqlite: sqlite, authenticate: func(*http.Request) (auth.Principal, error) { return principal, nil }, network: network, reload: func(context.Context) error { reloaded.Add(1); return nil }}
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
	const route = "/console/v1/routing/upstream-credentials/codex/oauth/flows"
	label := `{"label":"test","transport_kind":"rust"}`
	start := func() (string, string) {
		t.Helper()
		r := expect(route, label, 201)
		id := r["flow_id"]
		u, _ := url.Parse(r["authorization_url"])
		var verifier string
		var hash []byte
		if err := db.QueryRow(`SELECT code_verifier,state_hash FROM oauth_flows WHERE id=$1`, id).Scan(&verifier, &hash); err != nil {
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
	expect(route, `{"label":"test","transport_kind":""}`, 422)
	expect(route, `{"label":"test","transport_kind":"Rust"}`, 422)
	path, body := start()
	principal.UserID = uuid.NewString()
	expect(path, body, 410)
	principal = admin
	expect(strings.Replace(path, "/codex/", "/general/", 1), body, 410)
	expect(path, strings.Replace(body, "state=", "state=wrong", 1), 422)
	expect(path, strings.Replace(body, "localhost", "example.test", 1), 422)
	if exchanges.Load() != 0 {
		t.Fatal("exchanged before verification")
	}
	created := expect(path, body, 201)
	expect(path, body, 410)
	if uuid.Validate(created["id"]) != nil || uuid.Validate(created["correlation_id"]) != nil {
		t.Fatal("mutation response")
	}
	var old string
	if err := db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1 AND transport_kind='rust'`, created["id"]).Scan(&old); err != nil {
		t.Fatal(err)
	}
	proxyID := uuid.NewString()
	if _, err := db.Exec(`INSERT INTO proxies(id,name,proxy_url) VALUES($1,'egress','http://proxy.test:8080')`, proxyID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE upstream_credentials SET enabled=false,session_identity_mapping_enabled=false,proxy_id=$1,updated_at=`+h.now()+` WHERE id=$2`, proxyID, created["id"]); err != nil {
		t.Fatal(err)
	}
	claims = `{"email":"user@example.test","https://api.openai.com/auth":{"chatgpt_account_id":"workspace"}}`
	label = `{"label":"test"}`
	wantTransport = transport.Go
	stale, staleBody := start()
	path, body = start()
	updated := expect(path, body, 200)
	if updated["id"] != created["id"] {
		t.Fatal("replaced credential identity")
	}
	expect(stale, staleBody, 409)
	var generation int
	var revision, access, user string
	var enabled, mapping bool
	var assigned *string
	var raw []byte
	if err := db.QueryRow(`SELECT c.refresh_generation,u.revision,c.access_token,c.user_id,c.provider_data,u.enabled,u.session_identity_mapping_enabled,u.proxy_id FROM upstream_credentials u JOIN oauth_credentials c ON c.credential_id=u.id WHERE u.id=$1 AND u.transport_kind='rust'`, created["id"]).Scan(&generation, &revision, &access, &user, &raw, &enabled, &mapping, &assigned); err != nil {
		t.Fatal(err)
	}
	var private struct {
		User string `json:"user_id"`
	}
	if json.Unmarshal(raw, &private) != nil || private.User != "test-user" || user != private.User {
		t.Fatal("partial reauthorization lost identity")
	}
	if enabled || mapping || assigned == nil || *assigned != proxyID {
		t.Fatal("reauthorization lost credential settings")
	}
	if generation != 1 || revision == old || access != jwt(`{"n":2}`) || reloaded.Load() != 2 {
		t.Fatal("stale credential or reload")
	}
	path, body = start()
	fail = true
	expect(path, body, 502)
	expect(path, body, 410)
	fail = false
	label = `{"label":"test","proxy_id":null,"transport_kind":null}`
	path, body = start()
	statuses := make(chan int, 2)
	for range 2 {
		go func() { status, _ := call(path, body); statuses <- status }()
	}
	a, b := <-statuses, <-statuses
	if min(a, b) != 200 || max(a, b) != 410 || exchanges.Load() != 5 {
		t.Fatalf("replay: %d %d %d", a, b, exchanges.Load())
	}
	if err := db.QueryRow(`SELECT proxy_id FROM upstream_credentials WHERE id=$1 AND transport_kind='rust'`, created["id"]).Scan(&assigned); err != nil || assigned == nil || *assigned != proxyID {
		t.Fatalf("a default login cleared credential network settings: %v", err)
	}
	testutil.SetDefaultTransport(t, db, sqlite, transport.Rust)
	label = `{"label":"test","transport_kind":"go"}`
	path, body = start()
	updated = expect(path, body, 200)
	var before, after map[string]any
	var prior, next []byte
	if err := db.QueryRow(`SELECT before_redacted,after_redacted FROM audit_logs WHERE correlation_id=$1`, updated["correlation_id"]).Scan(&prior, &next); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(prior, &before) != nil || json.Unmarshal(next, &after) != nil || before["transport_kind"] != transport.Rust || after["transport_kind"] != transport.Go {
		t.Fatal("missing reauthorization transport audit")
	}
	if err := db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1 AND transport_kind='go'`, created["id"]).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	claims = `{"https://api.openai.com/auth":{"chatgpt_account_id":"workspace"}}`
	path, body = start()
	expect(path, body, 409)
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE actor_user_id=$1 AND object_type='oauth_credential' AND CAST(after_redacted AS TEXT) NOT LIKE '%secret%'`, admin.UserID).Scan(&count); err != nil || count != 4 {
		t.Fatalf("audit: %d %v", count, err)
	}
}
