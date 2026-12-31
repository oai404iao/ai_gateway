package urp

import (
	"encoding/json"
	"io"
	"testing"
)

func push(t *testing.T, s *Stream, data string) []Event {
	t.Helper()
	events, err := s.Push(Event{Data: []byte(data)})
	check(t, err)
	return events
}

func choice(t *testing.T, b []byte) object { t.Helper(); return obj(list(decode(t, b)["choices"])[0]) }

func call(t *testing.T, e Event) object {
	t.Helper()
	return obj(list(obj(choice(t, e.Data)["delta"])["tool_calls"])[0])
}

func TestParallelCallsAndSnapshots(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: responses, Model: "public", IncludeUsage: true})
	role := push(t, s, `{"type":"response.created","response":{"id":"r","model":"upstream"}}`)
	equal(t, decode(t, role[0].Data)["model"], "public")
	text := push(t, s, `{"type":"response.output_text.delta","output_index":0,"delta":"ok"}`)
	equal(t, obj(choice(t, text[0].Data)["delta"])["content"], "ok")
	a := push(t, s, `{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc","call_id":"a","name":"lookup","arguments":""}}`)
	equal(t, call(t, a[0])["id"], "a")
	equal(t, call(t, a[0])["index"], json.Number("0"))
	b := push(t, s, `{"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","id":"fc2","call_id":"b","name":"lookup","arguments":""}}`)
	equal(t, call(t, b[0])["index"], json.Number("1"))
	partial := push(t, s, `{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{"}`)
	equal(t, obj(call(t, partial[0])["function"])["arguments"], "{")
	second := push(t, s, `{"type":"response.function_call_arguments.done","output_index":2,"arguments":"{}"}`)
	equal(t, obj(call(t, second[0])["function"])["arguments"], "{}")
	first := push(t, s, `{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","call_id":"a","name":"lookup","arguments":"{}"}}`)
	equal(t, obj(call(t, first[0])["function"])["arguments"], "}")
	final := push(t, s, `{"type":"response.completed","response":{"id":"r","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},{"type":"function_call","call_id":"a","name":"lookup","arguments":"{}"},{"type":"function_call","call_id":"b","name":"lookup","arguments":"{}"}],"usage":{"input_tokens":11,"output_tokens":2}}}`)
	equal(t, len(final), 3)
	equal(t, choice(t, final[0].Data)["finish_reason"], "tool_calls")
	equal(t, obj(decode(t, final[1].Data)["usage"])["total_tokens"], json.Number("13"))
	equal(t, string(final[2].Data), "[DONE]")
	_, err := s.Finish()
	check(t, err)
	equal(t, s.Replayable(), true)
}

func TestReplayableAfterResponsesCompletion(t *testing.T) {
	for _, source := range []string{gemini, messages} {
		s := NewStream(Options{Source: source, Target: responses})
		push(t, s, `{"type":"response.output_text.delta","delta":"ok"}`)
		equal(t, s.Replayable(), false)
		push(t, s, `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`)
		equal(t, s.Replayable(), true)
	}
}

func TestFailureIsNotEOF(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: responses})
	push(t, s, `{"type":"response.output_text.delta","delta":"partial"}`)
	_, err := s.Finish()
	equal(t, err, io.ErrUnexpectedEOF)
	failure := push(t, s, `{"type":"response.failed","response":{"error":{"code":"bad","message":"failed"}}}`)
	equal(t, len(failure), 1)
	equal(t, obj(decode(t, failure[0].Data)["error"])["code"], "bad")
	_, err = s.Finish()
	check(t, err)
	equal(t, s.Replayable(), false)
}

func TestReasoningIsDeliveredWithoutReplay(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: responses})
	out := push(t, s, `{"type":"response.completed","response":{"id":"r","output":[{"type":"reasoning","encrypted_content":"opaque"},{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"hello"}]}]}}`)
	equal(t, obj(choice(t, out[1].Data)["delta"])["content"], "hello")
	equal(t, s.Replayable(), false)
}

func TestChatToResponseLifecycle(t *testing.T) {
	s := NewStream(Options{Source: responses, Target: chat})
	events := push(t, s, `{"id":"c","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`)
	equal(t, events[0].Name, "response.created")
	equal(t, events[4].Name, "response.output_text.delta")
	push(t, s, `{"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`)
	push(t, s, `{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":3}}`)
	end := push(t, s, "[DONE]")
	equal(t, end[3].Name, "response.incomplete")
	r := obj(decode(t, end[3].Data)["response"])
	equal(t, obj(r["usage"])["total_tokens"], json.Number("5"))
	equal(t, obj(list(obj(list(r["output"])[0])["content"])[0])["text"], "hi")
	tail, err := s.Finish()
	check(t, err)
	equal(t, len(tail), 0)
}

func TestChatCleanEOF(t *testing.T) {
	s := NewStream(Options{Source: responses, Target: chat})
	push(t, s, `{"choices":[{"delta":{"content":"hi"}}]}`)
	_, err := s.Finish()
	equal(t, err, io.ErrUnexpectedEOF)
	push(t, s, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
	push(t, s, `{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1}}`)
	end, err := s.Finish()
	check(t, err)
	equal(t, len(end), 4)
	equal(t, end[3].Name, "response.completed")
	equal(t, obj(obj(decode(t, end[3].Data)["response"])["usage"])["total_tokens"], json.Number("5"))
}

func TestControlEventsDoNotHideErrors(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: responses, Provider: "codex"})
	for _, kind := range []string{"ping", "heartbeat", "keepalive", "keep-alive", "codex.rate_limits", "codex.response.metadata"} {
		equal(t, len(push(t, s, `{"type":"`+kind+`"}`)), 0)
	}
	_, err := s.Push(Event{Data: []byte(`{"type":"response.unknown"}`)})
	equal(t, err.(*Unsupported).Path, "/type/response.unknown")
	failure := push(t, s, `{"type":"codex.rate_limits","error":{"message":"bad"}}`)
	equal(t, obj(decode(t, failure[0].Data)["error"])["message"], "bad")
}

func TestGeminiUsageAfterStop(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: gemini, IncludeUsage: true})
	push(t, s, `{"candidates":[{"content":{"parts":[{"text":"Hi"}]}}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":1,"totalTokenCount":9}}`)
	equal(t, len(push(t, s, `{"candidates":[{"finishReason":"STOP"}]}`)), 0)
	equal(t, len(push(t, s, `{"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":62,"thoughtsTokenCount":398,"totalTokenCount":468}}`)), 0)
	end, err := s.Finish()
	check(t, err)
	equal(t, len(end), 3)
	usage := obj(decode(t, end[1].Data)["usage"])
	equal(t, usage["completion_tokens"], json.Number("460"))
	equal(t, usage["total_tokens"], json.Number("468"))
	equal(t, string(end[2].Data), "[DONE]")
}

func TestMessagesAndGemini(t *testing.T) {
	o := Options{Source: messages, Target: chat, Model: "m"}
	b, _, err := ConvertRequest(o, []byte(`{"max_tokens":50,"system":"help","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{"n":9007199254740993}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"ok"}]}]}`))
	check(t, err)
	history := list(decode(t, b)["messages"])
	equal(t, obj(history[0])["role"], "system")
	equal(t, obj(history[2])["tool_call_id"], "a")
	equal(t, obj(obj(list(obj(history[1])["tool_calls"])[0])["function"])["arguments"], `{"n":9007199254740993}`)
	reply, err := ConvertResponse(o, []byte(`{"id":"r","choices":[{"message":{"tool_calls":[{"type":"function","id":"a","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
	check(t, err)
	equal(t, obj(list(decode(t, reply)["content"])[0])["id"], "a")
	s := NewStream(Options{Source: chat, Target: messages})
	push(t, s, `{"type":"message_start","message":{"id":"m"}}`)
	push(t, s, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"f","input":{}}}`)
	args := push(t, s, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`)
	equal(t, obj(call(t, args[0])["function"])["arguments"], "{}")
	push(t, s, `{"type":"content_block_stop","index":0}`)
	push(t, s, `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`)
	stop := push(t, s, `{"type":"message_stop"}`)
	equal(t, choice(t, stop[0].Data)["finish_reason"], "tool_calls")
	g := NewStream(Options{Source: responses, Target: gemini})
	push(t, g, `{"candidates":[{"content":{"parts":[{"text":"answer"}]},"finishReason":"STOP"}]}`)
	out, err := g.Finish()
	check(t, err)
	equal(t, out[len(out)-1].Name, "response.completed")
}

func TestChatJSONToolAndErrors(t *testing.T) {
	o := Options{Source: chat, Target: responses, Model: "visible"}
	out, err := ConvertResponse(o, []byte(`{"id":"r","status":"completed","output":[{"type":"function_call","id":"fc1","call_id":"c1","name":"lookup","arguments":"{}"}],"usage":{"input_tokens":12,"output_tokens":2,"input_tokens_details":{"cached_tokens":4}}}`))
	check(t, err)
	a := choice(t, out)
	equal(t, a["finish_reason"], "tool_calls")
	equal(t, obj(list(obj(a["message"])["tool_calls"])[0])["id"], "c1")
	equal(t, obj(obj(decode(t, out)["usage"])["prompt_tokens_details"])["cached_tokens"], json.Number("4"))
	o.Source = messages
	failure := ConvertError(o, 429, []byte(`{"error":{"message":"slow down","code":"rate_limit_exceeded"}}`))
	equal(t, decode(t, failure), decode(t, []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)))
}

func TestEditedDeltaIsNotReplacedByNativeSnapshot(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: responses})
	push(t, s, `{"type":"response.output_text.delta","delta":"edited"}`)
	end := push(t, s, `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"native"}]}]}}`)
	equal(t, len(end), 2)
	equal(t, choice(t, end[0].Data)["finish_reason"], "stop")
	equal(t, s.Replayable(), false)
}
