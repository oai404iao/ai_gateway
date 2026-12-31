package scriptpreview

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPreviewMessagesReplay(t *testing.T) {
	h := fixture(t)
	const text = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"checking"}]}`
	const call = `{"type":"function_call","call_id":"c","name":"lookup","arguments":"{ \"z\": [], \"id\": 9007199254740993 }"}`
	const events = `[{"type":"response.created","response":{"id":"r1"}},
	{"type":"response.output_item.done","output_index":0,"item":` + text + `},
	{"type":"response.output_item.done","output_index":1,"item":` + call + `},
	{"type":"response.completed","response":{"id":"r1","status":"completed","output":[` + text + `,` + call + `]}}]`
	const first = `{"model":"code","stream":true,"messages":[{"role":"user","content":"hi"}`
	const next = first + `,{"role":"assistant","content":[{"type":"text","text":"checking"},
	{"type":"tool_use","id":"c","name":"lookup","input":{"id":9007199254740993,"z":[]}}]},
	{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"42"}]}]}`
	in := map[string]any{"capability_id": capabilityID, "operation": "anthropic_messages", "upstream_model": "wire", "sdk_version": 1,
		"position": 0, "source": `transform({text(s){return s}})`, "events": json.RawMessage(events),
		"request": json.RawMessage(first + `],"max_tokens":64}`), "next_request": json.RawMessage(next)}
	out := run(t, h, in)
	if len(out.Losses) != 1 || out.Losses[0].Path != "/max_tokens" || strings.Contains(string(out.Effective), "max_output_tokens") {
		t.Fatalf("effective=%s losses=%+v", out.Effective, out.Losses)
	}
	if out.Delivery.Text != "checking" || !out.Continuation.Matched || out.Continuation.Skipped != 3 || string(out.Continuation.Suffix) != `[{"call_id":"c","output":"42","type":"function_call_output"}]` {
		t.Fatalf("delivery=%s proof=%+v", out.Delivery.Events, out.Continuation)
	}
	in["next_request"] = json.RawMessage(strings.Replace(next, "9007199254740993", "9007199254740992", 1))
	if got := run(t, h, in).Continuation; got.Matched || got.Reason != "echo_changed" {
		t.Fatalf("edited arguments: %+v", got)
	}
}
