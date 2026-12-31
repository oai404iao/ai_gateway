package urp

import (
	"strings"
	"testing"
)

func TestMessagesThinkingSignature(t *testing.T) {
	const body = `{"max_tokens":64,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"x"%s},{"type":"text","text":"answer","citations":null}]}]}`
	for _, sig := range []string{``, `,"signature":null`, `,"signature":""`, `,"signature":"opaque"`} {
		t.Run(sig, func(t *testing.T) {
			input := strings.Replace(body, "%s", sig, 1)
			b, loss, err := ConvertRequest(Options{Source: messages, Target: chat}, []byte(input))
			check(t, err)
			equal(t, list(decode(t, b)["messages"])[1], object{"role": "assistant", "reasoning_content": "x", "content": "answer"})
			equal(t, len(loss) > 0, strings.Contains(sig, "opaque"))
			for _, l := range loss {
				equal(t, l.Path, "/messages/1/content/0/signature")
			}
			equal(t, string(historyBody(t, messages, messages, input)), input)
		})
	}
}

func TestMessagesCallBoundaries(t *testing.T) {
	const call = `{"role":"assistant","content":[{"type":"tool_use","name":"f","id":"x","input":{}}]}`
	const result = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":"ok"}]}`
	for _, turns := range []string{call, call + `,{"role":"user","content":"next"},` + result, call + `,` + result + `,` + result} {
		_, _, err := ConvertRequest(Options{Source: messages, Target: responses}, []byte(`{"max_tokens":32,"messages":[`+turns+`]}`))
		equal(t, err != nil, true)
	}
}

func TestMessagesPreserveThinkingOrder(t *testing.T) {
	const thought = `{"type":"thinking","thinking":"plan"}`
	const text = `{"type":"text","text":"ok"}`
	const prefix = `{"messages":[{"role":"assistant","content":[`
	o := Options{Source: responses, Target: messages}
	a := []byte(prefix + thought + `,` + text + `]}]}`)
	b := []byte(prefix + text + `,` + thought + `]}]}`)
	equal(t, ValidateFinal(o, a, b) != nil, true)
}

func TestGeminiThinkingAndTextFrames(t *testing.T) {
	const wire = `{"generationConfig":{"maxOutputTokens":12},"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"thought":true,"text":"plan"}]},{"role":"model","parts":[{"text":"answer"}]},{"role":"user","parts":[{"text":"next"}]}]}`
	b, _, err := ConvertRequest(Options{Source: gemini, Target: responses, Stream: true}, []byte(wire))
	check(t, err)
	in := list(decode(t, b)["input"])
	equal(t, len(in), 4)
	equal(t, obj(in[1])["content"], []any{object{"type": "reasoning_text", "text": "plan"}})
	equal(t, obj(in[2])["content"], []any{object{"type": "output_text", "text": "answer"}})
}

func TestResponsesHistoryMetadata(t *testing.T) {
	const wire = `{"input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"brief"}],"content":[{"type":"reasoning_text","text":"raw"}]},
	 {"role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"ok","annotations":[{"type":"url_citation","url":"https://example.org"}]}]}]}`
	b, loss, err := ConvertRequest(Options{Source: responses, Target: chat}, []byte(wire))
	check(t, err)
	equal(t, decode(t, b)["messages"], []any{object{"role": "assistant", "reasoning_content": "raw", "content": "ok"}})
	var paths []string
	for _, l := range loss {
		paths = append(paths, l.Path)
	}
	equal(t, paths, []string{"/input/0/summary", "/input/1/phase", "/input/1/content/0/annotations"})
}

func TestResponsesSystemAndParsedHistory(t *testing.T) {
	const input = `{"max_output_tokens":42,"instructions":"A","input":[{"role":"system","content":"B"},
	 {"role":"assistant","phase":"partial_answer","content":[{"type":"output_text","text":"42","parsed":42}]},
	 {"type":"function_call","name":"f","call_id":"x","arguments":"{}","parsed_arguments":{},"caller":{"type":"direct"}},
	 {"type":"function_call_output","call_id":"x","output":"42"}]}`
	b, loss, err := ConvertRequest(Options{Source: responses, Target: messages}, []byte(input))
	check(t, err)
	equal(t, decode(t, b)["system"], []any{object{"type": "text", "text": "A"}, object{"type": "text", "text": "B"}})
	equal(t, list(decode(t, b)["messages"])[0], decode(t, []byte(`{"role":"assistant","content":[{"type":"text","text":"42"},{"type":"tool_use","id":"x","name":"f","input":{}}]}`)))
	equal(t, loss[1].Path, "/input/1/content/0/parsed")
	equal(t, loss[2].Path, "/input/2/parsed_arguments")
}

func TestNativeOnlyHistory(t *testing.T) {
	for _, tc := range []struct{ source, body string }{
		{messages, `{"max_tokens":1,"messages":[{"role":"assistant","content":[{"type":"web_fetch_tool_result","kind":"read_link","tool_use_id":"c","signature":"encrypted page"}]}]}`},
		{responses, `{"input":[{"type":"reasoning","encrypted_content":"opaque","summary":[]}]}`},
		{responses, `{"input":[{"type":"item_reference","id":"ref"}]}`},
	} {
		equal(t, string(historyBody(t, tc.source, tc.source, tc.body)), tc.body)
		_, _, err := ConvertRequest(Options{Source: tc.source, Target: chat}, []byte(tc.body))
		equal(t, err != nil, true)
	}
	o := Options{Source: messages, Target: responses, Provider: "codex", Stream: true}
	_, _, err := ConvertRequest(o, []byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"raw","signature":null}]}]}`))
	equal(t, err.(*Unsupported).Path, "/messages/0/content/0")
}

func TestResponsesToolReplay(t *testing.T) {
	const input = `{"max_output_tokens":42,"input":[
	 {"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":null,"content":[{"type":"reasoning_text","text":"plan"}]},
	 {"type":"message","role":"assistant","phase":null,"status":"completed","content":[{"type":"output_text","text":"check","parsed":null,"annotations":[],"logprobs":null}]},
	 {"type":"function_call","name":"f","id":"fc_a","call_id":"a","arguments":"{}","caller":null,"namespace":null,"parsed_arguments":null},
	 {"type":"function_call","name":"g","call_id":"b","arguments":"{}"},
	 {"type":"function_call_output","call_id":"a","output":[{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"data:image/png;base64,YQ==","file_id":null}]},
	 {"type":"function_call_output","call_id":"b","output":"{}"}]}`
	const want = `{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"check"},{"type":"tool_use","name":"f","id":"a","input":{}},{"type":"tool_use","name":"g","id":"b","input":{}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[{"type":"text","text":"ok"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ=="}}]},{"type":"tool_result","tool_use_id":"b","content":"{}"}]}]}`
	for _, target := range []string{messages, gemini, chat} {
		t.Run(target, func(t *testing.T) {
			b := historyBody(t, responses, target, input)
			wire := strings.Replace(string(b), `"plan"`, `"changed"`, 1)
			equal(t, ValidateFinal(Options{Source: responses, Target: target}, b, []byte(wire)) != nil, true)
			back := historyBody(t, target, messages, string(b))
			equal(t, decode(t, back)["messages"], decode(t, []byte(want))["messages"])
		})
	}
}

func TestResponsesMessagesTextAfterCall(t *testing.T) {
	const input = `{"input":[{"role":"user","content":"go"},
	 {"type":"function_call","name":"f","call_id":"c","arguments":"{}"},
	 {"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking."}]},
	 {"type":"message","role":"assistant","content":[{"type":"output_text","text":"One moment."}]},
	 {"type":"function_call_output","call_id":"c","output":"ok"}]}`
	const want = `{"messages":[{"role":"user","content":[{"type":"text","text":"go"}]},
	 {"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{}},{"type":"text","text":"Checking."},{"type":"text","text":"One moment."}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"ok"}]}]}`
	b := historyBody(t, responses, messages, input)
	equal(t, decode(t, b)["messages"], decode(t, []byte(want))["messages"])
}

func TestMessagesMixedResults(t *testing.T) {
	const input = `{"max_tokens":42,"system":[{"type":"text","text":"A","cache_control":{"type":"ephemeral"}},{"type":"text","text":"B"}],"messages":[
	 {"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"s"},{"type":"tool_use","id":"a","name":"f","input":{},"caller":null},{"type":"tool_use","id":"b","name":"g","input":{}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":null},{"type":"tool_result","tool_use_id":"b","content":[{"type":"text","text":"ok","citations":null},{"type":"image","source":{"type":"url","url":"https://example.org/img"}}]},{"type":"text","text":"next","citations":[]}]}]}`
	b, loss, err := ConvertRequest(Options{Source: messages, Target: responses}, []byte(input))
	check(t, err)
	equal(t, loss[0].Path, "/system/0/cache_control")
	equal(t, loss[1].Path, "/messages/0/content/0/signature")
	const want = `{"input":[{"type":"message","role":"system","content":[{"type":"input_text","text":"A"},{"type":"input_text","text":"B"}]},
	 {"type":"reasoning","content":[{"type":"reasoning_text","text":""}],"summary":[]},
	 {"type":"function_call","name":"f","call_id":"a","arguments":"{}"},{"type":"function_call","name":"g","call_id":"b","arguments":"{}"},
	 {"type":"function_call_output","call_id":"a","output":""},{"type":"function_call_output","call_id":"b","output":[{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"https://example.org/img","detail":"auto"}]},
	 {"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`
	equal(t, decode(t, b)["input"], decode(t, []byte(want))["input"])
}
