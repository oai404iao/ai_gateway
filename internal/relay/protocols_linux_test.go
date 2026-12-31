package relay_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func protocolFixtureService(t *testing.T, ctx context.Context, base, op string) *relay.Service {
	t.Helper()
	db := testutil.SQLite(t)
	tx, err := db.BeginTx(ctx, nil)
	check(t, err)
	defer tx.Rollback()
	for _, stmt := range strings.Split(`
 CREATE TEMP TABLE fixture AS SELECT ag_md5_uuid('user') AS uid,ag_md5_uuid('group') AS grp,ag_md5_uuid('channel') AS ch,ag_md5_uuid('channel') AS cred,ag_md5_uuid('model') AS model,ag_md5_uuid('profile') AS profile;
 CREATE TEMP TABLE operations AS SELECT :op AS op,ag_md5_uuid('capability-'||:op) AS capability,ag_md5_uuid('rule-'||:op) AS rule,ag_md5_uuid('tier-'||:op) AS tier;
 INSERT INTO users(id,email,display_name,role,status,balance_amount) SELECT uid,'proto@example.test','Proto','user','active','10' FROM fixture;
 INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at)
   SELECT model,'client-model','Proto Model',1000,'1','0.5','1','2',ag_now() FROM fixture;
 INSERT INTO routing_groups(id,name,enabled) SELECT grp,'relay',1 FROM fixture;
 INSERT INTO group_identity_registry(id,label,canonical_group_id) SELECT grp,'relay',grp FROM fixture;
 INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls) SELECT cred,'relay','bearer','upstream-secret',json_array(:mock) FROM fixture;
 INSERT INTO upstream_accesses(id,name,provider_kind,base_url,enabled) SELECT ch,'relay','general',:mock,1 FROM fixture;
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) SELECT ch,grp,ch,cred,'relay',1 FROM fixture;
 INSERT INTO api_keys(id,user_id,name,secret_value,status,allowed_group_ids) SELECT ag_md5_uuid('key'),uid,'relay','local-parity-only','active',json_array(grp) FROM fixture;
 INSERT INTO model_routing_profiles(id,model_id) SELECT profile,model FROM fixture;
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models) SELECT capability,ch,op,1,json_array('wire-model') FROM fixture,operations;
 INSERT INTO channel_identity_registry(id,label,canonical_channel_id,capability_id) SELECT capability,op,ch,capability FROM fixture,operations;
 INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled) SELECT rule,profile,op,1 FROM fixture,operations;
 INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id) SELECT rule,op,ag_now(),rule FROM operations;
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) SELECT tier,rule,op,0,'weighted_random' FROM operations;
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) SELECT tier,op,op,capability,'wire-model',1 FROM operations`, ";") {
		var args []any
		for name, v := range map[string]any{"mock": base, "op": op} {
			if strings.Contains(stmt, ":"+name) {
				args = append(args, sql.Named(name, v))
			}
		}
		_, err = tx.ExecContext(ctx, stmt, args...)
		check(t, err)
	}
	check(t, tx.Commit())
	saveQuota(t, db, "relay", included())
	s := &relay.Service{CancelDrainTimeout: 2 * time.Second, DB: db, SQLite: true, Runtime: &routing.Runtime{}}
	check(t, s.Runtime.Reload(ctx, db, true))
	return s
}

func TestAnthropicMessagesRelayEndToEnd(t *testing.T) {
	t.Parallel()
	sseResp := "" +
		"event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","model":"wire-model","usage":{"input_tokens":10,"cache_read_input_tokens":5,"cache_creation_input_tokens":2,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected upstream path: %s", r.URL.Path)
		}
		if r.Header.Get("X-Api-Key") != "" {
			t.Errorf("client x-api-key leaked upstream: %q", r.Header.Get("X-Api-Key"))
		}
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Errorf("unexpected upstream auth: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("Anthropic-Version") != "2026-10-21" {
			t.Errorf("anthropic-version not forwarded: %q", r.Header.Get("Anthropic-Version"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["model"] != "wire-model" {
			t.Errorf("bad upstream body: %v err=%v", body, err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseResp)
	}))
	defer mock.Close()

	s := protocolFixtureService(t, t.Context(), mock.URL, "anthropic_messages")
	defer s.Close()

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"client-model","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("X-Api-Key", "local-parity-only")
	req.Header.Set("Anthropic-Version", "2026-10-21")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	check(t, s.Drain(t.Context()))

	if w.Code != 200 || w.Body.String() != sseResp {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var got string
	check(t, s.DB.QueryRow(`SELECT api_format||'/'||outcome||'/'||usage_state||'/'||input_tokens||'/'||cached_input_tokens||'/'||cache_write_tokens||'/'||output_tokens FROM request_metering_facts`).Scan(&got))
	if got != "anthropic_messages/succeeded/final/17/5/2/8" {
		t.Fatalf("unexpected metering facts: %s", got)
	}
	// 10 ordinary inputs, 5 cache hits, 2 writes and 8 outputs, each billed once.
	check(t, s.DB.QueryRow(`SELECT cost_amount FROM request_settlements`).Scan(&got))
	if got != "0.0305" {
		t.Fatalf("settled %s", got)
	}
}

func TestFlatRateSettlement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, mode, body, units, amount string }{
		{"microseconds", "per_second", `{"duration":1.2345678}`, "1.234568", "0.04938272"},
		{"exponent", "per_second", `{"duration":2e0}`, "2", "0.08"},
		{"usage seconds", "per_second", `{"usage":{"seconds":12345665E-7}}`, "1.234566", "0.04938264"},
		{"unrepresentable", "per_second", `{"duration":1e18}`, "", ""},
		{"images", "per_image", `{"data":[{"b64_json":"YWJj"},{"b64_json":"YWJk"}]}`, "2", "0.08"},
		{"gemini", "per_image", `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"YWJj"}}]},"finishReason":"STOP"}]}`, "1", "0.04"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.body)
			}))
			defer mock.Close()
			op, path, body := "images_generation", "/v1/images/generations", `{"model":"client-model","prompt":"draw"}`
			if tc.name == "gemini" {
				op, path, body = "gemini_generate_content", "/v1beta/models/client-model:generateContent", `{"contents":[{"parts":[{"text":"draw"}]}]}`
			}
			s := protocolFixtureService(t, t.Context(), mock.URL, op)
			defer s.Close()
			_, err := s.DB.Exec(`UPDATE models SET billing_mode=$1,flat_unit_price='0.04',updated_at=ag_now()`, tc.mode)
			check(t, err)
			check(t, s.Runtime.Reload(t.Context(), s.DB, true))
			req := httptest.NewRequest("POST", path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer local-parity-only")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			check(t, s.Drain(t.Context()))
			if w.Code != 200 || w.Body.String() != tc.body {
				t.Fatalf("response %d %s", w.Code, w.Body)
			}
			var units, amount, receipt sql.NullString
			var intents int
			check(t, s.DB.QueryRow(`SELECT f.billable_units,f.cost_amount,r.cost_amount,(SELECT count(*) FROM request_intents)
 FROM request_metering_facts f LEFT JOIN request_settlements r ON r.request_id=f.id WHERE f.outcome='succeeded'`).Scan(&units, &amount, &receipt, &intents))
			if units.String != tc.units || amount.String != tc.amount || receipt != amount || intents != 0 {
				t.Fatalf("units=%v amount=%v receipt=%v intents=%d", units, amount, receipt, intents)
			}
		})
	}
}

func TestGeminiGenerateContentRelayEndToEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, authMode, contentType, respBody, wantPath, wantQuery, wantFacts, wantCost string
	}{
		{
			name:        "non-stream-header-auth",
			path:        "/v1beta/models/client-model:generateContent",
			authMode:    "header",
			contentType: "application/json",
			respBody:    `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":4,"candidatesTokenCount":10,"thoughtsTokenCount":3},"modelVersion":"wire-model"}`,
			wantPath:    "/v1beta/models/wire-model:generateContent",
			wantQuery:   "",
			wantFacts:   "gemini_generate_content/succeeded/final/20/4/13/3",
			wantCost:    "0.044",
		},
		{
			name:        "stream-query-auth",
			path:        "/v1beta/models/client-model:streamGenerateContent?alt=sse&key=local-parity-only",
			authMode:    "query",
			contentType: "text/event-stream",
			respBody:    `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":30,"candidatesTokenCount":5,"thoughtsTokenCount":2}}` + "\n\n",
			wantPath:    "/v1beta/models/wire-model:streamGenerateContent",
			wantQuery:   "alt=sse",
			wantFacts:   "gemini_generate_content/succeeded/final/30/0/7/2",
			wantCost:    "0.044",
		},
		{
			name:        "stream-output-without-covering-usage",
			path:        "/v1beta/models/client-model:streamGenerateContent?alt=sse",
			authMode:    "header",
			contentType: "text/event-stream",
			respBody: `data: {"candidates":[{"content":{"parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":2}}` + "\n\n" +
				`data: {"candidates":[{"content":{"parts":[{"text":" there"}]},"finishReason":"STOP"}],"usageMetadata":null}` + "\n\n",
			wantPath:  "/v1beta/models/wire-model:streamGenerateContent",
			wantQuery: "alt=sse",
			wantFacts: "gemini_generate_content/succeeded/partial/100/0/2/0",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.wantPath {
					t.Errorf("path=%s want=%s", r.URL.Path, tc.wantPath)
				}
				if r.URL.RawQuery != tc.wantQuery {
					t.Errorf("query=%q want=%q", r.URL.RawQuery, tc.wantQuery)
				}
				if r.Header.Get("X-Goog-Api-Key") != "" {
					t.Errorf("client x-goog-api-key leaked upstream")
				}
				if r.Header.Get("Authorization") != "Bearer upstream-secret" {
					t.Errorf("unexpected upstream auth: %q", r.Header.Get("Authorization"))
				}
				raw, _ := io.ReadAll(r.Body)
				if strings.Contains(string(raw), `"model"`) {
					t.Errorf("upstream gemini body must not have injected model field: %s", raw)
				}
				w.Header().Set("Content-Type", tc.contentType)
				io.WriteString(w, tc.respBody)
			}))
			defer mock.Close()

			s := protocolFixtureService(t, t.Context(), mock.URL, "gemini_generate_content")
			defer s.Close()

			req := httptest.NewRequest("POST", tc.path, strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
			if tc.authMode == "header" {
				req.Header.Set("X-Goog-Api-Key", "local-parity-only")
			}
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			check(t, s.Drain(t.Context()))

			if w.Code != 200 || w.Body.String() != tc.respBody {
				t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
			}
			var got string
			check(t, s.DB.QueryRow(`SELECT api_format||'/'||outcome||'/'||usage_state||'/'||input_tokens||'/'||cached_input_tokens||'/'||output_tokens||'/'||reasoning_tokens FROM request_metering_facts`).Scan(&got))
			if got != tc.wantFacts {
				t.Fatalf("got=%s want=%s", got, tc.wantFacts)
			}
			var cost sql.NullString
			var intents int
			check(t, s.DB.QueryRow(`SELECT r.cost_amount,(SELECT count(*) FROM request_intents)
 FROM request_metering_facts f LEFT JOIN request_settlements r ON r.request_id=f.id`).Scan(&cost, &intents))
			if cost.String != tc.wantCost || intents != 0 {
				t.Fatalf("cost=%v want=%q intents=%d", cost, tc.wantCost, intents)
			}
		})
	}
}
