package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdminIdentity(t *testing.T) {
	testAdmin(t, testutil.SQLite(t), true)
}

func TestAdminIdentityPostgres(t *testing.T) {
	testAdmin(t, testutil.Postgres(t), false)
}

type adminFixture struct {
	user, group, channel, policy string
	admin, member                string
	runtime                      routing.Runtime
	reloads                      int
	t                            *testing.T
	db                           *sql.DB
	mux                          *http.ServeMux
}

func setupAdmin(t *testing.T, db *sql.DB, sqlite bool) *adminFixture {
	t.Helper()
	f := &adminFixture{
		t: t, db: db, mux: http.NewServeMux(),
		user: uuid.NewString(), group: uuid.NewString(), channel: uuid.NewString(), policy: uuid.NewString(),
	}
	ctx := t.Context()
	cfg := testutil.AuthConfig(t)
	must(t, auth.BootstrapAdmin(ctx, db, sqlite, "owner@example.test", "Owner", "test login credentials"))
	access := uuid.NewString()
	f.exec(`INSERT INTO api_key_policies(id,name) VALUES($1,'Policy')`, f.policy)
	f.exec(`INSERT INTO users(id,email,display_name,password_hash,default_api_key_policy_id) SELECT $1,'user@example.test','Test%User',password_hash,$2 FROM users WHERE role='admin'`, f.user, f.policy)
	f.exec(`INSERT INTO routing_groups(id,name) VALUES($1,'Test')`, f.group)
	f.exec(`INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES($1,'Test','general','https://example.test')`, access)
	f.exec(`INSERT INTO upstream_channels(id,group_id,access_id,name) VALUES($1,$2,$3,'Test')`, f.channel, f.group, access)
	svc := testutil.Auth(t, db, sqlite, cfg)
	svc.Register(f.mux)
	Register(f.mux, db, sqlite, svc, func(ctx context.Context) error { f.reloads++; return f.runtime.Reload(ctx, db, sqlite) })
	login := func(name string) string {
		var res struct {
			Token string `json:"access_token"`
		}
		w := f.call("auth/login", "", fmt.Sprintf(`{"email":"%s@example.test","password":"test login credentials"}`, name), 200)
		must(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res.Token
	}
	f.admin, f.member = login("owner"), login("user")
	return f
}

func (f *adminFixture) exec(q string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(q, args...)
	must(f.t, err)
}

func (f *adminFixture) request(method, path, body, etag, token string, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		r.Header.Set("If-Match", etag)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
		f.t.Fatalf("%s %s: status %d, want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	return w
}

func (f *adminFixture) call(path, token, body string, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	return f.request(method, path, body, "", token, status)
}

func testAdmin(t *testing.T, db *sql.DB, sqlite bool) {
	f := setupAdmin(t, db, sqlite)
	user, group, channel, policy := f.user, f.group, f.channel, f.policy
	admin, member, call, exec := f.admin, f.member, f.call, f.exec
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
	input := fmt.Sprintf(`{"user_id":"%s","name":"Client","allowed_group_ids":["%s"],"allowed_channel_ids":["%s"],"quota_limit_amount":"12.34000000","requests_per_minute":20}`, user, group, channel)
	call("api-keys", member, input, 403)
	for _, bad := range []string{
		strings.Replace(input, `"name":`, `"name":"duplicate","name":`, 1),
		strings.Replace(input, `"name":`, `"Name":`, 1),
		strings.Replace(input, channel, uuid.NewString(), 1),
		strings.Replace(input, group, uuid.NewString(), 1),
		strings.Replace(input, `"name":`, `"permissions":["proxy"],"name":`, 1),
		strings.Replace(input, "12.34000000", "0.000000001", 1),
	} {
		call("api-keys", admin, bad, 422)
	}
	exec(`ALTER TABLE upstream_channels RENAME TO unavailable_channels`)
	call("api-key-policies", admin, fmt.Sprintf(`{"name":"broken","enabled":true,"allowed_group_ids":["%s"],"allowed_channel_ids":[]}`, group), 500)
	exec(`ALTER TABLE unavailable_channels RENAME TO upstream_channels`)
	if sqlite {
		exec(`CREATE TRIGGER abort_audit BEFORE INSERT ON audit_logs BEGIN SELECT RAISE(ABORT,'test'); END`)
		call("api-keys", admin, input, 500)
		exec(`DROP TRIGGER abort_audit`)
	}
	var count int
	must(t, db.QueryRow(`SELECT (SELECT count(*) FROM api_keys)+(SELECT count(*) FROM api_key_channel_grants)`).Scan(&count))
	if count != 0 || f.reloads != 0 {
		t.Fatal("mutation escaped rollback")
	}
	w := call("api-keys", admin, input, 201)
	call("api-keys", admin, input, 409)
	var created struct{ ID, Secret string }
	must(t, json.Unmarshal(w.Body.Bytes(), &created))
	if !strings.HasPrefix(created.Secret, "sk-") || len(created.Secret) != 67 || !consolehttp.ValidID(created.ID) {
		t.Fatal("invalid secret or id")
	}
	k := f.runtime.Current().Authenticate(created.Secret)
	if k == nil || !slices.Equal(k.Groups, []string{group}) || !slices.Equal(k.Channels, []string{channel}) || k.RPM != 20 || k.Quota.FloatString(2) != "12.34" {
		t.Fatal("published key scope or limits mismatch")
	}
	for _, path := range []string{"api-keys/" + created.ID, "api-keys?user_id=" + user + "&status=active&q=Client"} {
		body := call(path, admin, "", 200).Body.String()
		if strings.Contains(body, `"permissions":`) {
			t.Fatal("unexpected permissions field")
		}
		if !strings.Contains(body, created.Secret) || strings.Contains(call(path, member, "", 403).Body.String(), created.Secret) {
			t.Fatal("secret access mismatch")
		}
	}
	revoke := "api-keys/" + created.ID + "/revoke"
	call(revoke, member, `{"reason":"denied"}`, 403)
	call(revoke, admin, `{"reason":" "}`, 422)
	call(revoke, admin, `{"reason":"retired"}`, 200)
	call(revoke, admin, `{"reason":"retired"}`, 409)
	if f.runtime.Current().Authenticate(created.Secret) != nil || f.reloads != 2 {
		t.Fatal("revoked key still usable")
	}
	must(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE object_id=$1 AND actor_user_id IN (SELECT id FROM users WHERE role='admin') AND action IN ('create','revoke') AND CAST(after_redacted AS TEXT) NOT LIKE '%sk-%'`, created.ID).Scan(&count))
	if count != 2 {
		t.Fatal("missing or unredacted audit")
	}
}
