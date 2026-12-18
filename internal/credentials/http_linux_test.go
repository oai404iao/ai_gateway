package credentials

import (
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

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const rowID = "12345678-0000-4000-8000-123456789012"
const data = `INSERT INTO routing_groups(id,name) VALUES ('@id','visible'),('00000000-0000-4000-8000-000000000002','hidden');
INSERT INTO upstream_accesses(id,name,connector_kind,base_url) VALUES ('@id','access','codex','https://example.test');
INSERT INTO upstream_credentials(id,name,kind,connector_kind,allowed_base_urls) VALUES ('@id','key','codex_oauth','codex','["https://example.test"]');
INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES ('@id','@id','@id','@id','chan'),('00000000-0000-4000-8000-000000000002','00000000-0000-4000-8000-000000000002','@id','@id','hidden');
INSERT INTO codex_oauth_credentials(channel_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at,last_error_summary) VALUES ('@id','private-label','private-account','SENSITIVE','SENSITIVE','SENSITIVE','2024-01-01T00:00:00.000000Z','SENSITIVE');
INSERT INTO codex_quota_window_periods(id,credential_id,window_kind,window_seconds,started_at,scheduled_reset_at,ended_at,reset_reason,initial_used_percent,last_used_percent,first_observed_at,last_observed_at) VALUES
 ('@id','@id','primary',3600,'2024-01-02T00:00:00.000000Z','2024-01-02T01:00:00.000000Z',NULL,NULL,0,42,'2024-01-02T00:00:00.000000Z','2024-01-02T00:45:00.000000Z'),
 ('00000000-0000-4000-8000-000000000003','@id','primary',3600,'2024-01-01T00:00:00.000000Z','2024-01-01T01:00:00.000000Z','2024-01-01T01:00:00.000000Z','natural',0,100,'2024-01-01T00:00:00.000000Z','2024-01-01T00:45:00.000000Z'),
 ('00000000-0000-4000-8000-000000000004','@id','secondary',3600,'2024-01-03T00:00:00.000000Z','2024-01-03T01:00:00.000000Z','2024-01-03T00:55:00.000000Z','openai_official',0,0,'2024-01-03T00:00:00.000000Z','2024-01-03T00:45:00.000000Z'),
 ('00000000-0000-4000-8000-000000000005','@id','secondary',3600,'2024-01-01T00:00:00.000000Z','2024-01-01T01:00:00.000000Z','2024-01-01T01:00:00.000000Z','natural',0,90,'2024-01-01T00:00:00.000000Z','2024-01-01T00:45:00.000000Z')`

func TestScopedQuotas(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "gateway.sqlite"))
	must(t, err)
	defer db.Close()
	exercise(t, db, true)
}

func exercise(t *testing.T, db *sql.DB, sqlite bool) {
	_, err := db.Exec(strings.ReplaceAll(data, "@id", rowID))
	must(t, err)
	must(t, auth.BootstrapAdmin(t.Context(), db, sqlite, "owner@example.test", "Owner", "temporary test password"))
	_, err = db.Exec(`INSERT INTO users(id,email,display_name,password_hash) SELECT '` + rowID + `','user@example.test','Member',password_hash FROM users WHERE role='admin'`)
	must(t, err)
	pub, key, err := ed25519.GenerateKey(nil)
	must(t, err)
	priv, err := x509.MarshalPKCS8PrivateKey(key)
	must(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	must(t, err)
	dir := t.TempDir()
	cfg := auth.Config{Issuer: "test", Audience: "console", KeyID: "test", SigningKeyPath: filepath.Join(dir, "private"), VerificationKeyPath: filepath.Join(dir, "public"), AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	must(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}), 0600))
	must(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	svc, err := auth.New(db, sqlite, cfg)
	must(t, err)
	mux := http.NewServeMux()
	svc.Register(mux)
	Register(mux, db, sqlite, svc)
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
	get := func(route, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", route, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if status != w.Code || strings.Contains(w.Body.String(), "SENSITIVE") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s status %d or unsafe response", route, w.Code)
		}
		return w
	}
	permissions := `["proxy"]`
	if !sqlite {
		permissions = `{proxy}`
	}
	_, err = db.Exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions) SELECT $1,id,'key','SENSITIVE','active',$2 FROM users WHERE role='admin'`, rowID, permissions)
	must(t, err)
	for _, fact := range []struct{ id, start, cost string }{{rowID, "00:00:00", "9007199254740992"}, {"00000000-0000-4000-8000-000000000006", "00:59:59", "0.00000001"}, {"00000000-0000-4000-8000-000000000007", "01:00:00", "1"}} {
		_, err = db.Exec(`INSERT INTO request_metering_facts(id,user_id,api_key_id,upstream_credential_id,started_at,completed_at,request_source,api_format,api_operation,request_protocol,client_model,outcome,cost_amount,peak_pricing) SELECT $1,user_id,id,id,$2,$2,'client','open_ai_responses','responses','sse','model','succeeded',$3,FALSE FROM api_keys WHERE id=$4`, fact.id, "2024-01-02T"+fact.start+".000000Z", fact.cost, rowID)
		must(t, err)
	}
	adminDetail := adminPath + "/" + rowID
	history := ownPath + "/" + rowID + "/windows"
	get(adminPath, "", 401)
	get(adminPath, user, 403)
	get(adminDetail, user, 403)
	get(adminDetail+"/quota/windows", user, 403)
	get(adminPath, admin, 200)
	detail := get(adminDetail, admin, 200)
	if detail.Header().Get("ETag") == "" || !strings.Contains(detail.Body.String(), "private-label") {
		t.Fatal("missing admin metadata")
	}
	get(adminDetail+"/quota/windows?limit=501", admin, 422)
	get(history, user, 404)
	get(ownPath+"/00000000-0000-4000-8000-000000000009/windows", user, 404)
	if w := get(ownPath, user, 200); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal("ungranted access")
	}
	_, err = db.Exec(`INSERT INTO user_group_codex_quota_visibility(user_group_id,channel_group_id) SELECT user_group_id,$1 FROM users WHERE id=$2`, rowID, rowID)
	must(t, err)
	own := get(ownPath, user, 200)
	var list []object
	must(t, json.Unmarshal(own.Body.Bytes(), &list))
	if len(list) != 1 || len(list[0]) != 13 || list[0]["primary_window_cost_amount"] != "9007199254740992.00000001" || list[0]["secondary_window_cost_amount"] != nil || list[0]["name"] != rowID {
		t.Fatal("invalid own credential projection", list)
	}
	get(history+"?limit=0", user, 422)
	w := get(history+"?limit=1", user, 200)
	for _, raw := range []string{own.Body.String(), w.Body.String()} {
		if strings.Contains(raw, "private-") || strings.Contains(raw, "00000000-0000-4000-8000-000000000002") {
			t.Fatal("own response disclosed identity or hidden channel")
		}
	}
	var result struct {
		Periods []object `json:"periods"`
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &result))
	if len(result.Periods) != 2 || len(result.Periods[0]) != 11 || result.Periods[0]["cost_amount"] != "9007199254740992.00000001" || result.Periods[1]["reset_reason"] != "natural" {
		t.Fatal("invalid history", result)
	}
	w = get(adminDetail+"/quota/windows", admin, 200)
	must(t, json.Unmarshal(w.Body.Bytes(), &result))
	if len(result.Periods) != 3 || result.Periods[0]["credential_id"] != rowID {
		t.Fatal("admin history", result)
	}
	_, err = db.Exec("DELETE FROM user_group_codex_quota_visibility")
	must(t, err)
	get(history, user, 404)
}
