package topology

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const rowID = "12345678-0000-4000-8000-123456789012"
const data = `INSERT INTO routing_groups(id,name) VALUES ('@id','group');
INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES ('@id','access','general','https://example.test');
INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls) VALUES ('@id','key','bearer','SENSITIVE','["https://example.test"]');
INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES ('@id','@id','@id','@id','chan');
INSERT INTO channel_capabilities(id,channel_id,operation,enabled) VALUES ('@id','@id','responses',TRUE);
INSERT INTO proxies(id,name,proxy_url,username,password,enabled) VALUES ('@id','proxy','https://SENSITIVE@proxy.test?key=SENSITIVE','SENSITIVE','SENSITIVE',FALSE);
INSERT INTO config_templates(id,name,document) VALUES ('@id','template','{"api_format":"open_ai_responses","request_headers":{"set":{"X-Api-Key":"SENSITIVE"}}}');
INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES ('@id','upstream','display',1000000,'1','1','1','1','2026-01-01T00:00:00.000000Z');
INSERT INTO model_routing_profiles(id,model_id) VALUES ('@id','@id');
INSERT INTO model_operation_rules(id,model_routing_profile_id,operation) VALUES ('@id','@id','responses');
INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) VALUES ('@id','@id','responses',3,'weighted_random');
INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) VALUES ('@id','responses','responses','@id','wire',2)`

func TestAdminTopology(t *testing.T) {
	exercise(t, testutil.SQLite(t), true)
}

func TestAdminTopologyPostgres(t *testing.T) {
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
	var runtime routing.Runtime
	must(t, runtime.Reload(t.Context(), db, sqlite))
	Register(mux, db, sqlite, svc, &runtime)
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
		r := httptest.NewRequest("GET", "/console/v1/"+route, nil)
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
	for _, resource := range []string{groups, accesses, channels, capabilities, profiles, rules, credentials, proxies, templates} {
		get(resource, "", 401)
		get(resource, user, 403)
		w := get(resource, admin, 200)
		var list []object
		must(t, json.Unmarshal(w.Body.Bytes(), &list))
		if len(list) != 1 || list[0]["id"] != rowID {
			t.Fatalf("invalid %s list", resource)
		}
		w = get(resource+"/"+rowID, admin, 200)
		var detail object
		must(t, json.Unmarshal(w.Body.Bytes(), &detail))
		if tag := w.Header().Get("ETag"); tag != "\""+detail["updated_at"].(string)+"\"" {
			t.Fatalf("%s ETag %s", resource, tag)
		}
		if resource == channels && (detail["allow_extra_credits"] != false || detail["route_decisions"] == nil) {
			t.Fatal(detail)
		}
		for _, item := range []object{list[0], detail} {
			kind, present := item["transport_kind"]
			if resource == accesses && (item["provider_kind"] != "general" || present) {
				t.Fatal("access provider missing or obsolete transport exposed")
			}
			if resource == credentials && (!present || kind != nil) {
				t.Fatal("credential must expose its nullable override")
			}
		}
		if resource == credentials && (detail["secret"] != nil || detail["channel_ids"].([]any)[0] != rowID) {
			t.Fatal("credential detail")
		}
		if resource == rules && detail["routing_tiers"].([]any)[0].(object)["candidates"].([]any)[0].(object)["upstream_model"] != "wire" {
			t.Fatal("broken routing tiers")
		}
	}
	get(groups+"/bad-id", admin, 422)
	get(groups+"/00000000-0000-0000-0000-000000000001", admin, 404)
	w := get(summary, admin, 200)
	var overview struct {
		Counts   map[string]int `json:"counts"`
		Channels []struct {
			Decisions []routing.ChannelDecision `json:"route_decisions"`
			Transport string                    `json:"transport_kind"`
		} `json:"channels"`
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &overview))
	if len(overview.Channels) != 1 || len(overview.Channels[0].Decisions) != 1 || overview.Channels[0].Transport != "go" {
		t.Fatal(w.Body.String())
	}
	decision := overview.Channels[0].Decisions[0]
	if decision.Model != "wire" || decision.Operation != "responses" || decision.State != "available" || decision.Reason != "unmetered" {
		t.Fatal(decision)
	}
	if len(overview.Counts) != 8 {
		t.Fatal(overview.Counts)
	}
	for _, count := range overview.Counts {
		if count != 1 {
			t.Fatal(overview.Counts)
		}
	}
	w = get(channels+"/"+rowID+"/workspace", admin, 200)
	var work object
	must(t, json.Unmarshal(w.Body.Bytes(), &work))
	if work["capabilities"].([]any)[0].(object)["settings"].(object)["enabled"] != true || work["channel_etag"] == "" {
		t.Fatal("workspace")
	}
	testutil.SetDefaultTransport(t, db, sqlite, "rust")
	assertTransport := func(want string) {
		t.Helper()
		w := get(summary, admin, 200)
		must(t, json.Unmarshal(w.Body.Bytes(), &overview))
		if len(overview.Channels) != 1 || overview.Channels[0].Transport != want {
			t.Fatalf("want transport %s, got %s", want, w.Body)
		}
	}
	assertTransport("rust")
	now := map[bool]string{true: "ag_now()", false: "now()"}[sqlite]
	_, err = db.Exec(`UPDATE upstream_credentials SET transport_kind='go',updated_at=`+now+` WHERE id=$1`, rowID)
	must(t, err)
	assertTransport("go")
	_, err = db.Exec(`UPDATE upstream_channels SET credential_id=NULL,updated_at=`+now+` WHERE id=$1`, rowID)
	must(t, err)
	assertTransport("rust")
}

func TestRedactionPreservesTokenLimits(t *testing.T) {
	limit := object{"path": "/max_output_tokens", "value": json.Number("42")}
	secret := object{"path": "/refresh_token", "value": "SENSITIVE"}
	redact([]any{limit, secret})
	if limit["value"] != json.Number("42") || secret["value"] != "[redacted]" {
		t.Fatal("incorrect patch redaction")
	}
}
