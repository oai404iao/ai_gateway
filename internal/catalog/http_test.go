//go:build linux

package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteCatalog(t *testing.T) {
	testCatalog(t, testutil.SQLite(t), true)
}

func TestPostgresCatalog(t *testing.T) {
	testCatalog(t, testutil.Postgres(t), false)
}

func testCatalog(t *testing.T, db *sql.DB, sqlite bool) {
	cfg := testutil.AuthConfig(t)
	check(t, auth.BootstrapAdmin(t.Context(), db, sqlite, "owner@example.test", "Owner", "correct horse battery"))
	svc := testutil.Auth(t, db, sqlite, cfg)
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
	call("GET", "models", "", "", 401)
	call("GET", "model-options", "", "", 401)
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
	for _, invalid := range []string{
		strings.Replace(create, "1.25", "0.0000000000001", 1),
		strings.Replace(create, "1.25", "900000000000", 1),
		strings.Replace(create, "priority", "Bad Tier", 1),
		strings.Replace(create, "priority", "auto", 1),
		strings.Replace(create, `"service_tiers":`, `"client_capabilities":{"context_window":0},"service_tiers":`, 1),
		strings.Replace(create, `"service_tiers":`, `"long_context_tiers":null,"service_tiers":`, 1),
		strings.Replace(create, `{"source":"opaque-value"}`, `[]`, 1),
		strings.Replace(create, "0.50", "-1", 1),
	} {
		call("POST", "models", invalid, "", 422)
	}
	now := map[bool]string{true: "ag_now()", false: "now()"}[sqlite]
	update := `UPDATE system_settings SET value=$1,updated_at=` + now + ` WHERE setting_key='forwarding_policy'`
	_, err := db.Exec(update, strings.Replace(forwarding.Defaults(), `"max_retries": 1`, `"max_retries": 101`, 1))
	check(t, err)
	call("POST", "models", create, "", 422)
	_, err = db.Exec(update, forwarding.Defaults())
	check(t, err)
	if w := call("GET", "models", "", "", 200); strings.TrimSpace(w.Body.String()) != "[]" || reloads != 0 {
		t.Fatal("invalid pricing was saved")
	}
	var created mutation
	aboveDefaultLimit := create + strings.Repeat(" ", (256<<10)+1-len(create))
	check(t, json.Unmarshal(call("POST", "models", aboveDefaultLimit, "", 201).Body.Bytes(), &created))
	if uuid.Validate(created.ID) != nil || uuid.Validate(created.Correlation) != nil {
		t.Fatal(created)
	}
	call("POST", "models", create, "", 409)
	path := "models/" + created.ID
	detail := call("GET", path, "", "", 200)
	etag := detail.Header().Get("ETag")
	if etag == "" || strings.Contains(detail.Body.String(), "opaque-value") || !strings.Contains(detail.Body.String(), `"1.250000000000"`) {
		t.Fatal(detail.Body.String())
	}
	var edit map[string]any
	check(t, json.Unmarshal(detail.Body.Bytes(), &edit))
	for _, k := range []string{"id", "last_synced_at", "created_at", "updated_at", "advanced_billing"} {
		delete(edit, k)
	}
	edit["display_name"] = "Updated model"
	edit["enabled"] = false
	b, err := json.Marshal(edit)
	check(t, err)
	call("PUT", path, string(b), "", 422)
	call("PUT", path, string(b), etag, 200)
	call("PUT", path, string(b), etag, 409)
	updated := call("GET", path, "", "", 200)
	if !strings.Contains(updated.Body.String(), "priority") {
		t.Fatal("lost policy")
	}
	next := updated.Header().Get("ETag")
	var source, audit string
	check(t, db.QueryRow(`SELECT source_payload FROM models WHERE id=$1`, created.ID).Scan(&source))
	check(t, db.QueryRow(`SELECT after_redacted FROM audit_logs WHERE action='update' AND object_id=$1`, created.ID).Scan(&audit))
	if !strings.Contains(source, "opaque-value") || strings.Contains(audit, "opaque-value") || !strings.Contains(audit, "Updated model") {
		t.Fatal("source payload or audit mismatch")
	}
	_, err = db.Exec(`INSERT INTO users(id,email,display_name,role,status,password_hash,password_changed_at,user_group_id) SELECT $1,'reader@example.test','Reader','user','active',password_hash,password_changed_at,user_group_id FROM users WHERE role='admin'`, uuid.NewString())
	check(t, err)
	admin := token
	login("reader@example.test")
	call("GET", "models", "", "", 403)
	call("DELETE", path, "", next, 403)
	if w := call("GET", "model-options", "", "", 200); strings.TrimSpace(w.Body.String()) != `["managed"]` {
		t.Fatal(w.Body.String())
	}
	token = admin
	profile, rule := uuid.NewString(), uuid.NewString()
	_, err = db.Exec(`INSERT INTO model_routing_profiles(id,model_id) VALUES($1,$2)`, profile, created.ID)
	check(t, err)
	_, err = db.Exec(`INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled) VALUES($1,$2,'responses',TRUE)`, rule, profile)
	check(t, err)
	call("PUT", path, strings.Replace(string(b), `"managed"`, `"renamed"`, 1), next, 422)
	call("DELETE", path, "", etag, 409)
	call("DELETE", path, "", next, 200)
	call("GET", path, "", "", 404)
	call("DELETE", path, "", next, 404)
	var enabled bool
	check(t, db.QueryRow(`SELECT enabled FROM model_operation_rules WHERE id=$1`, rule).Scan(&enabled))
	if enabled {
		t.Fatal("still routable")
	}
	if w := call("GET", "model-options", "", "", 200); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal(w.Body.String())
	}
	var count int
	check(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE object_type='model'`).Scan(&count))
	if count != 3 || reloads != 3 {
		t.Fatal(count, reloads)
	}

	media := func(fields string) string {
		return strings.Replace(create, `"source_model_id":"managed"`, fields+`"source_model_id":"photo"`, 1)
	}
	for _, fields := range []string{
		`"billing_mode":"per_image",`,
		`"billing_mode":"per_second","flat_unit_price":null,`,
		`"billing_mode":"per_request","flat_unit_price":"",`,
		`"billing_mode":null,`,
	} {
		call("POST", "models", media(fields), "", 422)
	}
	check(t, json.Unmarshal(call("POST", "models", media(`"billing_mode":"per_image","flat_unit_price":"0.04",`), "", 201).Body.Bytes(), &created))
	path = "models/" + created.ID
	checkPrice := func(mode, rate string) string {
		t.Helper()
		detail := call("GET", path, "", "", 200)
		var price billing.Price
		check(t, json.Unmarshal(detail.Body.Bytes(), &price))
		if price.Mode != mode || price.FlatUnitPrice != rate {
			t.Fatalf("got %s/%s, want %s/%s", price.Mode, price.FlatUnitPrice, mode, rate)
		}
		return detail.Header().Get("ETag")
	}
	etag = checkPrice(billing.ModePerImage, "0.040000000000")
	call("PUT", path, strings.Replace(media(""), "Managed model", "Legacy edit", 1), etag, 200)
	etag = checkPrice(billing.ModePerImage, "0.040000000000")
	call("PUT", path, media(`"billing_mode":"per_second",`), etag, 422)
	call("PUT", path, media(`"flat_unit_price":null,`), etag, 422)
	call("PUT", path, media(`"flat_unit_price":"0",`), etag, 200)
	etag = checkPrice(billing.ModePerImage, "0")
	call("PUT", path, media(`"billing_mode":"per_second","flat_unit_price":"0.25",`), etag, 200)
	etag = checkPrice(billing.ModePerSecond, "0.250000000000")
	call("PUT", path, media(`"billing_mode":"token",`), etag, 200)
	checkPrice(billing.ModeToken, "0")
}
func TestTierAliasChangesAuthorization(t *testing.T) {
	for _, pair := range [][2]string{{"priority", "fast"}, {"fast", "priority"}} {
		policy := func(multiplier, extra string) billing.Advanced {
			a, err := billing.ParseAdvanced([]byte(`{"service_tiers":[{"id":"` + pair[0] + `","multiplier":` + multiplier + `}` + extra + `]}`))
			check(t, err)
			return a
		}
		old := policy("2", "")
		if !old.SameTierAccess(policy("3", "")) || old.SameTierAccess(policy("2", `,{"id":"`+pair[1]+`","enabled":false,"multiplier":2}`)) {
			t.Fatal(pair)
		}
	}
}
