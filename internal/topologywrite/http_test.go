//go:build linux

package topologywrite

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestTopology(t *testing.T) {
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir := t.TempDir()
	check(os.Chmod(dir, 0700))
	ctx := t.Context()
	db, e := store.Open(ctx, "sqlite://"+dir+"/data")
	check(e)
	defer db.Close()
	check(auth.BootstrapAdmin(ctx, db, true, "owner@example.test", "Owner", "correct horse battery"))
	pub, priv, e := ed25519.GenerateKey(nil)
	check(e)
	secret, e := x509.MarshalPKCS8PrivateKey(priv)
	check(e)
	public, e := x509.MarshalPKIXPublicKey(pub)
	check(e)
	cfg := auth.Config{Issuer: "gateway", Audience: "console", KeyID: "test", SigningKeyPath: dir + "/key", VerificationKeyPath: dir + "/pub", AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	check(os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret}), 0600))
	check(os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	svc, e := auth.New(db, true, cfg)
	check(e)
	m := http.NewServeMux()
	svc.Register(m)
	published := 0
	Register(m, db, true, svc, func(context.Context) error { published++; return nil })
	token := ""
	call := func(method, path, body, tag string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, "/console/v1/"+path, strings.NewReader(body))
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
	g := post("groups", `{"name":"group","enabled":true}`)
	v := tag("groups", g)
	call("PUT", "routing/groups/"+g, `{"name":"other","enabled":true}`, v, 200)
	call("DELETE", "routing/groups/"+g, "", v, 409)
	a := post("accesses", `{"name":"up","connector_kind":"general","base_url":"https://example.test/v1","enabled":true}`)
	ch := post("logical-channels", fmt.Sprintf(`{"name":"channel","enabled":true,"group_id":"%s","access_id":"%s","credential_id":null}`, g, a))
	call("DELETE", "routing/groups/"+g, "", tag("groups", g), 422)
	c := post("capabilities", fmt.Sprintf(`{"channel_id":"%s","settings":{"operation":"responses","enabled":true,"available_models":["wire"],"request_compression":"default","test_model":null,"test_pricing_model_id":null,"auto_disable_allowed":false},"billing_multiplier":"0.500"}`, ch))
	batch := func(stamp string) string {
		return fmt.Sprintf(`{"items":[{"id":"%s","updated_at":%s}],"changes":{"append_model":"other"}}`, c, stamp)
	}
	stamp := tag("capabilities", c)
	call("POST", "routing/capabilities/batch", batch(stamp), "", 200)
	call("POST", "routing/capabilities/batch", batch(stamp), "", 409)
	call("POST", "routing/capabilities/"+c+"/recover", "", tag("capabilities", c), 200)
	model := uuid.NewString()
	_, e = db.Exec(`INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES($1,'client','Client',1000000,'2','1','0','3',ag_now())`, model)
	check(e)
	profile := post("profiles", fmt.Sprintf(`{"model_id":"%s"}`, model))
	body := fmt.Sprintf(`{"model_routing_profile_id":"%s","operation":"responses","enabled":true,"routing_tiers":[{"priority":0,"selection_strategy":"weighted_random","candidates":[{"capability_id":"%s","upstream_model":"wire","weight":1}]}]}`, profile, c)
	rule := post("operation-rules", body)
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
	if count != published || count != 13 {
		t.Fatal(count, published)
	}
}
