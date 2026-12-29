package provideradmin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const rowID = "12345678-0000-4000-8000-123456789012"

func TestProviderSettings(t *testing.T) {
	exercise(t, testutil.SQLite(t), true)
}

func TestProviderSettingsPostgres(t *testing.T) {
	exercise(t, testutil.Postgres(t), false)
}
func exercise(t *testing.T, db *sql.DB, sqlite bool) {
	var err error
	must(t, auth.BootstrapAdmin(t.Context(), db, sqlite, "owner@example.test", "Owner", "temporary test password"))
	_, err = db.Exec(`INSERT INTO users(id,email,display_name,password_hash) SELECT '` + rowID + `','user@example.test','Member',password_hash FROM users WHERE role='admin'`)
	must(t, err)
	cfg := testutil.AuthConfig(t)
	svc := testutil.Auth(t, db, sqlite, cfg)
	mux := http.NewServeMux()
	svc.Register(mux)
	reloads := 0
	h := handler{db: db, sqlite: sqlite, auth: svc, reload: func(context.Context) error { reloads++; return nil }}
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
			req.Header.Set("X-Provider-Authorization", authz)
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
	call("GET", "/codex/settings", user, "", "", "", 403)
	call("POST", "/reauth", admin, "", "", `{"password":"bad test password"}`, 401)
	call("GET", "/general/settings", admin, "", "", "", 422)
	const route = "/codex/settings"
	first := call("GET", route, admin, "", "", "", 200)
	etag := first.Header().Get("ETag")
	var current view
	must(t, json.Unmarshal(first.Body.Bytes(), &current))
	if etag == "" || current.Schema != 1 || len(current.Descriptor.Fields) != 5 || current.ID != "codex" {
		t.Fatal("settings descriptor")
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
	must(t, db.QueryRow(`SELECT after_redacted FROM audit_logs WHERE object_type='provider' AND action='update' AND actor_role='admin'`).Scan(&after))
	if strings.Contains(after, "sensitive-workspace") || strings.Contains(after, token) {
		t.Fatal("unsafe audit")
	}
	h.reload = func(context.Context) error { return fmt.Errorf("reload failed") }
	call("PUT", route, admin, reauth(), updated.Header().Get("ETag"), string(payload), 503)
	if w := call("GET", route, admin, "", "", "", 200); !strings.Contains(w.Body.String(), `"reload_failed":true`) {
		t.Fatal("misleading runtime status")
	}
	for i := 0; i < 5; i++ {
		call("POST", "/reauth", admin, "", "", `{"password":"bad test password"}`, 401)
	}
	call("POST", "/reauth", admin, "", "", `{"password":"bad test password"}`, 429)
}
