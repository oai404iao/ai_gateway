package urp

import (
	"encoding/json"
	"testing"
)

func TestMessagesResponsesReply(t *testing.T) {
	const msg = `{"content":[{"type":"thinking","thinking":"plan","signature":""},{"type":"text","text":"checking"},{"type":"tool_use","id":"c","name":"f","input":{"n":9007199254740993}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"cache_read_input_tokens":2,"output_tokens":7,"output_tokens_details":{"thinking_tokens":4,"safety_tokens":1}}}`
	want := decode(t, []byte(msg))
	out, err := ConvertResponse(Options{Source: responses, Target: messages}, []byte(msg))
	check(t, err)
	r := decode(t, out)
	equal(t, r["status"], "completed")
	equal(t, len(list(r["output"])), 3)
	equal(t, obj(list(r["output"])[0])["content"], []any{object{"type": "reasoning_text", "text": "plan"}})
	equal(t, r["usage"], decode(t, []byte(`{"input_tokens":5,"input_tokens_details":{"cached_tokens":2},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":4,"safety_tokens":1},"total_tokens":12}`)))
	back, err := ConvertResponse(Options{Source: messages, Target: responses}, out)
	check(t, err)
	m := decode(t, back)
	equal(t, m["content"], want["content"])
	equal(t, m["stop_reason"], want["stop_reason"])
	equal(t, m["usage"], want["usage"])
}

func TestResponsesThinkingToMessages(t *testing.T) {
	s := NewStream(Options{Source: messages, Target: responses})
	push(t, s, `{"type":"response.created","response":{"id":"r"}}`)
	equal(t, len(push(t, s, `{"type":"response.reasoning_summary_text.delta","delta":"abstract"}`)), 0)
	first := push(t, s, `{"type":"response.reasoning_text.delta","delta":"原"}`)
	equal(t, len(first), 2)
	equal(t, decode(t, first[0].Data)["content_block"], object{"type": "thinking", "thinking": "", "signature": ""})
	equal(t, decode(t, first[1].Data)["delta"], object{"type": "thinking_delta", "thinking": "原"})
	suffix := push(t, s, `{"type":"response.content_part.done","part":{"type":"reasoning_text","text":"原文"}}`)
	equal(t, len(suffix), 1)
	equal(t, decode(t, suffix[0].Data)["delta"], object{"type": "thinking_delta", "thinking": "文"})
	const item = `{"type":"reasoning","summary":[{"type":"summary_text","text":"abstract"}],"encrypted_content":"cipher","content":[{"type":"reasoning_text","text":"原文"}]}`
	equal(t, len(push(t, s, `{"type":"response.output_item.done","item":`+item+`}`)), 0)
	end := push(t, s, `{"type":"response.completed","response":{"output":[`+item+`,{"type":"function_call","id":"fc","call_id":"c","name":"f","arguments":"{}"}]}}`)
	equal(t, len(end), 6)
	equal(t, end[0].Name, "content_block_stop")
	equal(t, obj(decode(t, end[1].Data)["content_block"])["id"], "c")
	equal(t, obj(decode(t, end[4].Data)["delta"])["stop_reason"], "tool_use")
	equal(t, end[5].Name, "message_stop")
	equal(t, s.Replayable(), false)
}

func TestMessagesThinkingToResponses(t *testing.T) {
	s := NewStream(Options{Source: responses, Target: messages})
	push(t, s, `{"type":"message_start","message":{"id":"m","usage":{"input_tokens":3,"cache_read_input_tokens":2}}}`)
	equal(t, len(push(t, s, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","signature":"opaque"}}`)), 0)
	equal(t, len(push(t, s, `{"type":"content_block_stop","index":0}`)), 0)
	push(t, s, `{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":"","signature":""}}`)
	part := push(t, s, `{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"why"}}`)
	equal(t, len(part), 1)
	equal(t, part[0].Name, "response.reasoning_text.delta")
	equal(t, len(push(t, s, `{"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"opaque"}}`)), 0)
	stop := push(t, s, `{"type":"content_block_stop","index":1}`)
	equal(t, stop[0].Name, "response.reasoning_text.done")
	equal(t, decode(t, stop[0].Data)["text"], "why")
	push(t, s, `{"type":"message_delta","usage":{"output_tokens":6,"output_tokens_details":{"thinking_tokens":4,"safety_tokens":0}}}`)
	push(t, s, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":7,"output_tokens_details":{"safety_tokens":1}}}`)
	end := push(t, s, `{"type":"message_stop"}`)
	equal(t, len(end), 1)
	equal(t, end[0].Name, "response.incomplete")
	r := obj(decode(t, end[0].Data)["response"])
	equal(t, obj(r["incomplete_details"])["reason"], "max_output_tokens")
	equal(t, obj(list(r["output"])[0])["content"], []any{object{"type": "reasoning_text", "text": "why"}})
	equal(t, r["usage"], decode(t, []byte(`{"input_tokens":5,"input_tokens_details":{"cached_tokens":2},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":4,"safety_tokens":1},"total_tokens":12}`)))
}

func TestGeminiAlternatingTextToMessages(t *testing.T) {
	out, err := ConvertResponse(Options{Source: messages, Target: gemini}, []byte(`{"candidates":[{"content":{"parts":[{"text":"A"},{"thought":true,"text":"pl"},{"thought":true,"text":"an"},{"text":"B"}]},"finishReason":"STOP"}]}`))
	check(t, err)
	equal(t, decode(t, out)["content"], []any{
		object{"type": "text", "text": "A"},
		object{"type": "thinking", "thinking": "plan", "signature": ""},
		object{"type": "text", "text": "B"},
	})
}

func TestGeminiAlternatingTextToMessagesStream(t *testing.T) {
	s := NewStream(Options{Source: messages, Target: gemini})
	first := push(t, s, `{"candidates":[{"content":{"parts":[{"text":"A"}]}}]}`)
	equal(t, decode(t, first[2].Data)["delta"], object{"type": "text_delta", "text": "A"})
	thought := push(t, s, `{"candidates":[{"content":{"parts":[{"thought":true,"text":"plan"}]}}]}`)
	equal(t, decode(t, thought[2].Data)["delta"], object{"type": "thinking_delta", "thinking": "plan"})
	last := push(t, s, `{"candidates":[{"content":{"parts":[{"text":"B"},{"functionCall":{"id":"c","name":"find","args":{}}}]},"finishReason":"STOP"}]}`)
	equal(t, decode(t, last[2].Data)["delta"], object{"type": "text_delta", "text": "B"})
	end, err := s.Finish()
	check(t, err)
	equal(t, len(end), 5)
	equal(t, decode(t, end[0].Data)["content_block"], object{"type": "tool_use", "id": "c", "name": "find", "input": object{}})
	equal(t, obj(decode(t, end[3].Data)["delta"])["stop_reason"], "tool_use")
	equal(t, end[4].Name, "message_stop")
}

func TestResponsesThinkingToGemini(t *testing.T) {
	s := NewStream(Options{Source: gemini, Target: responses})
	push(t, s, `{"type":"response.reasoning_text.delta","delta":"why"}`)
	end := push(t, s, `{"type":"response.completed","response":{"output":[{"type":"reasoning","content":[{"type":"reasoning_text","text":"why"}]}]}}`)
	equal(t, len(end), 1)
	equal(t, googleParts(t, end[0].Data), []any{object{"thought": true, "text": "why"}})
	equal(t, s.Replayable(), false)
}

func TestMessagesFailureToResponses(t *testing.T) {
	s := NewStream(Options{Source: responses, Target: messages})
	push(t, s, `{"type":"message_start","message":{"id":"m","usage":{"input_tokens":3,"output_tokens":1}}}`)
	end := push(t, s, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
	equal(t, len(end), 1)
	equal(t, end[0].Name, "response.failed")
	r := obj(decode(t, end[0].Data)["response"])
	equal(t, r["status"], "failed")
	equal(t, obj(r["error"])["message"], "busy")
	equal(t, obj(r["usage"])["total_tokens"], json.Number("4"))
	tail, err := s.Finish()
	check(t, err)
	equal(t, len(tail), 0)
}
