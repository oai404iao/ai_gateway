package relay_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestModelsCatalog(t *testing.T) {
	t.Parallel()
	svc, endpoint := relayFixture(t, t.Context(), "http://127.0.0.1:9", nil)
	endpoint = strings.TrimSuffix(endpoint, "responses") + "models"
	reload := func(sql string) {
		t.Helper()
		_, err := svc.DB.Exec(sql)
		check(t, err)
		check(t, svc.Runtime.Reload(t.Context(), svc.DB, true))
	}
	get := func(query string, h http.Header, status int) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", endpoint+query, nil)
		check(t, err)
		req.Header.Set("Authorization", "Bearer local-parity-only")
		for key, values := range h {
			req.Header[key] = values
		}
		res, err := http.DefaultClient.Do(req)
		check(t, err)
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		check(t, err)
		if res.StatusCode != status {
			t.Fatalf("got %d, want %d: %s", res.StatusCode, status, body)
		}
		return body, res.Header.Get("ETag")
	}
	const codex = "?foo=1&client_version=0.171.0"
	reload(`UPDATE models SET advanced_billing='{"service_tiers":[{"id":"auto","multiplier":7},{"id":"default","enabled":false,"multiplier":2}],"client_capabilities":{"default_service_tier":"auto"}}',updated_at=ag_now()`)
	legacy, _ := get(codex, nil, 200)
	if !bytes.Contains(legacy, []byte(`"service_tiers":[]`)) || bytes.Contains(legacy, []byte(`"default_service_tier"`)) {
		t.Errorf("advertised unavailable tiers: %s", legacy)
	}
	w := inputPost(svc.Handler(), inputRequest(strings.NewReader(`{"model":"client-model","service_tier":"auto"}`)))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "Supported service tiers: none.") {
		t.Errorf("auto with disabled default: %d %s", w.Code, w.Body)
	}
	reload(`UPDATE models SET advanced_billing='{"service_tiers":[{"id":"priority","description":"Fast","multiplier":"2"},{"id":"flex","enabled":false,"multiplier":"3"},{"id":"default","multiplier":"1"}],"client_capabilities":{"priority":-4,"context_window":345678,"default_service_tier":"priority","description":"Override","supports_parallel_tool_calls":false,"input_modalities":[],"supported_reasoning_levels":[{"effort":"low","description":"Fast"}]}}',updated_at=ag_now()`)
	body, etag := get("?other=client_version", http.Header{"If-None-Match": {"*"}}, 200)
	if etag != "" || string(body) != `{"object":"list","data":[{"id":"client-model","object":"model","owned_by":"ai-gateway"}]}` {
		t.Fatalf("unexpected standard response %q %s", etag, body)
	}
	body, etag = get(codex, nil, 200)
	sum := sha256.Sum256(body)
	if etag != fmt.Sprintf(`"%x"`, sum[:16]) {
		t.Fatalf("invalid ETag %q: %s", etag, body)
	}
	var out struct {
		Models []map[string]any    `json:"models"`
		Data   []map[string]string `json:"data"`
	}
	check(t, json.Unmarshal(body, &out))
	if len(out.Models) != 1 || len(out.Data) != 1 || out.Data[0]["id"] != "client-model" {
		t.Fatalf("bad model list %s", body)
	}
	model := out.Models[0]
	for key, want := range map[string]any{"slug": "client-model", "display_name": "Relay Model", "description": "Override", "priority": float64(-4), "context_window": float64(345678), "prefer_websockets": true, "default_service_tier": "priority", "supports_parallel_tool_calls": false, "visibility": "list", "supported_in_api": true} {
		if model[key] != want {
			t.Errorf("%s = %v, want %v", key, model[key], want)
		}
	}
	if !bytes.Contains(body, []byte(`"service_tiers":[{"id":"priority","name":"priority","description":"Fast"},{"id":"default","name":"default"}]`)) || !bytes.Contains(body, []byte(`"input_modalities":[]`)) || !bytes.Contains(body, []byte(`"supported_reasoning_levels":[{"effort":"low","description":"Fast"}]`)) || bytes.Contains(body, []byte("multiplier")) {
		t.Fatalf("bad capabilities: %s", body)
	}
	for _, h := range []http.Header{{"Originator": {"CoDeX_cli_rs"}}, {"User-Agent": {"my Codex client"}}, {"X-Codex-Client": {"any"}}} {
		got, tag := get("", h, 200)
		if tag != etag || !bytes.Equal(got, body) {
			t.Errorf("detection failed for %v", h)
		}
	}
	for _, condition := range [][]string{{etag}, {"*"}, {`"other", W/` + etag}, {`"other"`, "w/" + etag}} {
		got, tag := get("?client_version", http.Header{"If-None-Match": condition}, 304)
		if len(got) != 0 || tag != etag {
			t.Errorf("304: %q %q", tag, got)
		}
	}
	reload(`UPDATE channel_capabilities SET enabled=0,updated_at=ag_now(); UPDATE routing_groups SET enabled=0,updated_at=ag_now()`)
	get(codex, http.Header{"If-None-Match": {etag}}, 304)
	reload(`INSERT INTO routing_groups(id,name,enabled) VALUES(ag_md5_uuid('private'),'private',1);
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled)
 SELECT ag_md5_uuid('private'),ag_md5_uuid('private'),access_id,credential_id,'private',1 FROM upstream_channels;
 UPDATE channel_capabilities SET channel_id=ag_md5_uuid('private'),updated_at=ag_now() WHERE operation='responses-ws'`)
	limited, limitedTag := get(codex, http.Header{"If-None-Match": {etag}}, 200)
	if !bytes.Contains(limited, []byte(`"prefer_websockets":false`)) {
		t.Fatalf("private WS route advertised: %s", limited)
	}
	reload(`INSERT INTO api_key_channel_grants(api_key_id,channel_id) SELECT id,ag_md5_uuid('private') FROM api_keys`)
	get(codex, http.Header{"If-None-Match": {etag}}, 304)
	reload(`UPDATE channel_capabilities SET available_models='[]',updated_at=ag_now() WHERE operation='responses-ws'`)
	get(codex, http.Header{"If-None-Match": {limitedTag}}, 304)
	reload(`UPDATE api_keys SET allowed_group_ids='[]',updated_at=ag_now()`)
	empty, emptyTag := get(codex, http.Header{"If-None-Match": {limitedTag}}, 200)
	if string(empty) != `{"object":"list","data":[],"models":[]}` || emptyTag == limitedTag {
		t.Fatalf("revoked: %s", empty)
	}
	reload(`INSERT INTO api_key_channel_grants(api_key_id,channel_id) SELECT id,ag_md5_uuid('channel') FROM api_keys`)
	get(codex, http.Header{"If-None-Match": {limitedTag}}, 304)
	reload(`UPDATE channel_capabilities SET available_models='[]',updated_at=ag_now()`)
	get(codex, http.Header{"If-None-Match": {emptyTag}}, 304)
	reload(`UPDATE api_keys SET status='disabled',updated_at=ag_now()`)
	get(codex, http.Header{"If-None-Match": {"*"}}, 401)
}

func TestCodexModelOrderAndDefaults(t *testing.T) {
	t.Parallel()
	svc, endpoint := relayFixture(t, t.Context(), "http://127.0.0.1:9", nil)
	_, err := svc.DB.Exec(`CREATE TEMP TABLE extra AS SELECT 'provider/GPT-6' AS slug, -2 AS priority UNION ALL SELECT 'o3',-2 UNION ALL SELECT 'custom-codex',3;
 INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at,advanced_billing)
 SELECT ag_md5_uuid(slug),slug,slug,1000,'1','0.5','1','2',ag_now(),json_object('client_capabilities',json_object('priority',priority,'prefer_websockets',json('true'))) FROM extra;
 INSERT INTO model_routing_profiles(id,model_id) SELECT ag_md5_uuid(slug),ag_md5_uuid(slug) FROM extra;
 INSERT INTO model_operation_rules(id,model_routing_profile_id,operation) SELECT ag_md5_uuid(slug),ag_md5_uuid(slug),'responses' FROM extra;
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) SELECT ag_md5_uuid(slug),ag_md5_uuid(slug),'responses',0,'weighted_random' FROM extra;
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) SELECT ag_md5_uuid(slug),'responses','responses',ag_md5_uuid('capability-responses'),'wire-model',1 FROM extra`)
	check(t, err)
	check(t, svc.Runtime.Reload(t.Context(), svc.DB, true))
	req, err := http.NewRequestWithContext(t.Context(), "GET", strings.TrimSuffix(endpoint, "responses")+"models?client_version=1", nil)
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	defer res.Body.Close()
	var out struct {
		Data   []struct{ ID string }
		Models []struct {
			Slug   string
			Window int    `json:"context_window"`
			Patch  string `json:"apply_patch_tool_type"`
			WS     bool   `json:"prefer_websockets"`
		}
	}
	check(t, json.NewDecoder(res.Body).Decode(&out))
	if len(out.Models) != 4 || len(out.Data) != 4 {
		t.Fatalf("wrong model count: %+v", out)
	}
	for i, want := range []struct {
		slug   string
		window int
		patch  string
	}{
		{"o3", 200000, "function"}, {"provider/GPT-6", 400000, "freeform"}, {"client-model", 128000, ""}, {"custom-codex", 272000, "freeform"},
	} {
		m := out.Models[i]
		if m.Slug != want.slug || m.Window != want.window || m.Patch != want.patch || m.WS != (want.slug == "client-model") {
			t.Errorf("models[%d] = %+v, want %+v with WS only on client-model", i, m, want)
		}
		if out.Data[i].ID != []string{"client-model", "custom-codex", "o3", "provider/GPT-6"}[i] {
			t.Errorf("bad data order: %+v", out.Data)
		}
	}
}
