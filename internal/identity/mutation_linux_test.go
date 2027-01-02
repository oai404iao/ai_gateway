package identity

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestAdminWrites(t *testing.T) {
	testAdminWrites(t, testutil.SQLite(t), true)
}

func TestAdminWritesPostgres(t *testing.T) {
	testAdminWrites(t, testutil.Postgres(t), false)
}

func testAdminWrites(t *testing.T, db *sql.DB, sqlite bool) {
	f := setupAdmin(t, db, sqlite)
	user, group, channel := f.user, f.group, f.channel
	admin, member, call, exec := f.admin, f.member, f.call, f.exec
	write := func(method, path, body, etag, token string, status int) map[string]any {
		t.Helper()
		w := f.request(method, path, body, etag, token, status)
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
		if tag(userPath) != initial || f.reloads != 0 {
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
	keyBody := fmt.Sprintf(`{"name":"key","user_id":"%s","allowed_group_ids":["%s"],"allowed_channel_ids":[]}`, user, group)
	beforeCreate := f.reloads
	var key struct{ ID, Secret string }
	must(t, json.Unmarshal(call("api-keys", admin, keyBody, 201).Body.Bytes(), &key))
	if f.reloads != beforeCreate+1 {
		t.Fatalf("key creation published %d times", f.reloads-beforeCreate)
	}
	keyPath := "api-keys/" + key.ID
	update := fmt.Sprintf(`{"name":"changed","status":"active","allowed_group_ids":[],"allowed_channel_ids":["%s"],"quota_limit_amount":"1.1000"}`, channel)
	write("PUT", keyPath, strings.Replace(update, `"status":`, `"permissions":["proxy"],"status":`, 1), tag(keyPath), admin, 422)
	write("PUT", keyPath, update, tag(keyPath), admin, 200)
	current := f.runtime.Current().Authenticate(key.Secret)
	if current == nil || len(current.Channels) != 1 || current.Channels[0] != channel || len(current.Groups) != 0 {
		t.Fatal("grants not published")
	}
	write("DELETE", keyPath, "", tag(keyPath), admin, 200)
	if f.runtime.Current().Authenticate(key.Secret) != nil {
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
	if f.reloads != 13 {
		t.Fatal(f.reloads)
	}
}
