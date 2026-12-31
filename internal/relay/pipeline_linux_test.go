package relay_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const chatToResponses = `
 INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled)
 SELECT ag_md5_uuid('chat-rule'),id,'chat_completion',1 FROM model_routing_profiles;
 INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id)
 VALUES(ag_md5_uuid('chat-rule'),'chat',ag_now(),ag_md5_uuid('chat-rule'));
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy)
 VALUES(ag_md5_uuid('chat-tier'),ag_md5_uuid('chat-rule'),'chat_completion',0,'weighted_random');
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight)
 SELECT ag_md5_uuid('chat-tier'),'chat_completion','responses',id,'wire-model',1 FROM channel_capabilities WHERE operation='responses';`

const liveScript = `
 INSERT INTO transform_scripts(id,name,sdk_version,source,updated_at) VALUES(ag_md5_uuid('js'),'mock',1,'draft',ag_now());
 INSERT INTO transform_script_versions(script_id,version,sdk_version,source,hooks,config_schema,digest,published_by,published_at)
 SELECT ag_md5_uuid('js'),1,1,'transform({
 request(req,ctx){if(ctx.source!=="chat_completion")throw Error("source");req.set("reasoning.effort","low")},
 wire(body){if(body.get("/reasoning/effort")!=="medium")throw Error("order");body.set("/reasoning/effort","high")},
 replace:{"old.example":"new.site"},text(s){return s.toUpperCase()}
 })','["request","wire","replace","text"]','{}','sample',id,ag_now() FROM users WHERE email='proto@example.test';
 UPDATE transform_scripts SET active_version=1;
 INSERT INTO capability_scripts SELECT id,0,ag_md5_uuid('js'),1,'{}' FROM channel_capabilities;
 UPDATE channel_capabilities SET override_document='{"version":2,"api_format":"open_ai_responses","request_json":[{"op":"replace","path":"/reasoning/effort","value":"medium"}]}',updated_at=ag_now();
 UPDATE models SET advanced_billing='{"request_multipliers":[{"json_pointer":"/reasoning/effort","value":"high","multiplier":2}]}',updated_at=ag_now();`

func chatPost(h http.Handler, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer local-parity-only")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestConvertedChatScriptToolAndSettlement(t *testing.T) {
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		body := string(raw)
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer upstream-secret" || !strings.Contains(body, `"effort":"high"`) || !strings.Contains(body, `"model":"wire-model"`) || !strings.Contains(body, `"type":"function_call_output"`) || !strings.Contains(body, `"call_id":"prev"`) {
			t.Errorf("upstream %s %s", r.URL, body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, data := range []string{
			`{"type":"response.created","response":{"id":"resp_1"}}`,
			`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"old.ex"}`,
			`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"ample"}`,
			`{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"old.example"}`,
			`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"item","call_id":"next","name":"lookup","arguments":""}}`,
			`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"q\":\"old.example\"}"}`,
			`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old.example"}]},{"type":"function_call","id":"item","call_id":"next","name":"lookup","arguments":"{\"q\":\"old.example\"}"}],"usage":{"input_tokens":4,"output_tokens":1}}}`,
		} {
			io.WriteString(w, "data: "+data+"\n\n")
			w.(http.Flusher).Flush()
		}
	}))
	defer mock.Close()
	s := protocolFixtureService(t, t.Context(), mock.URL, "responses")
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, chatToResponses+liveScript)
	w := chatPost(h, `{"model":"client-model","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"},{"role":"assistant","tool_calls":[{"id":"prev","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"prev","content":"result"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`)
	got := w.Body.String()
	if calls.Load() != 1 || w.Code != 200 || strings.Count(got, "NEW.SITE") != 1 || strings.Count(got, "old.example") != 1 || !strings.Contains(got, `"id":"next"`) || !strings.Contains(got, `"finish_reason":"tool_calls"`) || !strings.Contains(got, `"prompt_tokens":4`) || !strings.HasSuffix(got, "data: [DONE]\n\n") {
		t.Fatalf("%d calls=%d %s", w.Code, calls.Load(), got)
	}
	check(t, s.Drain(t.Context()))
	var facts string
	check(t, s.DB.QueryRow(`SELECT l.api_operation||'/'||l.target_operation||'/'||l.dispatch||'/'||l.usage_state||'/'||l.input_tokens||'/'||l.output_tokens||'/'||r.cost_amount FROM request_logs l JOIN request_settlements r ON r.request_id=l.id`).Scan(&facts))
	if facts != "chat_completion/responses/http_full/final/4/1/0.012" {
		t.Fatal(facts)
	}
}

func TestIncompatibleChatNeverDispatches(t *testing.T) {
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, nil)
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, chatToResponses)
	for _, body := range []string{`{"model":"client-model","messages":[]}`, `{"model":"client-model","stream":true,"max_completion_tokens":20,"messages":[]}`} {
		w := chatPost(h, body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "unsupported_conversion") {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	check(t, s.Drain(t.Context()))
	if calls.Load() != 0 {
		t.Fatal(calls.Load())
	}
}

func TestConvertedChatReselectsBeforeDispatchButNotOnScriptError(t *testing.T) {
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/v1/chat/completions" || !strings.Contains(string(b), `"stop":"end"`) || strings.Contains(string(b), `"reasoning_effort"`) {
			t.Errorf("%s: %q, %v", r.URL.Path, b, err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	}))
	defer mock.Close()
	s := protocolFixtureService(t, t.Context(), mock.URL, "responses")
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, chatToResponses+liveScript+`
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models)
 SELECT ag_md5_uuid('native'),channel_id,'chat_completion',1,available_models FROM channel_capabilities;
 INSERT INTO channel_identity_registry(id,label,canonical_channel_id,capability_id)
 SELECT id,'native',channel_id,id FROM channel_capabilities WHERE operation='chat_completion';
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy)
 VALUES(ag_md5_uuid('native-tier'),ag_md5_uuid('chat-rule'),'chat_completion',1,'weighted_random');
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight)
 VALUES(ag_md5_uuid('native-tier'),'chat_completion','chat_completion',ag_md5_uuid('native'),'wire-model',1);`)
	w := chatPost(h, `{"model":"client-model","messages":[{"role":"user","content":"hi"}],"stop":"end"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"content":"ok"`) {
		t.Fatalf("%d: %s", w.Code, w.Body)
	}
	publishChange(t, s, `UPDATE channel_capabilities SET override_document='{}',updated_at=ag_now() WHERE operation='responses'`)
	w = chatPost(h, `{"model":"client-model","messages":[{"role":"user","content":"hi"}]}`)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "script_apply_failed") || calls.Load() != 1 {
		t.Fatalf("%d calls=%d: %s", w.Code, calls.Load(), w.Body)
	}
	check(t, s.Drain(t.Context()))
}

func TestConvertedJSONRejectsUnrepresentableOutputBeforeCommit(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp_1","status":"completed","output":[{"type":"unknown_tool"}],"usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	defer mock.Close()
	s := protocolFixtureService(t, t.Context(), mock.URL, "responses")
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, chatToResponses)
	w := chatPost(h, `{"model":"client-model","messages":[{"role":"user","content":"hi"}]}`)
	check(t, s.Drain(t.Context()))
	if w.Code != 502 || !strings.Contains(w.Body.String(), "response_transform_failed") {
		t.Fatalf("%d: %s", w.Code, w.Body)
	}
}
