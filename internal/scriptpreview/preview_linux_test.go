package scriptpreview

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/testutil"
)

const capabilityID = "55555555-5555-4555-8555-555555555555"
const seed = `INSERT INTO users(id,display_name) VALUES ('@id','owner');
INSERT INTO routing_groups(id,name) VALUES ('@id','group');
INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES ('@id','access','codex','https://never-used.invalid');
INSERT INTO upstream_channels(id,group_id,access_id,name) VALUES ('@id','@id','@id','channel');
INSERT INTO config_templates(id,name,document) VALUES ('@id','template','{"version":2,"api_format":"open_ai_responses","request_json":[{"op":"add","path":"/temperature","value":1}]}');
INSERT INTO channel_capabilities(id,channel_id,operation,available_models,config_template_id,override_document)
 VALUES ('@id','@id','responses','["wire"]','@id','{"version":2,"api_format":"open_ai_responses","request_json":[{"op":"replace","path":"/temperature","value":0.5}]}');
INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at,advanced_billing)
 VALUES ('@id','code','display',1000000,'1','1','1','1','2026-01-01T00:00:00.000000Z','{"request_multipliers":[{"json_pointer":"/temperature","value":0.25,"multiplier":1.2},{"json_pointer":"/reasoning/effort","value":"high","multiplier":2},{"json_pointer":"/reasoning_effort","value":"high","multiplier":3}]}');
INSERT INTO transform_scripts(id,name,sdk_version,source,updated_at) VALUES ('@id','script',1,'invalid draft',ag_now());
INSERT INTO transform_script_versions VALUES ('@id',1,1,'transform({request(req){req.set("reasoning.effort","low")}})','["request"]','{}','digest','@id',ag_now());
UPDATE transform_scripts SET active_version=1;
INSERT INTO capability_scripts VALUES ('@id',0,'@id',true,'{}'),('@id',1,'@id',false,'{}');
INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES ('@chat','anon','general','https://never-used.invalid');
INSERT INTO upstream_channels(id,group_id,access_id,name) VALUES ('@chat','@id','@chat','chat');
INSERT INTO channel_capabilities(id,channel_id,operation,available_models) VALUES ('@chat','@chat','chat_completion','["wire"]');
INSERT INTO channel_capabilities(id,channel_id,operation,available_models) VALUES ('@gemini','@chat','gemini_generate_content','["wire"]');
PRAGMA query_only=ON;`

const chatID = "55555555-5555-4555-8555-555555555556"
const geminiID = "55555555-5555-4555-8555-555555555557"

func fixture(t *testing.T) http.Handler {
	t.Helper()
	db := testutil.SQLite(t)
	db.SetMaxOpenConns(1)
	_, err := db.Exec(strings.NewReplacer("@id", capabilityID, "@chat", chatID, "@gemini", geminiID).Replace(seed))
	if err != nil {
		t.Fatal(err)
	}
	return Handler(db, true)
}

func TestPreviewJSON(t *testing.T) {
	h := fixture(t)
	in := map[string]any{
		"capability_id": chatID, "operation": "chat_completion", "upstream_model": "wire", "sdk_version": 1,
		"source":  `transform({text(chunk,node,ctx){return ctx.client+":"+chunk+"!"}})`,
		"request": json.RawMessage(`{"model":"code","messages":[],"seed":9007199254740993}`),
		"events":  json.RawMessage(`[{"choices":[{"message":{"role":"assistant","content":"hi"}}]}]`),
	}
	out := run(t, h, in)
	if out.Delivery.Text != "other:hi!" || !bytes.Contains(out.Effective, []byte(`9007199254740993`)) {
		t.Fatalf("effective=%s text=%q", out.Effective, out.Delivery.Text)
	}
	in["source"] = `transform({wire(body){body.set("/model","other")}})`
	var failure problem
	if err := json.Unmarshal(post(t, h, in, 422), &failure); err != nil || failure.Stage != "wire" || failure.Path != "/model" {
		t.Fatalf("%+v: %v", failure, err)
	}
}

func TestPreviewGeminiStream(t *testing.T) {
	h := fixture(t)
	in := map[string]any{
		"capability_id": geminiID, "operation": "gemini_generate_content", "upstream_model": "wire", "sdk_version": 1, "stream": true,
		"source":  `transform({text(chunk,node,ctx){return (ctx.stream?"S:":"J:")+chunk}})`,
		"request": json.RawMessage(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
		"events":  json.RawMessage(`[{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]},{"candidates":[{"content":{"parts":[{"text":" there"}]},"finishReason":"STOP"}]}]`),
	}
	out := run(t, h, in)
	if out.Delivery.Text != "S:helloS: there" || bytes.Contains(out.Effective, []byte(`"stream"`)) {
		t.Fatalf("effective=%s text=%q", out.Effective, out.Delivery.Text)
	}
}

func post(t *testing.T, h http.Handler, body map[string]any, status int) []byte {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/console/v1/transforms/script-previews", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

func run(t *testing.T, h http.Handler, body map[string]any) report {
	t.Helper()
	var out report
	b := post(t, h, body, 200)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return out
}

func TestPreviewDraftReplacesDisabledSlot(t *testing.T) {
	h := fixture(t)
	in := map[string]any{"capability_id": capabilityID, "operation": "chat_completion", "upstream_model": "wire", "sdk_version": 1, "position": 1, "client": "pi",
		"source": `transform({
	configSchema:{type:"object",properties:{effort:{type:"string"}}},
	request(req,ctx){if(ctx.client==="pi" && req.get("reasoning.effort")==="low") req.set("reasoning.effort",ctx.config.effort)},
	wire(body){console.log("sample");body.set("/temperature",body.get("/temperature")/2)}
	})`, "config": map[string]string{"effort": "high"},
		"request": json.RawMessage(`{"model":"code","stream":true,"messages":[{"role":"user","content":"hi"}]}`)}
	out := run(t, h, in)
	if out.Target != "responses" || out.Provider != "codex" || !bytes.Contains(out.Effective, []byte(`"effort":"high"`)) || bytes.Contains(out.Effective, []byte(`"temperature"`)) {
		t.Fatal(string(out.Effective))
	}
	if len(out.Bindings) != 2 || out.Bindings[0].Version != 1 || !out.Bindings[1].Draft || out.Bindings[1].Enabled || !out.Bindings[1].EffectiveEnabled || !slices.Contains(out.Logs, "sample") {
		t.Fatalf("bindings=%+v logs=%v", out.Bindings, out.Logs)
	}
	if len(out.Pricing) != 3 || !out.Pricing[0].Matched || out.Pricing[0].Multiplier != "1.2" || !out.Pricing[1].Matched || out.Pricing[2].Present {
		t.Fatalf("pricing=%+v", out.Pricing)
	}
	var stages []string
	for _, change := range out.Changes {
		if change.Path == "/temperature" {
			stages = append(stages, change.Stage)
		}
	}
	if !slices.Equal(stages, []string{"dsl_template", "dsl_override", "wire", "provider"}) || len(out.Delivery.Events) != 0 {
		t.Fatalf("stages=%v delivery=%+v", stages, out.Delivery)
	}
	in["upstream_model"] = "not-on-capability"
	if b := post(t, h, in, 422); !bytes.Contains(b, []byte(`"stage":"upstream_model"`)) {
		t.Fatal(string(b))
	}
}

func TestPreviewReplayUsesActualDelivery(t *testing.T) {
	h := fixture(t)
	const item = `{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"old.example","annotations":[]}]}`
	const events = `[{"type":"response.created","response":{"id":"r1"}},
	{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"old."},
	{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"example"},
	{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"old.example"},
	{"type":"response.output_item.done","output_index":0,"item":` + item + `},
	{"type":"response.completed","response":{"id":"r1","status":"completed","output":[` + item + `]}}]`
	const first = `{"model":"code","stream":true,"input":[{"role":"user","content":"hi"}`
	in := map[string]any{"capability_id": capabilityID, "operation": "responses", "upstream_model": "wire", "sdk_version": 1,
		"source": `transform({text(chunk){return chunk}})`, "events": json.RawMessage(events), "request": json.RawMessage(first + `]}`),
		"next_request": json.RawMessage(first + `,` + item + `,{"role":"user","content":"next"}]}`)}
	out := run(t, h, in)
	if out.Delivery.Text != "old.example" || !out.Continuation.Matched || out.Continuation.Skipped != 2 || string(out.Continuation.Suffix) != `[{"content":"next","role":"user"}]` {
		t.Fatalf("text=%s proof=%+v", out.Delivery.Text, out.Continuation)
	}
	in["source"] = `transform({replace:{"old.example":"new.example"}})`
	out = run(t, h, in)
	if out.Delivery.Text != "new.example" || out.Continuation.Matched || out.Continuation.Reason != "delivery_changed" {
		t.Fatalf("text=%s proof=%+v", out.Delivery.Text, out.Continuation)
	}
	in["source"] = `transform({text(chunk){throw new Error("bad sample")}})`
	if b := post(t, h, in, 422); !bytes.Contains(b, []byte(`"stage":"text"`)) {
		t.Fatal(string(b))
	}
}

func TestPreviewChatToolReplay(t *testing.T) {
	h := fixture(t)
	const call = `{"type":"function_call","call_id":"c","name":"lookup","arguments":"{}"}`
	const events = `[{"type":"response.created","response":{"id":"r1"}},
	{"type":"response.output_item.done","output_index":0,"item":` + call + `},
	{"type":"response.completed","response":{"id":"r1","status":"completed","output":[` + call + `]}}]`
	const first = `{"model":"code","stream":true,"messages":[{"role":"user","content":"hi"}`
	const next = first + `,{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":"c","function":{"name":"lookup","arguments":"{}"}}]},
	{"role":"tool","tool_call_id":"c","content":"42"}]}`
	in := map[string]any{"capability_id": capabilityID, "operation": "chat_completion", "upstream_model": "wire", "sdk_version": 1,
		"source": `transform({text(){throw new Error("tools are not text")}})`, "events": json.RawMessage(events),
		"request": json.RawMessage(first + `]}`), "next_request": json.RawMessage(next)}
	out := run(t, h, in)
	if out.Delivery.Text != "" || !out.Continuation.Matched || out.Continuation.Skipped != 2 || string(out.Continuation.Suffix) != `[{"call_id":"c","output":"42","type":"function_call_output"}]` {
		t.Fatalf("delivery=%s proof=%+v", out.Delivery.Events, out.Continuation)
	}
	in["next_request"] = json.RawMessage(strings.Replace(next, `"hi"`, `"rewritten"`, 1))
	if got := run(t, h, in).Continuation; got.Matched || got.Reason != "base_changed" {
		t.Fatalf("rewritten history: %+v", got)
	}
}

func TestPreviewGeminiReplay(t *testing.T) {
	h := fixture(t)
	const item = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}`
	const events = `[{"type":"response.metadata","response_id":"r1"},
	{"type":"responsesapi.websocket_timing"},
	{"type":"response.created","response":{"id":"r1"}},
	{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"he"},
	{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"llo"},
	{"type":"response.output_item.done","output_index":0,"item":` + item + `},
	{"type":"response.completed","response":{"id":"r1","status":"completed","output":[` + item + `]}}]`
	const first = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}`
	const next = first + `,{"role":"model","parts":[{"text":"hello"}]},{"role":"user","parts":[{"text":"next"}]}]}`
	in := map[string]any{"capability_id": capabilityID, "operation": "gemini_generate_content", "upstream_model": "wire", "sdk_version": 1, "position": 0, "stream": true,
		"source": `transform({text(chunk){return chunk}})`, "events": json.RawMessage(events),
		"request": json.RawMessage(first + `]}`), "next_request": json.RawMessage(next)}
	out := run(t, h, in)
	if out.Delivery.Text != "hello" || !out.Continuation.Matched || out.Continuation.Skipped != 2 || string(out.Continuation.Suffix) != `[{"content":[{"text":"next","type":"input_text"}],"role":"user","type":"message"}]` {
		t.Fatalf("delivery=%s proof=%+v suffix=%s", out.Delivery.Events, out.Continuation, out.Continuation.Suffix)
	}
	in["next_request"] = json.RawMessage(strings.Replace(next, `"hello"`, `"different"`, 1))
	if got := run(t, h, in).Continuation; got.Matched || got.Reason != "echo_changed" {
		t.Fatalf("edited reply: %+v", got)
	}
	in["next_request"] = json.RawMessage(next)
	in["events"] = json.RawMessage(strings.Replace(events, `"response_id":"r1"`, `"response_id":"other"`, 1))
	if got := run(t, h, in).Continuation; got.Matched || got.Reason != "response_conflict" {
		t.Fatalf("conflicting control frame: %+v", got)
	}
	in["events"] = json.RawMessage(strings.Replace(events, "response.metadata", "response.unknown", 1))
	if b := post(t, h, in, 422); !bytes.Contains(b, []byte(`"path":"/type/response.unknown"`)) {
		t.Fatal(string(b))
	}
}

func TestPreviewGeminiToolReplay(t *testing.T) {
	h := fixture(t)
	const call = `{"type":"function_call","call_id":"c","name":"f","arguments":"{ \"n\": 1 }"}`
	const events = `[{"type":"response.created","response":{"id":"r1"}},
	{"type":"response.output_item.done","output_index":0,"item":` + call + `},
	{"type":"response.completed","response":{"id":"r1","output":[` + call + `]}}]`
	const first = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}`
	const next = first + `,{"role":"model","parts":[{"functionCall":{"id":"c","name":"f","args":{"n":1}}}]},
	{"role":"user","parts":[{"functionResponse":{"id":"c","name":"f","response":{"ok":true}}}]}]}`
	in := map[string]any{"capability_id": capabilityID, "operation": "gemini_generate_content", "upstream_model": "wire", "sdk_version": 1, "position": 0, "stream": true,
		"source": `transform({text(chunk){return chunk}})`, "events": json.RawMessage(events),
		"request": json.RawMessage(first + `]}`), "next_request": json.RawMessage(next)}
	got := run(t, h, in).Continuation
	if !got.Matched || string(got.Suffix) != `[{"call_id":"c","output":"{\"ok\":true}","type":"function_call_output"}]` {
		t.Fatalf("proof=%+v suffix=%s", got, got.Suffix)
	}
	in["next_request"] = json.RawMessage(strings.ReplaceAll(next, `"id":"c",`, ""))
	if got := run(t, h, in).Continuation; got.Matched || got.Reason != "synthetic_call_id" {
		t.Fatalf("synthetic call ID: %+v", got)
	}
}
