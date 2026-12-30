package credentials

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const rowID = "12345678-0000-4000-8000-123456789012"
const data = `INSERT INTO routing_groups(id,name) VALUES ('@id','visible'),('00000000-0000-4000-8000-000000000002','hidden');
INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES ('@id','access','codex','https://example.test');
INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls,transport_kind) VALUES ('@id','key','oauth','codex','["https://example.test"]','rust');
INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES ('@id','@id','@id','@id','chan'),('00000000-0000-4000-8000-000000000002','00000000-0000-4000-8000-000000000002','@id','@id','hidden');
INSERT INTO oauth_credentials(provider_kind,credential_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at,last_error_summary) VALUES ('codex','@id','private-label','private-account','SENSITIVE','SENSITIVE','SENSITIVE','2024-01-01T00:00:00.000000Z','SENSITIVE');
`

func TestScopedQuotas(t *testing.T) {
	exercise(t, testutil.SQLite(t), true)
}

func TestScopedQuotasPostgres(t *testing.T) {
	exercise(t, testutil.Postgres(t), false)
}

func exercise(t *testing.T, db *sql.DB, sqlite bool) {
	_, err := db.Exec(strings.ReplaceAll(data, "@id", rowID))
	must(t, err)
	must(t, auth.BootstrapAdmin(t.Context(), db, sqlite, "owner@example.test", "Owner", "temporary test password"))
	_, err = db.Exec(`INSERT INTO users(id,email,display_name,password_hash) SELECT '` + rowID + `','user@example.test','Member',password_hash FROM users WHERE role='admin'`)
	must(t, err)
	cfg := testutil.AuthConfig(t)
	svc := testutil.Auth(t, db, sqlite, cfg)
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
	adminDetail := adminPath + "/" + rowID
	history := ownPath + "/" + rowID + "/history"
	quotaURL := base + "/" + rowID + "/quota"
	get(quotaURL, user, 403)
	get(quotaURL+"/history?limit=0", admin, 422)
	if w := get(quotaURL, admin, 200); !strings.Contains(w.Body.String(), `"snapshot":null`) {
		t.Fatal(w.Body.String())
	}
	if w := get(quotaURL+"/history", admin, 200); !strings.Contains(w.Body.String(), `"periods":[]`) {
		t.Fatal(w.Body.String())
	}
	get(adminPath, "", 401)
	get(adminPath, user, 403)
	get(adminDetail, user, 403)
	if !strings.Contains(get(adminPath, admin, 200).Body.String(), `"transport_kind":"rust"`) {
		t.Fatal("missing credential transport")
	}
	detail := get(adminDetail, admin, 200)
	if !strings.Contains(detail.Body.String(), `"auth_status":"valid"`) || detail.Header().Get("ETag") == "" || !strings.Contains(detail.Body.String(), "private-label") {
		t.Fatal("missing admin metadata")
	}
	get(history, user, 404)
	get(ownPath+"/00000000-0000-4000-8000-000000000009/history", user, 404)
	if w := get(ownPath, user, 200); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal("ungranted access")
	}
	_, err = db.Exec(`INSERT INTO user_group_quota_visibility(user_group_id,channel_group_id) SELECT user_group_id,$1 FROM users WHERE id=$2`, rowID, rowID)
	must(t, err)
	own := get(ownPath, user, 200)
	var list []object
	must(t, json.Unmarshal(own.Body.Bytes(), &list))
	if len(list) != 1 || len(list[0]) != 7 || list[0]["fresh_until"] != nil || list[0]["name"] != rowID {
		t.Fatal("invalid own credential projection", list)
	}
	get(history+"?limit=0", user, 422)
	w := get(history+"?limit=1", user, 200)
	for _, raw := range []string{own.Body.String(), w.Body.String()} {
		if strings.Contains(raw, "transport_kind") || strings.Contains(raw, "private-") || strings.Contains(raw, "00000000-0000-4000-8000-000000000002") {
			t.Fatal("own response disclosed identity or hidden channel")
		}
	}
	var result struct {
		Periods []object `json:"periods"`
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &result))
	if len(result.Periods) != 0 {
		t.Fatal("unexpected history", result)
	}
	_, err = db.Exec("DELETE FROM user_group_quota_visibility")
	must(t, err)
	get(history, user, 404)
	const missing = "00000000-0000-4000-8000-000000000007"
	_, err = db.Exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls) VALUES ($1,'archived','oauth','removed_adapter','["https://example.test"]')`, missing)
	must(t, err)
	_, err = db.Exec(`INSERT INTO oauth_credentials(credential_id,label,provider_kind,access_token,refresh_token,last_refreshed_at,provider_data) VALUES ($1,'archived','removed_adapter','SENSITIVE','SENSITIVE','2024-01-01T00:00:00.000000Z','{"private":"SENSITIVE"}')`, missing)
	must(t, err)
	var archived object
	must(t, json.Unmarshal(get(adminPath+"/"+missing, admin, 200).Body.Bytes(), &archived))
	if archived["provider_kind"] != "removed_adapter" || len(archived["available_models"].([]any)) != 0 {
		t.Fatal("lost unregistered provider metadata")
	}
	get(base+"/"+missing+"/quota", admin, 422)
	now := time.Now().UTC()
	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	ratio := "0.45"
	seconds := int64(7200)
	observation := provider.QuotaSnapshot{ObservedAt: now, Limits: []provider.Limit{{ID: "primary", Period: provider.Period{Kind: "rolling", Start: &start, ResetAt: &end, DurationSeconds: &seconds}, UsedRatio: &ratio, Unit: provider.Unit{Kind: "ratio"}, State: "available"}}}
	var revision string
	must(t, db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, rowID).Scan(&revision))
	tx, err := db.Begin()
	must(t, err)
	defer tx.Rollback()
	must(t, quota.Apply(t.Context(), tx, sqlite, rowID, revision, observation, end))
	must(t, tx.Commit())
	if w := get(quotaURL, admin, 200); !strings.Contains(w.Body.String(), `"used_ratio":"0.45"`) {
		t.Fatal(w.Body.String())
	}
	if w := get(quotaURL+"/history?limit=1", admin, 200); !strings.Contains(w.Body.String(), `"resource_id":"primary"`) {
		t.Fatal(w.Body.String())
	}
	_, err = db.Exec(`UPDATE upstream_credentials SET revision='00000000-0000-4000-8000-000000000008' WHERE id=$1`, rowID)
	must(t, err)
	if w := get(quotaURL, admin, 200); !strings.Contains(w.Body.String(), `"snapshot":null`) {
		t.Fatal("stale quota", w.Body.String())
	}
	updatedAt := "now()"
	if sqlite {
		updatedAt = "ag_now()"
	}
	for _, tc := range []struct {
		reauth      bool
		state, want string
	}{{false, "idle", "expired"}, {false, "uncertain", "uncertain"}, {true, "uncertain", "reauth_required"}} {
		_, err = db.Exec(`UPDATE oauth_credentials SET reauth_required=$1,refresh_state=$2,access_token_expires_at='2024-01-01T00:00:00.000000Z',updated_at=`+updatedAt+` WHERE credential_id=$3`, tc.reauth, tc.state, rowID)
		must(t, err)
		if w := get(adminDetail, admin, 200); !strings.Contains(w.Body.String(), `"auth_status":"`+tc.want+`"`) {
			t.Fatal(w.Body.String())
		}
	}
}
