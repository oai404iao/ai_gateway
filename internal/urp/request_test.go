package urp

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func equal(t *testing.T, v, w any) {
	t.Helper()
	if !reflect.DeepEqual(v, w) {
		t.Fatalf("got %#v, want %#v", v, w)
	}
}

func decode(t *testing.T, b []byte) object { t.Helper(); m, e := parse(b); check(t, e); return m }

func TestChatToolHistory(t *testing.T) {
	o := Options{Source: chat, Target: responses, Provider: "codex", Stream: true, UpstreamModel: "up"}
	b, loss, err := ConvertRequest(o, []byte(`{"stream":true,"model":"client","messages":[{"role":"system","content":"Be terse"},{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":"c","function":{"name":"lookup","arguments":"{ }"}}]},{"role":"tool","content":"42","tool_call_id":"c"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"reasoning_effort":"high","metadata":{"key":1}}`))
	check(t, err)
	equal(t, loss[0].Path, "/metadata")
	equal(t, decode(t, b), decode(t, []byte(`{"model":"up","instructions":"","stream":true,"store":false,"reasoning":{"effort":"high"},"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"},"strict":false}],"input":[{"role":"system","type":"message","content":[{"type":"input_text","text":"Be terse"}]},{"role":"user","type":"message","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call","call_id":"c","name":"lookup","arguments":"{ }"},{"type":"function_call_output","call_id":"c","output":"42"}]}`)))
}

func TestMessagesOutputLimit(t *testing.T) {
	o := Options{Source: messages, Target: responses, Provider: "codex", Stream: true}
	body := []byte(`{"max_tokens":42,"messages":[{"role":"user","content":"hi"}]}`)
	b, losses, err := ConvertRequest(o, body)
	check(t, err)
	equal(t, losses, []Loss{{"/max_tokens", "Codex removes max_output_tokens"}})
	m := decode(t, b)
	equal(t, m["max_tokens"], nil)
	equal(t, m["max_output_tokens"], nil)
	withoutLimit := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	uncapped, losses, err := ConvertRequest(o, withoutLimit)
	check(t, err)
	equal(t, len(losses), 0)
	equal(t, decode(t, uncapped), m)

	o.Provider = "general"
	b, losses, err = ConvertRequest(o, body)
	check(t, err)
	equal(t, len(losses), 0)
	equal(t, decode(t, b)["max_output_tokens"], json.Number("42"))
	b, _, err = ConvertRequest(o, withoutLimit)
	check(t, err)
	equal(t, decode(t, b)["max_output_tokens"], nil)
}

func TestConstraints(t *testing.T) {
	for _, tc := range []struct{ source, body, path string }{
		{messages, `{"messages":[],"max_tokens":42,"temperature":0.5}`, "/temperature"},
		{chat, `{"messages":[],"max_tokens":42}`, "/max_tokens"},
		{chat, `{"messages":[{"role":"user","content":[{"type":"text","text":"a","custom":true}]}]}`, "/messages/0/content/0/custom"},
		{chat, `{"messages":[{"role":"tool","content":"x","tool_call_id":"c"}]}`, "/messages/0"},
		{chat, `{"messages":[],"stop":["end"]}`, "/stop"},
	} {
		_, _, err := ConvertRequest(Options{Source: tc.source, Target: responses, Provider: "codex", Stream: true}, []byte(tc.body))
		var u *Unsupported
		equal(t, errors.As(err, &u), true)
		equal(t, u.Path, tc.path)
	}
	o := Options{Source: chat, Target: responses}
	b, _, err := ConvertRequest(o, []byte(`{"messages":[],"max_completion_tokens":33,"response_format":{"type":"json_schema","json_schema":{"name":"data","strict":true,"schema":{"type":"object"}}}}`))
	check(t, err)
	m := decode(t, b)
	equal(t, m["max_output_tokens"], json.Number("33"))
	check(t, ValidateFinal(o, b, b))
	delete(m, "text")
	after, err := json.Marshal(m)
	check(t, err)
	equal(t, ValidateFinal(o, b, after).(*Unsupported).Path, "/text/format")
}

func TestFinalChatChoiceCount(t *testing.T) {
	o := Options{Source: responses, Target: chat}
	encoded := []byte(`{"messages":[]}`)
	multiple := []byte(`{"messages":[],"n":2}`)
	equal(t, ValidateFinal(o, encoded, multiple).(*Unsupported).Path, "/n")
	check(t, ValidateFinal(o, encoded, []byte(`{"messages":[],"n":1}`)))
	o.Source = chat
	check(t, ValidateFinal(o, encoded, multiple))
}

func TestToolReferenceMustSurvivePolicy(t *testing.T) {
	o := Options{Source: responses, Target: chat}
	b, loss, err := ConvertRequest(o, []byte(`{"model":"m","instructions":"answer briefly","input":[{"type":"function_call","id":"fc1","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"yes"}]}`))
	check(t, err)
	equal(t, loss[0].Path, "/input/0/id")
	m := decode(t, b)
	history := list(m["messages"])
	equal(t, obj(history[0])["role"], "system")
	equal(t, obj(history[2])["tool_call_id"], "c1")
	obj(history[2])["tool_call_id"] = "fc1"
	final, err := json.Marshal(m)
	check(t, err)
	equal(t, ValidateFinal(o, b, final).(*Unsupported).Path, "/messages")
}

func TestGeminiGenerationControls(t *testing.T) {
	o := Options{Source: gemini, Target: messages, UpstreamModel: "provider"}
	b, _, err := ConvertRequest(o, []byte(`{"systemInstruction":{"parts":[{"text":"help"}]},"contents":[{"role":"user","parts":[{"text":"Hi"}]}],"generation_config":{"max_output_tokens":56,"top_p":0.7}}`))
	check(t, err)
	equal(t, decode(t, b), decode(t, []byte(`{"model":"provider","stream":false,"system":[{"type":"text","text":"help"}],"messages":[{"role":"user","content":[{"type":"text","text":"Hi"}]}],"max_tokens":56,"top_p":0.7}`)))
}
