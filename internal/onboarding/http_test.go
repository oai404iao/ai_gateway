//go:build linux

package onboarding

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
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteOnboarding(t *testing.T) {
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "test.sqlite"))
	check(t, err)
	defer db.Close()
	testOnboarding(t, db, true)
}

func testOnboarding(t *testing.T, db *sql.DB, sqlite bool) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(nil)
	check(t, err)
	private, err := x509.MarshalPKCS8PrivateKey(priv)
	check(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	check(t, err)
	cfg := auth.Config{Issuer: "gateway", Audience: "console", KeyID: "test", SigningKeyPath: filepath.Join(dir, "private.pem"), VerificationKeyPath: filepath.Join(dir, "public.pem"), AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	check(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0600))
	check(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	check(t, auth.BootstrapAdmin(t.Context(), db, sqlite, "owner@example.test", "Owner", "correct horse battery"))
	svc, err := auth.New(db, sqlite, cfg)
	check(t, err)
	mux := http.NewServeMux()
	svc.Register(mux)
	reloads := 0
	Register(mux, db, sqlite, svc, func(context.Context) error { reloads++; return nil })
	token := ""
	call := func(method, path, body, etag string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if etag != "" {
			r.Header.Set("If-Match", etag)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s got %d want %d", method, path, w.Code, want)
		}
		return w
	}
	call("GET", "models/"+uuid.NewString()+"/workspace", "", "", 401)
	call("POST", "models/onboarding", "", "", 401)
	login := func(email string) {
		var session struct {
			Token string `json:"access_token"`
		}
		res := call("POST", "auth/login", `{"email":"`+email+`","password":"correct horse battery"}`, "", 200)
		check(t, json.Unmarshal(res.Body.Bytes(), &session))
		token = session.Token
	}
	login("owner@example.test")
	const create = `{"source_model_id":"managed","display_name":"Managed model","provider_name":"test-provider","enabled":true,"price_unit_tokens":1000000,"input_unit_price":"1.25","cached_input_unit_price":"0.25","cache_write_unit_price":"0.50","output_unit_price":"2.50","price_effective_at":"2026-07-18T00:00:00Z","advanced_billing":{"service_tiers":[{"id":"priority","multiplier":"2"}]},"source_payload":{"source":"opaque-value"}}`
	const route = "models/onboarding"
	id := uuid.NewString()
	exec := func(q string, args ...any) { t.Helper(); _, err := db.Exec(q, args...); check(t, err) }
	exec(`INSERT INTO routing_groups(id,name) VALUES($1,'group')`, id)
	exec(`INSERT INTO upstream_accesses(id,name,connector_kind,base_url) VALUES($1,'access','general','https://example.test')`, id)
	exec(`INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls) VALUES($1,'key','bearer','SENSITIVE','["https://example.test"]')`, id)
	exec(`INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES($1,$1,$1,$1,'chan')`, id)
	exec(`INSERT INTO channel_capabilities(id,channel_id,operation,enabled) VALUES($1,$1,'responses',TRUE)`, id)
	stamp := func(q string) string { t.Helper(); var s string; check(t, db.QueryRow(q).Scan(&s)); return s }
	count := func(q string, n int) {
		t.Helper()
		var got int
		check(t, db.QueryRow(`SELECT COUNT(*) FROM `+q).Scan(&got))
		if n != got {
			t.Fatalf("%s: got %d want %d", q, got, n)
		}
	}
	capVersion := stamp(`SELECT updated_at FROM channel_capabilities`)
	target := func(name string, priority int, register bool) string {
		return fmt.Sprintf(`{"capability_id":%q,"updated_at":%q,"upstream_model":%q,"priority":%d,"register_model":%t}`, id, capVersion, name, priority, register)
	}
	post := func(choice, version string, candidates ...string) string {
		return fmt.Sprintf(`{"model":{%s},"operations":[{"operation":"responses","rule_updated_at":%s,"candidates":[%s]}]}`, choice, version, strings.Join(candidates, ","))
	}
	manual := `"create":` + create
	first := post(manual, "null", target("wire", 1, true))
	for _, s := range []string{post(manual, "null", target("wire", 1, true), target("missing", 3, false)), post(manual, "null", target("wire", 1, true), target("wire", 1, true)), strings.Replace(first, `"rule_updated_at":null,`, "", 1), strings.Replace(first, "responses", "responses-ws", 1), strings.Replace(first, "1.25", "-1", 1)} {
		call("POST", route, s, "", 422)
	}
	count("models", 0)
	count("model_routing_profiles", 0)
	count("audit_logs WHERE actor_type='user'", 0)
	if reloads != 0 || stamp(`SELECT updated_at FROM channel_capabilities`) != capVersion {
		t.Fatal("rollback failed")
	}
	var response struct {
		ID string `json:"model_id"`
	}
	check(t, json.Unmarshal(call("POST", route, first, "", 200).Body.Bytes(), &response))
	if uuid.Validate(response.ID) != nil {
		t.Fatal(response)
	}
	count("audit_logs WHERE actor_type='user'", 4)
	if stamp(`SELECT CAST(count(DISTINCT correlation_id) AS TEXT) FROM audit_logs WHERE actor_type='user'`) != "1" {
		t.Fatal("expected one correlation")
	}
	call("POST", route, first, "", 409)
	path := "models/" + response.ID + "/workspace"
	w := call("GET", path, "", "", 200)
	var result struct {
		Etag    string           `json:"model_etag"`
		Profile map[string]any   `json:"profile"`
		Rules   []map[string]any `json:"operation_rules"`
	}
	check(t, json.Unmarshal(w.Body.Bytes(), &result))
	if strings.Contains(w.Body.String(), "opaque-value") || w.Header().Get("ETag") != result.Etag || result.Profile["model_id"] != response.ID || len(result.Rules) != 1 || !strings.Contains(w.Body.String(), `"upstream_model":"wire"`) {
		t.Fatal(w.Body.String())
	}
	existing := fmt.Sprintf(`"existing":{"id":%q,"updated_at":%s}`, response.ID, result.Etag)
	ruleVersion := func() string { return `"` + stamp(`SELECT updated_at FROM model_operation_rules`) + `"` }
	call("POST", route, post(existing, ruleVersion(), target("wire", 1, false)), "", 409)
	capVersion = stamp(`SELECT updated_at FROM channel_capabilities`)
	call("POST", route, post(existing, "null", target("wire", 1, false)), "", 409)
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	exec(`UPDATE model_operation_rules SET enabled=FALSE,updated_at=` + now)
	exec(`UPDATE model_capability_tiers SET strategy='weighted_round_robin'`)
	exec(`UPDATE model_capability_candidates SET weight=7`)
	version := ruleVersion()
	oldTier := stamp(`SELECT id FROM model_capability_tiers`)
	call("POST", route, post(existing, version, target("wire", 1, false), target("second", 1, true), target("wire", 3, false)), "", 200)
	count("model_capability_candidates", 3)
	count("model_capability_tiers", 2)
	count("model_operation_rules WHERE enabled", 0)
	count("model_capability_candidates WHERE weight=7", 1)
	if stamp(`SELECT id FROM model_capability_tiers WHERE strategy='weighted_round_robin'`) != oldTier || ruleVersion() == version {
		t.Fatal("tier replaced or version unchanged")
	}
	capVersion = stamp(`SELECT updated_at FROM channel_capabilities`)
	version = ruleVersion()
	call("POST", route, post(existing, version, target("wire", 1, false)), "", 200)
	if version != ruleVersion() {
		t.Fatal("duplicate changed version")
	}
	count("audit_logs WHERE actor_type='user'", 6)
	call("POST", route, post(existing, version, target("third", 4, true), target("fourth", 4, true)), "", 200)
	count("audit_logs WHERE actor_type='user'", 9)
	count("model_capability_candidates", 5)
	call("GET", "models/"+uuid.NewString()+"/workspace", "", "", 404)
	call("POST", route, post(`"catalog":{"provider_id":"x","model_id":"y","preview_token":"bad"}`, "null", target("wire", 1, false)), "", 422)
	exec(`INSERT INTO users(id,email,display_name,password_hash) SELECT $1,'reader@example.test','Member',password_hash FROM users WHERE role='admin'`, uuid.NewString())
	login("reader@example.test")
	call("GET", path, "", "", 403)
	call("POST", route, first, "", 403)
}
