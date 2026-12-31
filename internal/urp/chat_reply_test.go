package urp

import (
	"encoding/json"
	"testing"
)

func TestChatReasoningRoundTrip(t *testing.T) {
	const body = `{"choices":[{"message":{"reasoning_content":"why","content":"ok","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
	for _, source := range []string{responses, messages, gemini} {
		converted, err := ConvertResponse(Options{Source: source, Target: chat}, []byte(body))
		check(t, err)
		out, err := ConvertResponse(Options{Source: chat, Target: source}, converted)
		check(t, err)
		want := obj(choice(t, []byte(body))["message"])
		want["role"] = "assistant"
		equal(t, choice(t, out)["message"], want)
	}
}

func TestChatReasoningSnapshots(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: responses})
	push(t, s, `{"type":"response.created","response":{"id":"r"}}`)
	equal(t, len(push(t, s, `{"type":"response.reasoning_summary_text.delta","delta":"summary"}`)), 0)
	first := push(t, s, `{"type":"response.reasoning_text.delta","output_index":0,"content_index":0,"delta":"原"}`)
	equal(t, len(first), 1)
	equal(t, choice(t, first[0].Data)["delta"], object{"reasoning_content": "原"})
	last := push(t, s, `{"type":"response.reasoning_text.done","text":"原文"}`)
	equal(t, choice(t, last[0].Data)["delta"], object{"reasoning_content": "文"})
	const item = `{"type":"reasoning","summary":[{"type":"summary_text","text":"summary"}],"encrypted_content":"cipher","content":[{"type":"reasoning_text","text":"原文"}]}`
	equal(t, len(push(t, s, `{"type":"response.content_part.done","part":{"type":"reasoning_text","text":"原文"}}`)), 0)
	equal(t, len(push(t, s, `{"type":"response.output_item.done","item":`+item+`}`)), 0)
	tool := push(t, s, `{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"a","name":"f","arguments":"{}"}}`)
	equal(t, call(t, tool[0])["index"], json.Number("0"))
	end := push(t, s, `{"type":"response.completed","response":{"output":[`+item+`,{"type":"function_call","call_id":"a","name":"f","arguments":"{}"}]}}`)
	equal(t, len(end), 2)
	equal(t, choice(t, end[0].Data)["finish_reason"], "tool_calls")
	equal(t, s.Replayable(), false)
}

func TestChatReasoningOnly(t *testing.T) {
	s := NewStream(Options{Source: responses, Target: chat})
	first := push(t, s, `{"choices":[{"delta":{"reasoning_content":"why"}}]}`)
	equal(t, first[len(first)-1].Name, "response.reasoning_text.delta")
	push(t, s, `{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"prompt_cache_hit_tokens":7,"prompt_cache_miss_tokens":2,"completion_tokens":4,"completion_tokens_details":{"reasoning_tokens":3,"safety_tokens":1}}}`)
	end := push(t, s, "[DONE]")
	equal(t, end[0].Name, "response.reasoning_text.done")
	equal(t, decode(t, end[0].Data)["text"], "why")
	r := obj(decode(t, end[len(end)-1].Data)["response"])
	item := obj(list(r["output"])[0])
	equal(t, item["type"], "reasoning")
	equal(t, item["content"], []any{object{"type": "reasoning_text", "text": "why"}})
	equal(t, item["summary"], []any{})
	equal(t, r["usage"], decode(t, []byte(`{"input_tokens":9,"input_tokens_details":{"cached_tokens":7},"output_tokens":4,"output_tokens_details":{"reasoning_tokens":3,"safety_tokens":1},"total_tokens":13}`)))
}

func TestChatThinkingStreamWithCalls(t *testing.T) {
	s := NewStream(Options{Source: messages, Target: chat})
	e := push(t, s, `{"choices":[{"delta":{"reasoning_content":"A","content":"answer"}}]}`)
	equal(t, decode(t, e[1].Data)["content_block"], object{"type": "thinking", "thinking": ""})
	equal(t, decode(t, e[2].Data)["delta"], object{"type": "thinking_delta", "thinking": "A"})
	equal(t, e[3].Name, "content_block_stop")
	equal(t, decode(t, e[5].Data)["delta"], object{"type": "text_delta", "text": "answer"})
	push(t, s, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"f","arguments":"{"}}]}}]}`)
	e = push(t, s, `{"choices":[{"delta":{"reasoning_content":"B","tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}`)
	equal(t, decode(t, e[len(e)-1].Data)["delta"], object{"type": "thinking_delta", "thinking": "B"})
	e = push(t, s, "[DONE]")
	equal(t, obj(decode(t, e[1].Data)["content_block"])["id"], "a")
	equal(t, decode(t, e[2].Data)["delta"], object{"type": "input_json_delta", "partial_json": "{}"})
}

func TestChatThinkingFromMessages(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: messages})
	push(t, s, `{"type":"message_start","message":{"usage":{"input_tokens":2,"cache_read_input_tokens":5,"cache_creation_input_tokens":1}}}`)
	push(t, s, `{"type":"content_block_start","content_block":{"type":"thinking","thinking":""}}`)
	part := push(t, s, `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"why"}}`)
	equal(t, len(part), 1)
	equal(t, choice(t, part[0].Data)["delta"], object{"reasoning_content": "why"})
	equal(t, len(push(t, s, `{"type":"content_block_delta","delta":{"type":"signature_delta","signature":"secret"}}`)), 0)
	push(t, s, `{"type":"content_block_stop"}`)
	equal(t, len(push(t, s, `{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"cipher"}}`)), 0)
	push(t, s, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`)
	end := push(t, s, `{"type":"message_stop"}`)
	u := obj(decode(t, end[0].Data)["usage"])
	equal(t, u["prompt_tokens"], json.Number("8"))
	equal(t, u["prompt_cache_miss_tokens"], json.Number("3"))
	equal(t, u["prompt_cache_hit_tokens"], json.Number("5"))
}

func TestChatGeminiThoughtStream(t *testing.T) {
	s := NewStream(Options{Source: gemini, Target: chat})
	push(t, s, `{"choices":[{"delta":{"reasoning_content":"why"},"finish_reason":"stop"}]}`)
	e := push(t, s, "[DONE]")
	equal(t, googleParts(t, e[0].Data), []any{object{"thought": true, "text": "why"}})
	back := NewStream(Options{Source: chat, Target: gemini})
	first := push(t, back, string(e[0].Data))
	equal(t, choice(t, first[1].Data)["delta"], object{"reasoning_content": "why"})
}

func TestChatFinalUsage(t *testing.T) {
	for _, include := range []bool{false, true} {
		s := NewStream(Options{Source: chat, Target: responses, IncludeUsage: include})
		start := push(t, s, `{"type":"response.created","response":{"id":"r"}}`)
		v, present := decode(t, start[0].Data)["usage"]
		equal(t, present, include)
		equal(t, v, nil)
		end := push(t, s, `{"type":"response.completed","response":{"output":[],"usage":{"input_tokens":8,"input_tokens_details":{"cached_tokens":0},"output_tokens":3,"output_tokens_details":{"reasoning_tokens":2,"safety_tokens":1}}}}`)
		equal(t, len(end), 2)
		equal(t, choice(t, end[0].Data)["finish_reason"], "stop")
		equal(t, decode(t, end[0].Data)["usage"], decode(t, []byte(`{"prompt_tokens":8,"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":8,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens":3,"completion_tokens_details":{"reasoning_tokens":2,"safety_tokens":1},"total_tokens":11}`)))
		equal(t, string(end[1].Data), "[DONE]")
	}
	out, err := ConvertResponse(Options{Source: chat, Target: responses}, []byte(`{"output":[],"usage":{"input_tokens":8,"output_tokens":3}}`))
	check(t, err)
	equal(t, decode(t, out)["usage"], decode(t, []byte(`{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}`)))
}

func TestChatFailedFinish(t *testing.T) {
	o := Options{Source: responses, Target: chat}
	for _, reason := range []string{"aborted", "insufficient_system_resource"} {
		out, err := ConvertResponse(o, []byte(`{"choices":[{"message":{"content":"partial"},"finish_reason":"`+reason+`"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
		check(t, err)
		m := decode(t, out)
		equal(t, m["status"], "failed")
		equal(t, obj(m["error"])["code"], reason)
		equal(t, obj(m["usage"])["total_tokens"], json.Number("4"))
	}
	s := NewStream(o)
	push(t, s, `{"choices":[{"delta":{"content":"partial"}}]}`)
	fail := push(t, s, `{"choices":[],"error":{"code":"busy","message":"busy"},"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
	equal(t, fail[0].Name, "response.failed")
	equal(t, obj(obj(decode(t, fail[0].Data)["response"])["usage"])["total_tokens"], json.Number("4"))
	tail, err := s.Finish()
	check(t, err)
	equal(t, len(tail), 0)
	filtered, err := ConvertResponse(o, []byte(`{"choices":[{"message":{"content":"","refusal":"blocked"},"finish_reason":"content_filter"}]}`))
	check(t, err)
	equal(t, decode(t, filtered)["status"], "incomplete")
}

func TestChatHandOffBoundaries(t *testing.T) {
	o := Options{Source: chat, Target: responses}
	out, err := ConvertResponse(o, []byte(`{"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"abstract"}],"encrypted_content":"cipher"}],"usage":{"input_tokens":3,"input_tokens_details":{"cached_tokens":4},"output_tokens":1}}`))
	check(t, err)
	equal(t, choice(t, out)["message"], object{"role": "assistant", "content": ""})
	equal(t, decode(t, out)["usage"], decode(t, []byte(`{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}`)))
	for _, source := range []string{messages, gemini} {
		s := NewStream(Options{Source: source, Target: responses})
		equal(t, len(push(t, s, `{"type":"response.reasoning_text.delta","delta":"why"}`)), 0)
		push(t, s, `{"type":"response.completed","response":{"output":[{"type":"reasoning","content":[{"type":"reasoning_text","text":"why"}]}]}}`)
		equal(t, s.Replayable(), false)
	}
	_, err = ConvertResponse(Options{Source: responses, Target: chat}, []byte(`{"choices":[{"message":{"server_tool_calls":[{"calls":[{"type":"deepseek_read_url","signature":"secret"}]}]},"finish_reason":"stop"}]}`))
	equal(t, err.(*Unsupported).Path, "/choices/0/delta/server_tool_calls")
}

func TestChatErrorUsageWithoutDone(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: responses})
	end := push(t, s, `{"type":"response.failed","response":{"usage":{"input_tokens":2,"output_tokens":1}}}`)
	equal(t, len(end), 1)
	m := decode(t, end[0].Data)
	equal(t, m["choices"], []any{})
	equal(t, obj(m["error"])["code"], "response.failed")
	equal(t, obj(m["usage"])["total_tokens"], json.Number("3"))
	out, err := ConvertResponse(Options{Source: responses, Target: chat}, []byte(`{"id":"err","error":{"code":"busy"},"usage":{"prompt_tokens":7,"completion_tokens":1}}`))
	check(t, err)
	m = decode(t, out)
	equal(t, m["id"], "err")
	equal(t, m["status"], "failed")
	equal(t, obj(m["error"])["code"], "busy")
	equal(t, obj(m["usage"])["total_tokens"], json.Number("8"))
}

func TestChatConflictingCacheCounts(t *testing.T) {
	for _, hit := range []string{`"prompt_cache_hit_tokens":4`, `"prompt_tokens_details":{"cached_tokens":4}`} {
		b, err := ConvertResponse(Options{Source: messages, Target: chat}, []byte(`{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_cache_miss_tokens":9,`+hit+`}}`))
		check(t, err)
		m := decode(t, b)
		equal(t, obj(list(m["content"])[0])["text"], "OK")
		equal(t, m["usage"], object{"output_tokens": json.Number("5")})
	}
	b, err := ConvertResponse(Options{Source: chat, Target: gemini}, []byte(`{"candidates":[{"content":{"parts":[{"text":"OK"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"toolUsePromptTokenCount":2,"cachedContentTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":7}}`))
	check(t, err)
	equal(t, decode(t, b)["usage"], decode(t, []byte(`{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}`)))
}

func TestChatInterruptedUsageTail(t *testing.T) {
	for _, reason := range []string{"aborted", "insufficient_system_resource"} {
		s := NewStream(Options{Source: responses, Target: chat})
		push(t, s, `{"choices":[{"delta":{"content":"partial"}}]}`)
		equal(t, len(push(t, s, `{"choices":[{"delta":{},"finish_reason":"`+reason+`"}]}`)), 0)
		equal(t, len(push(t, s, `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)), 0)
		end := push(t, s, "[DONE]")
		equal(t, len(end), 1)
		equal(t, end[0].Name, "response.failed")
		r := obj(decode(t, end[0].Data)["response"])
		equal(t, obj(r["error"])["code"], reason)
		equal(t, obj(r["usage"])["total_tokens"], json.Number("4"))
		tail, err := s.Finish()
		check(t, err)
		equal(t, len(tail), 0)
	}
}

func TestChatGeminiFilterUsage(t *testing.T) {
	const blocked = `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":0,"totalTokenCount":7}}`
	o := Options{Source: chat, Target: gemini}
	b, err := ConvertResponse(o, []byte(blocked))
	check(t, err)
	failure := decode(t, b)
	equal(t, obj(failure["error"])["code"], "content_filter")
	equal(t, failure["usage"], decode(t, []byte(`{"prompt_tokens":7,"completion_tokens":0,"total_tokens":7}`)))
	events := push(t, NewStream(o), blocked)
	equal(t, decode(t, events[len(events)-1].Data)["usage"], failure["usage"])
}
