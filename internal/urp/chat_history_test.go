package urp

import (
	"strings"
	"testing"
)

const sdkHistory = `{"max_tokens":20,"tools":[{"type":"function","function":{"name":"f"}}],"messages":[
 {"role":"assistant","content":"ok","reasoning_content":"first"},
 {"role":"user","content":"again"},
 {"role":"assistant","content":null,"reasoning_content":"second","refusal":null,"annotations":null,"audio":null,"function_call":null,"parsed":null,"tool_calls":[
 {"index":0,"type":"function","id":"a","function":{"name":"f","arguments":"{}","parsed_arguments":null}},
 {"index":1,"type":"function","id":"b","function":{"name":"g","arguments":"{}"}}]},
 {"role":"tool","tool_call_id":"a","content":"{}"},
 {"role":"tool","tool_call_id":"b","content":"{}"},
 {"role":"assistant","content":"","reasoning_content":"last"}]}`

func historyBody(t *testing.T, source, target, body string) []byte {
	t.Helper()
	b, _, err := ConvertRequest(Options{Source: source, Target: target}, []byte(body))
	check(t, err)
	return b
}

func TestChatReasoningReplay(t *testing.T) {
	for _, target := range []string{responses, messages, gemini} {
		t.Run(target, func(t *testing.T) {
			b := historyBody(t, chat, target, sdkHistory)
			wire := strings.Replace(string(b), `"first"`, `"changed"`, 1)
			equal(t, ValidateFinal(Options{Source: chat, Target: target}, b, []byte(wire)) != nil, true)
			back := historyBody(t, target, chat, string(b))
			turns := list(decode(t, back)["messages"])
			equal(t, len(turns), 6)
			equal(t, turns[0], object{"role": "assistant", "reasoning_content": "first", "content": "ok"})
			equal(t, obj(turns[2])["reasoning_content"], "second")
			equal(t, obj(turns[2])["content"], nil)
			equal(t, list(obj(turns[2])["tool_calls"]), decode(t, []byte(`{"calls":[{"type":"function","id":"a","function":{"name":"f","arguments":"{}"}},{"type":"function","id":"b","function":{"name":"g","arguments":"{}"}}]}`))["calls"])
			equal(t, obj(turns[3])["tool_call_id"], "a")
			equal(t, obj(turns[4])["tool_call_id"], "b")
			equal(t, turns[5], object{"role": "assistant", "reasoning_content": "last", "content": ""})
			wire = strings.Replace(string(back), `"reasoning_content":"first"`, `"other":null`, 1)
			equal(t, ValidateFinal(Options{Source: target, Target: chat}, back, []byte(wire)) != nil, true)
		})
	}
}

func TestChatThinkingAndParallelResults(t *testing.T) {
	b := historyBody(t, chat, messages, sdkHistory)
	turns := list(decode(t, b)["messages"])
	equal(t, len(turns), 5)
	equal(t, list(obj(turns[2])["content"])[0], object{"type": "thinking", "thinking": "second"})
	equal(t, len(list(obj(turns[3])["content"])), 2)
	b = historyBody(t, chat, responses, sdkHistory)
	equal(t, list(decode(t, b)["input"])[0], decode(t, []byte(`{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"first"}]}`)))
	b = historyBody(t, responses, chat, `{"input":[{"id":"rs_a","type":"reasoning","status":"completed","summary":[],"content":[{"type":"reasoning_text","text":"ab"},{"type":"reasoning_text","text":"c"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok","parsed":null,"annotations":[]}]},{"type":"function_call","name":"f","arguments":"{}","call_id":"a","parsed_arguments":null},{"type":"function_call_output","call_id":"a","output":"42"}]}`)
	equal(t, list(decode(t, b)["messages"])[0], object{"role": "assistant", "reasoning_content": "abc", "content": "ok", "tool_calls": []any{object{"type": "function", "id": "a", "function": object{"name": "f", "arguments": "{}"}}}})
}

func TestChatGeminiThoughtFrames(t *testing.T) {
	b, _, err := ConvertRequest(Options{Source: gemini, Target: chat, Stream: true}, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"thought":true,"text":"A"}]},{"role":"model","parts":[{"thought":true,"text":"B"}]},{"role":"model","parts":[{"text":"o"}]},{"role":"model","parts":[{"text":"k"}]},{"role":"model","parts":[{"functionCall":{"name":"f","id":"a"}}]},{"role":"user","parts":[{"functionResponse":{"name":"f","id":"a","response":{}}}]}]}`))
	check(t, err)
	equal(t, list(decode(t, b)["messages"])[1], object{"role": "assistant", "reasoning_content": "AB", "content": "ok", "tool_calls": []any{object{"type": "function", "id": "a", "function": object{"name": "f", "arguments": "{}"}}}})
}

func TestChatUnrepresentableHistory(t *testing.T) {
	for _, tc := range []struct{ source, target, body string }{
		{responses, chat, `{"input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"not raw"}]}]}`},
		{responses, chat, `{"input":[{"type":"reasoning","encrypted_content":"cipher","content":[{"type":"reasoning_text","text":"x"}]}]}`},
		{messages, chat, `{"max_tokens":1,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x","signature":"s"}]}]}`},
		{gemini, chat, `{"contents":[{"role":"model","parts":[{"thought":true,"text":"x","thoughtSignature":"s"}]}]}`},
		{gemini, responses, `{"contents":[{"role":"model","parts":[{"thought":true,"text":"x"}]}]}`},
		{messages, responses, `{"max_tokens":1,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x"}]}]}`},
		{chat, responses, `{"messages":[{"role":"assistant","content":"x","prefix":true}]}`},
		{chat, responses, `{"messages":[{"role":"latest_reminder","content":"x"}]}`},
		{chat, responses, `{"messages":[{"role":"assistant","content":"x","server_tool_calls":[{"signature":"s"}]}]}`},
		{chat, responses, strings.Replace(sdkHistory, `"index":0`, `"index":1`, 1)},
		{chat, responses, strings.Replace(sdkHistory, `"annotations":null`, `"annotations":[{"type":"url_citation"}]`, 1)},
		{chat, responses, strings.Replace(sdkHistory, `"audio":null`, `"audio":{}`, 1)},
		{chat, responses, strings.Replace(sdkHistory, `"parsed_arguments":null`, `"parsed_arguments":{}`, 1)},
		{chat, responses, strings.Replace(sdkHistory, `{"role":"tool"`, `{"role":"user","content":"oops"},{"role":"tool"`, 1)},
	} {
		_, _, err := ConvertRequest(Options{Source: tc.source, Target: tc.target}, []byte(tc.body))
		equal(t, err != nil, true)
	}
	_, _, err := ConvertRequest(Options{Source: chat, Target: responses, Provider: "codex", Stream: true}, []byte(`{"messages":[{"role":"assistant","reasoning_content":"","content":"ok"}]}`))
	equal(t, err != nil, true)
}

func TestChatEmptyAnnotations(t *testing.T) {
	empty := strings.Replace(sdkHistory, `"annotations":null`, `"annotations":[]`, 1)
	equal(t, decode(t, historyBody(t, chat, responses, empty)), decode(t, historyBody(t, chat, responses, sdkHistory)))
}

func TestChatRelativeHistory(t *testing.T) {
	const system = `{"role":"system","content":"be terse"},`
	const user = `{"role":"user","content":"go"},`
	const assistant = `{"role":"assistant","content":"ok"},`
	const thought = `{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"AB"}]},`
	const call = `{"type":"function_call","name":"f","call_id":"c","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"yes"}`
	const wire = `{"input":[` + user + thought + assistant + call + `]}`
	o := Options{Source: chat, Target: responses}
	split := `{"input":[` + user + thought + user + assistant + call + `]}`
	equal(t, ValidateFinal(o, []byte(wire), []byte(split)) != nil, true)
	edited := strings.Replace(`{"input":[`+system+user+thought+assistant+call+`]}`, `"ok"`, `"edited"`, 1)
	check(t, ValidateFinal(o, []byte(wire), []byte(edited)))
}

func TestChatSystemBeforeToolHistory(t *testing.T) {
	const wire = `{"messages":[{"role":"user","content":"go"},{"role":"assistant","tool_calls":[{"type":"function","id":"a","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"a","content":"ok"}]}`
	o := Options{Source: responses, Target: chat}
	before := strings.Replace(wire, `"messages":[`, `"messages":[{"role":"system","content":"be terse"},`, 1)
	check(t, ValidateFinal(o, []byte(wire), []byte(before)))
	split := strings.Replace(wire, `{"role":"tool"`, `{"role":"user","content":"new"},{"role":"tool"`, 1)
	equal(t, ValidateFinal(o, []byte(wire), []byte(split)) != nil, true)
}
