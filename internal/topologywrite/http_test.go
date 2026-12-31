//go:build linux

package topologywrite

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestTopology(t *testing.T) {
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	ctx := t.Context()
	db := testutil.SQLite(t)
	check(auth.BootstrapAdmin(ctx, db, true, "owner@example.test", "Owner", "correct horse battery"))
	cfg := testutil.AuthConfig(t)
	svc := testutil.Auth(t, db, true, cfg)
	m := http.NewServeMux()
	svc.Register(m)
	published := 0
	Register(m, db, true, svc, func(context.Context) error { published++; return nil })
	token := ""
	call := func(method, path, body, tag string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if tag != "" {
			r.Header.Set("If-Match", tag)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		var out map[string]any
		check(json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}
	post := func(path, body string) string {
		t.Helper()
		return call("POST", "routing/"+path, body, "", 201)["id"].(string)
	}
	tag := func(path, id string) string {
		t.Helper()
		var v string
		check(db.QueryRow("SELECT updated_at FROM "+resources[path].table+" WHERE id=$1", id).Scan(&v))
		return `"` + v + `"`
	}
	call("POST", "routing/groups", `{}`, "", 401)
	token = call("POST", "auth/login", `{"email":"owner@example.test","password":"correct horse battery"}`, "", 200)["access_token"].(string)
	call("POST", "routing/groups", `{"name":"first","name":"second","enabled":true}`, "", 422)
	call("POST", "routing/groups", `{"name":"first","Name":"second","enabled":true}`, "", 422)
	g := post("groups", `{"name":"group","enabled":true}`)
	v := tag("groups", g)
	const rename = `{"name":"other","enabled":true}`
	call("PUT", "routing/groups/"+g, rename, strings.Replace(v, ".", ",", 1), 422)
	call("PUT", "routing/groups/"+g, rename, strings.Replace(v, `Z"`, `000Z"`, 1), 200)
	call("DELETE", "routing/groups/"+g, "", v, 409)
	const accessBody = `{"name":"up","provider_kind":"general","base_url":"https://example.test/v1","enabled":true}`
	withTransport := func(body, value string) string {
		return strings.Replace(body, `{`, `{"transport_kind":`+value+`,`, 1)
	}
	call("POST", "routing/accesses", withTransport(accessBody, `"rust"`), "", 422)
	call("POST", "routing/accesses", withTransport(accessBody, `null`), "", 422)
	a := post("accesses", accessBody)
	put := func(value string, status int) {
		t.Helper()
		call("PUT", "routing/accesses/"+a, withTransport(accessBody, value), tag("accesses", a), status)
	}
	put(`"go"`, 200)
	put(`"rust"`, 422)
	call("PUT", "routing/accesses/"+a, strings.Replace(accessBody, `"name"`, `"proxy_id":null,"name"`, 1), tag("accesses", a), 200)
	call("PUT", "routing/accesses/"+a, strings.Replace(accessBody, `"name"`, `"proxy_id":"`+g+`","name"`, 1), tag("accesses", a), 422)
	call("PUT", "routing/accesses/"+a, accessBody, tag("accesses", a), 200)
	put(`"codex"`, 422)
	put(`""`, 422)
	put(`1`, 422)
	put(`null`, 422)
	ch := post("logical-channels", fmt.Sprintf(`{"name":"channel","enabled":true,"group_id":"%s","access_id":"%s","credential_id":null}`, g, a))
	call("DELETE", "routing/groups/"+g, "", tag("groups", g), 409)
	c := post("capabilities", fmt.Sprintf(`{"channel_id":"%s","settings":{"operation":"responses","enabled":true,"available_models":["wire"],"request_compression":"default","test_model":null,"test_pricing_model_id":null,"auto_disable_allowed":false},"billing_multiplier":"0.500"}`, ch))
	batch := func(stamp string) string {
		return fmt.Sprintf(`{"items":[{"id":"%s","updated_at":%s}],"changes":{"append_model":"other"}}`, c, stamp)
	}
	stamp := tag("capabilities", c)
	call("POST", "routing/capabilities/batch", batch(stamp), "", 200)
	call("POST", "routing/capabilities/batch", batch(stamp), "", 409)
	call("POST", "routing/capabilities/"+c+"/recover", "", tag("capabilities", c), 200)
	model := uuid.NewString()
	_, e := db.Exec(`INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES($1,'client','Client',1000000,'2','1','0','3',ag_now())`, model)
	check(e)
	profile := post("profiles", fmt.Sprintf(`{"model_id":"%s"}`, model))
	body := fmt.Sprintf(`{"model_routing_profile_id":"%s","operation":"responses","enabled":true,"routing_tiers":[{"priority":0,"selection_strategy":"weighted_random","candidates":[{"capability_id":"%s","upstream_model":"wire","weight":1}]}]}`, profile, c)
	rule := post("operation-rules", body)
	cross := strings.Replace(body, `"responses"`, `"chat_completion"`, 1)
	call("POST", "routing/operation-rules", strings.Replace(body, `"responses"`, `"images_generation"`, 1), "", 422)
	call("POST", "routing/operation-rules", strings.Replace(cross, `"weight"`, `"target_operation":"responses","weight"`, 1), "", 422)
	post("operation-rules", cross)
	var target string
	check(db.QueryRow(`SELECT target_operation FROM model_capability_candidates WHERE operation='chat_completion'`).Scan(&target))
	if target != "responses" {
		t.Fatal(target)
	}
	old := tag("operation-rules", rule)
	call("PUT", "routing/operation-rules/"+rule, strings.Replace(body, "wire", "missing", 1), old, 422)
	call("PUT", "routing/operation-rules/"+rule, body, old, 200)
	call("DELETE", "routing/capabilities/"+c, "", tag("capabilities", c), 200)
	var enabled bool
	var count int
	check(db.QueryRow(`SELECT enabled,(SELECT count(*) FROM model_capability_tiers) FROM model_operation_rules WHERE id=$1`, rule).Scan(&enabled, &count))
	if enabled || count != 0 {
		t.Fatal("orphan graph")
	}
	call("DELETE", "routing/logical-channels/"+ch, "", tag("logical-channels", ch), 200)
	call("DELETE", "routing/groups/"+g, "", tag("groups", g), 200)
	check(db.QueryRow(`SELECT count(*) FROM audit_logs WHERE actor_type='user' AND object_type IN ('routing_group','logical_channel','channel_capability','upstream_access','operation_rule','model_routing_profile')`).Scan(&count))
	if count != published || count != 17 {
		t.Fatal(count, published)
	}

	_, e = db.Exec(`UPDATE system_settings SET value=json_set(value,'$.upstream.default_transport','rust'),updated_at=ag_now() WHERE setting_key='forwarding_policy'`)
	check(e)
	put(`"go"`, 422)
	put(`"rust"`, 200)
	sub := fmt.Sprintf(`{"name":"subscription","provider_kind":%q,"base_url":"https://subscription.test","enabled":true}`, providertest.Kind)
	call("POST", "routing/accesses", sub, "", 422)
	ctx = provider.WithRegistry(ctx, providertest.Registry())
	access := post("accesses", withTransport(sub, `"rust"`))
	group := post("groups", `{"name":"subscription","enabled":true}`)
	channel := fmt.Sprintf(`{"name":"subscription","enabled":true,"group_id":"%s","access_id":"%s","credential_id":null}`, group, access)
	call("POST", "routing/logical-channels", channel, "", 422)
	cred := uuid.NewString()
	_, e = db.Exec(`INSERT INTO upstream_credentials(id,name,provider_kind,kind,allowed_base_urls) VALUES($1,'subscription',$2,'oauth','["https://subscription.test"]')`, cred, providertest.Kind)
	check(e)
	_, e = db.Exec(`INSERT INTO oauth_credentials(credential_id,label,provider_kind,access_token,refresh_token,last_refreshed_at,provider_data) VALUES($1,'subscription',$2,'opaque','refresh',ag_now(),'{"workspace_id":"a"}')`, cred, providertest.Kind)
	check(e)
	channel = strings.Replace(channel, "null", `"`+cred+`"`, 1)
	call("POST", "routing/logical-channels", strings.Replace(channel, `{`, `{"filter_client_metadata":true,`, 1), "", 422)
	bound := post("logical-channels", channel)
	second := post("logical-channels", strings.Replace(channel, `"subscription"`, `"backup"`, 1))
	permit := strings.Replace(channel, `{`, `{"allow_extra_credits":true,"allowed_clients":[],"lock_session":false,"filter_client_metadata":false,"upstream_session_header":null,"upstream_user_agent":"",`, 1)
	call("PUT", "routing/logical-channels/"+bound, strings.Replace(permit, `"filter_client_metadata":false`, `"filter_client_metadata":true`, 1), tag("logical-channels", bound), 422)
	call("PUT", "routing/logical-channels/"+bound, permit, tag("logical-channels", bound), 200)
	var firstAllowed, secondAllowed bool
	check(db.QueryRow(`SELECT a.allow_extra_credits,b.allow_extra_credits FROM upstream_channels a JOIN upstream_channels b ON a.credential_id=b.credential_id WHERE a.id=$1 AND b.id=$2`, bound, second).Scan(&firstAllowed, &secondAllowed))
	if !firstAllowed || secondAllowed {
		t.Fatal("channel permission must not follow the credential")
	}
	capability := fmt.Sprintf(`{"channel_id":"%s","settings":{"operation":"responses","enabled":true,"available_models":["wire"],"request_compression":"default","test_model":null,"test_pricing_model_id":null,"auto_disable_allowed":false}}`, bound)
	call("POST", "routing/capabilities", strings.Replace(capability, "responses", "chat_completion", 1), "", 422)
	capID := post("capabilities", capability)
	ctx = t.Context()
	call("PUT", "routing/capabilities/"+capID, capability, tag("capabilities", capID), 422)
	var data string
	check(db.QueryRow(`SELECT o.provider_data FROM oauth_credentials o JOIN upstream_channels c ON c.credential_id=o.credential_id JOIN channel_capabilities k ON k.channel_id=c.id WHERE k.id=$1 AND k.deleted_at IS NULL`, capID).Scan(&data))
	if data != `{"workspace_id":"a"}` {
		t.Fatal("lost credential after provider removal")
	}
}
