package urp

import (
	"encoding/json"
	"strings"
	"testing"
)

func googleParts(t *testing.T, b []byte) []any {
	t.Helper()
	return list(obj(obj(list(decode(t, b)["candidates"])[0])["content"])["parts"])
}

func TestGeminiResponsesCallRoundTrip(t *testing.T) {
	o := Options{Source: gemini, Target: responses}
	s := NewStream(o)
	push(t, s, `{"type":"response.output_item.added","item":{"type":"function_call","call_id":"c1","name":"lookup","arguments":""}}`)
	equal(t, len(push(t, s, `{"type":"response.function_call_arguments.delta","delta":"{\"n\":"}`)), 0)
	equal(t, len(push(t, s, `{"type":"response.function_call_arguments.done","arguments":"{\"n\":9007199254740993}"}`)), 0)
	end := push(t, s, `{"type":"response.completed","response":{"output":[{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{\"n\":9007199254740993}"}]}}`)
	equal(t, len(end), 1)
	equal(t, googleParts(t, end[0].Data)[0], decode(t, []byte(`{"functionCall":{"id":"c1","name":"lookup","args":{"n":9007199254740993}}}`)))
	equal(t, obj(list(decode(t, end[0].Data)["candidates"])[0])["finishReason"], "STOP")
	equal(t, s.Replayable(), true)
	body, _, err := ConvertRequest(o, []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"lookup","args":{"n":9007199254740993}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"lookup","response":{"data":42}}}]}]}`))
	check(t, err)
	equal(t, list(decode(t, body)["input"]), list(decode(t, []byte(`{"input":[{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{\"n\":9007199254740993}"},{"type":"function_call_output","call_id":"c1","output":"{\"data\":42}"}]}`))["input"]))
}

func TestGeminiStreamFinishesWithContent(t *testing.T) {
	s := NewStream(Options{Source: gemini, Target: responses})
	equal(t, len(push(t, s, `{"type":"response.output_text.delta","delta":"Ac"}`)), 0)
	first := push(t, s, `{"type":"response.output_text.delta","delta":"orn"}`)
	equal(t, len(first), 1)
	equal(t, googleParts(t, first[0].Data), []any{object{"text": "Ac"}})
	end := push(t, s, `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"Acorn"}]}],"usage":{"input_tokens":4,"output_tokens":1}}}`)
	equal(t, len(end), 1)
	equal(t, googleParts(t, end[0].Data), []any{object{"text": "orn"}})
	m := decode(t, end[0].Data)
	equal(t, obj(list(m["candidates"])[0])["finishReason"], "STOP")
	equal(t, obj(m["usageMetadata"])["totalTokenCount"], json.Number("5"))
	equal(t, s.Replayable(), true)
}

func TestGeminiStreamGroupsParallelCalls(t *testing.T) {
	o := Options{Source: gemini, Target: responses}
	s := NewStream(o)
	end := push(t, s, `{"type":"response.completed","response":{"output":[{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"function_call","call_id":"b","name":"f","arguments":"{}"}]}}`)
	equal(t, len(end), 1)
	equal(t, googleParts(t, end[0].Data), []any{geminiCall("a", "f", object{}), geminiCall("b", "f", object{})})
	equal(t, s.Replayable(), true)
	_, _, err := ConvertRequest(o, []byte(`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","id":"a","response":{}}}]}]}`))
	equal(t, err.(*Unsupported).Path, "/contents/0/parts/0/functionResponse")
}

func TestGeminiParallelHistory(t *testing.T) {
	o := Options{Source: gemini, Target: chat}
	const history = `{"contents":[{"role":"model","parts":[{"function_call":{"name":"weather","args":{"city":"Boston"}}},{"function_call":{"name":"weather","args":{"city":"SF"}}}]},{"role":"user","parts":[{"function_response":{"name":"weather","response":{"temp":31}}},{"function_response":{"name":"weather","response":{"temp":20}}}]}]}`
	body, loss, err := ConvertRequest(o, []byte(history))
	check(t, err)
	equal(t, len(loss), 2)
	equal(t, HasSyntheticCallID(loss), true)
	h := list(decode(t, body)["messages"])
	c := list(obj(h[0])["tool_calls"])
	equal(t, obj(c[0])["id"] != obj(c[1])["id"], true)
	equal(t, obj(h[1])["tool_call_id"], obj(c[0])["id"])
	equal(t, obj(h[2])["tool_call_id"], obj(c[1])["id"])
	equal(t, obj(h[2])["content"], `{"temp":20}`)
	for _, bad := range []string{
		strings.Replace(history, `,{"function_response":{"name":"weather","response":{"temp":20}}}`, "", 1),
		strings.Replace(history, `"name":"weather"`, `"id":"c","name":"weather"`, 1),
		strings.Replace(history, `"name":"weather"`, `"name":"other"`, 1),
		strings.Replace(history, `"function_call"`, `"thoughtSignature":"AQ==","function_call"`, 1),
	} {
		_, _, err := ConvertRequest(o, []byte(bad))
		equal(t, err != nil, true)
	}
}

func TestGeminiChatHistory(t *testing.T) {
	o := Options{Source: chat, Target: gemini}
	body, _, err := ConvertRequest(o, []byte(`{"messages":[{"role":"assistant","tool_calls":[{"type":"function","id":"a","function":{"name":"f","arguments":"{}"}},{"type":"function","id":"b","function":{"name":"g","arguments":"{}"}}]},{"role":"tool","tool_call_id":"b","content":"ok"},{"role":"tool","tool_call_id":"a","content":"{\"temp\":42}"}]}`))
	check(t, err)
	equal(t, decode(t, body), decode(t, []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"id":"a","name":"f","args":{}}},{"functionCall":{"id":"b","name":"g","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"a","name":"f","response":{"temp":42}}},{"functionResponse":{"id":"b","name":"g","response":{"output":"ok"}}}]}]}`)))
	equal(t, ValidateFinal(o, body, []byte(strings.Replace(string(body), `"temp":42`, `"temp":47`, 1))).(*Unsupported).Path, "/contents")
}

func TestGeminiCallsToMessages(t *testing.T) {
	o := Options{Source: messages, Target: gemini}
	const payload = `{"candidates":[{"content":{"role":"model","parts":[{"text":"checking"},{"functionCall":{"name":"lookup"}},{"functionCall":{"name":"lookup","args":{"n":9007199254740993}}}]},"finishReason":"STOP"}]}`
	b, err := ConvertResponse(o, []byte(payload))
	check(t, err)
	m := decode(t, b)
	equal(t, m["stop_reason"], "tool_use")
	parts := list(m["content"])
	equal(t, obj(parts[0])["text"], "checking")
	equal(t, obj(parts[1])["input"], object{})
	equal(t, obj(parts[2])["input"], object{"n": json.Number("9007199254740993")})
	equal(t, str(obj(parts[1])["id"]) != "" && obj(parts[1])["id"] != obj(parts[2])["id"], true)
	_, err = ConvertResponse(o, []byte(strings.Replace(payload, `"functionCall"`, `"thoughtSignature":"AQ==","functionCall"`, 1)))
	equal(t, err.(*Unsupported).Path, "/candidates/0/content/parts/1/thoughtSignature")
	_, err = ConvertResponse(o, []byte(strings.Replace(payload, `"text":"checking"`, `"text":"checking","thought_signature":"AQ=="`, 1)))
	equal(t, err.(*Unsupported).Path, "/candidates/0/content/parts/0/thought_signature")
}

func TestGeminiTools(t *testing.T) {
	const body = `{"tools":[{"function_declarations":[{"name":"f","description":"Find","parameters":{"type":"OBJECT","properties":{"type":{"type":"ARRAY","minItems":"1","items":{"type":"STRING","enum":["OBJECT"]}}},"required":["type"]}},{"name":"g","parametersJsonSchema":{"type":"object","additionalProperties":false}}]}],"tool_config":{"function_calling_config":{"mode":"ANY","allowed_function_names":["f"]}},"contents":[{"role":"user","parts":[{"text":"go"}]}]}`
	o := Options{Source: gemini, Target: responses, UpstreamModel: "m"}
	b, _, err := ConvertRequest(o, []byte(body))
	check(t, err)
	equal(t, decode(t, b), decode(t, []byte(`{"model":"m","stream":false,"store":false,"tools":[{"type":"function","strict":false,"name":"f","description":"Find","parameters":{"type":"object","properties":{"type":{"type":"array","minItems":1,"items":{"type":"string","enum":["OBJECT"]}}},"required":["type"]}},{"type":"function","strict":false,"name":"g","parameters":{"type":"object","additionalProperties":false}}],"tool_choice":{"type":"function","name":"f"},"input":[{"role":"user","type":"message","content":[{"type":"input_text","text":"go"}]}]}`)))
	o = Options{Source: responses, Target: gemini}
	round, _, err := ConvertRequest(o, b)
	check(t, err)
	equal(t, decode(t, round), decode(t, []byte(`{"tools":[{"functionDeclarations":[{"name":"f","description":"Find","parametersJsonSchema":{"type":"object","properties":{"type":{"type":"array","minItems":1,"items":{"type":"string","enum":["OBJECT"]}}},"required":["type"]}},{"name":"g","parametersJsonSchema":{"type":"object","additionalProperties":false}}]}],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f"]}},"contents":[{"role":"user","parts":[{"text":"go"}]}]}`)))
	equal(t, ValidateFinal(o, round, []byte(strings.Replace(string(round), `"ANY"`, `"AUTO"`, 1))).(*Unsupported).Path, "/toolConfig")
}

func TestGeminiToolConstraints(t *testing.T) {
	for _, tc := range []struct{ source, target, body, path string }{
		{chat, gemini, `{"messages":[],"tools":[{"type":"function","function":{"name":"f","strict":true}}]}`, "/tools/0/function/strict"},
		{responses, gemini, `{"input":[],"parallel_tool_calls":false}`, "/parallel_tool_calls"},
		{messages, gemini, `{"messages":[],"max_tokens":50,"tool_choice":{"type":"auto","disable_parallel_tool_use":true}}`, "/tool_choice/disable_parallel_tool_use"},
		{gemini, chat, `{"contents":[],"tools":[{"googleSearch":{}}]}`, "/tools/0/googleSearch"},
		{gemini, responses, `{"contents":[],"tools":[{"functionDeclarations":[{"name":"f","response":{"type":"OBJECT"}}]}]}`, "/tools/0/functionDeclarations/0/response"},
		{gemini, responses, `{"contents":[],"tools":[{"functionDeclarations":[{"name":"f","parameters":{},"parametersJsonSchema":{}}]}]}`, "/tools/0/functionDeclarations/0/parametersJsonSchema"},
		{gemini, chat, `{"contents":[],"generation_config":{"candidate_count":2}}`, "/generationConfig/candidate_count"},
		{gemini, responses, `{"contents":[],"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}}}`, "/toolConfig/functionCallingConfig/mode"},
		{gemini, chat, `{"contents":[],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f","g"]}}}`, "/toolConfig/functionCallingConfig/allowedFunctionNames"},
	} {
		_, _, err := ConvertRequest(Options{Source: tc.source, Target: tc.target}, []byte(tc.body))
		equal(t, err.(*Unsupported).Path, tc.path)
		native, _, err := ConvertRequest(Options{Source: tc.source, Target: tc.source}, []byte(tc.body))
		check(t, err)
		equal(t, string(native), tc.body)
	}
}

func TestGeminiStreamCallsAndUsage(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: gemini, IncludeUsage: true})
	first := push(t, s, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"},{"functionCall":{"id":"c","name":"f","args":{"x":42}}}]}}]}`)
	equal(t, call(t, first[2])["id"], "c")
	equal(t, obj(call(t, first[3])["function"])["arguments"], `{"x":42}`)
	second := push(t, s, `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"d","name":"f"}}]},"finishReason":"STOP"}]}`)
	equal(t, call(t, second[0])["index"], json.Number("1"))
	equal(t, obj(call(t, second[1])["function"])["arguments"], `{}`)
	push(t, s, `{"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":2}}`)
	end, err := s.Finish()
	check(t, err)
	equal(t, choice(t, end[0].Data)["finish_reason"], "tool_calls")
	equal(t, obj(decode(t, end[0].Data)["usage"])["total_tokens"], json.Number("9"))
}

func TestGeminiMessagesHistoryAndReply(t *testing.T) {
	o := Options{Source: messages, Target: gemini}
	b, loss, err := ConvertRequest(o, []byte(`{"max_tokens":50,"tools":[{"name":"f","input_schema":{"type":"object"}}],"tool_choice":{"type":"any"},"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"42"}]}]}`))
	check(t, err)
	equal(t, len(loss), 1)
	equal(t, loss[0].Path, "/messages/1/content/0")
	equal(t, decode(t, b), decode(t, []byte(`{"generationConfig":{"maxOutputTokens":50},"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":{"type":"object"}}]}],"toolConfig":{"functionCallingConfig":{"mode":"ANY"}},"contents":[{"role":"model","parts":[{"functionCall":{"id":"c","name":"f","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c","name":"f","response":{"output":"42"}}}]}]}`)))
	o = Options{Source: gemini, Target: messages}
	reply, err := ConvertResponse(o, []byte(`{"content":[{"type":"text","text":"before"},{"type":"tool_use","id":"c","name":"f","input":{"n":1}},{"type":"text","text":"after"}],"stop_reason":"tool_use"}`))
	check(t, err)
	equal(t, googleParts(t, reply), list(decode(t, []byte(`{"parts":[{"text":"before"},{"functionCall":{"id":"c","name":"f","args":{"n":1}}},{"text":"after"}]}`))["parts"]))
}

func TestGeminiRejectsAmbiguousCalls(t *testing.T) {
	for _, parts := range []string{
		`{"functionCall":{"name":"f","args":[]}}`,
		`{"functionCall":{"name":"f","args":{"x":1,"x":2}}}`,
		`{"functionCall":{"name":"f","partialArgs":[],"willContinue":true}}`,
		`{"functionCall":{"name":"f","id":"c"}},{"functionCall":{"id":"c","name":"g"}}`,
	} {
		_, err := ConvertResponse(Options{Source: responses, Target: gemini}, []byte(`{"candidates":[{"content":{"parts":[`+parts+`]},"finishReason":"STOP"}]}`))
		equal(t, err != nil, true)
	}
	for _, args := range []string{`null`, `[]`, `{`, `{\"x\":1,\"x\":2}`} {
		_, err := ConvertResponse(Options{Source: gemini, Target: chat}, []byte(`{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"`+args+`"}}]},"finish_reason":"tool_calls"}]}`))
		equal(t, err != nil, true)
	}
}

func TestGeminiExplicitIDsAndLegacyResultRole(t *testing.T) {
	const history = `{"generation_config":{"max_output_tokens":50,"candidate_count":1},"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","id":"a"}},{"functionCall":{"name":"f","id":"b"}}]},{"role":"function","parts":[{"functionResponse":{"name":"f","id":"b","response":{"b":2}}},{"functionResponse":{"name":"f","id":"a","response":{"a":1}}}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"OBJECT","properties":{"q":{"type":"STRING","min_length":"2","nullable":true}}}}]}],"toolConfig":{"functionCallingConfig":{"mode":"NONE"}}}`
	o := Options{Source: gemini, Target: messages}
	body, loss, err := ConvertRequest(o, []byte(history))
	check(t, err)
	equal(t, HasSyntheticCallID(loss), false)
	m := decode(t, body)
	equal(t, m["tool_choice"], object{"type": "none"})
	schema := obj(list(m["tools"])[0])["input_schema"]
	equal(t, schema, decode(t, []byte(`{"type":"object","properties":{"q":{"anyOf":[{"type":"string","minLength":2},{"type":"null"}]}}}`)))
	use := list(obj(list(m["messages"])[1])["content"])
	equal(t, use[0], object{"type": "tool_result", "tool_use_id": "b", "content": `{"b":2}`})
	_, _, err = ConvertRequest(o, []byte(strings.Replace(history, `"name":"f"`, `"name":"g"`, 1)))
	equal(t, err != nil, true)
}

func TestGeminiIntegerEnum(t *testing.T) {
	o := Options{Source: gemini, Target: responses}
	const req = `{"contents":[],"tools":[{"functionDeclarations":[{"name":"set","parameters":{"type":"OBJECT","properties":{"status":{"type":"INTEGER","enum":["10","20","9007199254740993"]}}}},{"name":"raw","parametersJsonSchema":{"type":"object","properties":{"status":{"type":"string","enum":["10","20"]}}}}]}]}`
	body, _, err := ConvertRequest(o, []byte(req))
	check(t, err)
	tools := list(decode(t, body)["tools"])
	equal(t, obj(tools[0])["parameters"], decode(t, []byte(`{"type":"object","properties":{"status":{"type":"integer","enum":[10,20,9007199254740993]}}}`)))
	equal(t, obj(tools[1])["parameters"], decode(t, []byte(`{"type":"object","properties":{"status":{"type":"string","enum":["10","20"]}}}`)))
	_, _, err = ConvertRequest(o, []byte(strings.Replace(req, `"10"`, `"invalid"`, 1)))
	equal(t, err.(*Unsupported).Path, "/tools/0/functionDeclarations/0/parameters/properties/status/enum/0")
}

func TestResponsesGeminiMixedCallRoundTrip(t *testing.T) {
	o := Options{Source: responses, Target: gemini}
	const model = `{"role":"model","parts":[{"text":"before"},{"functionCall":{"id":"c1","name":"lookup","args":{}}},{"text":"after"}]}`
	reply, err := ConvertResponse(o, []byte(`{"candidates":[{"content":`+model+`,"finishReason":"STOP"}]}`))
	check(t, err)
	history := append(list(decode(t, reply)["output"]), object{"type": "function_call_output", "call_id": "c1", "output": "{}"})
	request, err := json.Marshal(object{"input": history})
	check(t, err)
	body, _, err := ConvertRequest(o, request)
	check(t, err)
	equal(t, decode(t, body), decode(t, []byte(`{"contents":[`+model+`,{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"lookup","response":{}}}]}]}`)))
}

func TestGeminiSDKTextFrames(t *testing.T) {
	o := Options{Source: gemini, Target: responses, Stream: true}
	const user = `{"role":"user","parts":[{"text":"next"}]}`
	const frames = `{"role":"model","parts":[{"text":"Ac"}]},{"role":"model","parts":[{"text":"orn"}]}`
	const body = `{"contents":[` + user + `,` + frames + `,` + user + `]}`
	b, _, err := ConvertRequest(o, []byte(body))
	check(t, err)
	in := list(decode(t, b)["input"])
	equal(t, len(in), 3)
	equal(t, in[1], decode(t, []byte(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Acorn"}]}`)))
	for _, unproven := range []string{
		strings.Replace(body, `"text":"orn"`, `"text":"orn","annotations":[]`, 1),
		strings.Replace(body, `{"text":"orn"}`, `{"text":"or"},{"text":"n"}`, 1),
	} {
		b, _, err := ConvertRequest(o, []byte(unproven))
		check(t, err)
		equal(t, len(list(decode(t, b)["input"])), 4)
	}
	native, _, err := ConvertRequest(Options{Source: gemini, Target: gemini, Stream: true}, []byte(body))
	check(t, err)
	equal(t, string(native), body)
}
