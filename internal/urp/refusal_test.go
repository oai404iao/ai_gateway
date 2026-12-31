package urp

import (
	"encoding/json"
	"io"
	"testing"
)

func TestChatRefusalToMessages(t *testing.T) {
	o := Options{Source: messages, Target: chat}
	b, err := ConvertResponse(o, []byte(`{"choices":[{"message":{"content":"","refusal":"blocked"},"finish_reason":"content_filter"}]}`))
	check(t, err)
	m := decode(t, b)
	equal(t, m["stop_reason"], "refusal")
	equal(t, m["stop_details"], object{"type": "refusal", "category": nil, "explanation": "blocked"})
	equal(t, m["content"], []any{object{"type": "text", "text": ""}})

	back, err := ConvertResponse(Options{Source: chat, Target: messages}, b)
	check(t, err)
	equal(t, choice(t, back)["finish_reason"], "content_filter")
	equal(t, choice(t, back)["message"], object{"role": "assistant", "content": "", "refusal": "blocked"})

	s := NewStream(o)
	equal(t, len(push(t, s, `{"choices":[{"delta":{"refusal":"blo"}}]}`)), 1)
	equal(t, len(push(t, s, `{"choices":[{"delta":{"refusal":"cked"},"finish_reason":"content_filter"}]}`)), 0)
	end := push(t, s, "[DONE]")
	equal(t, len(end), 2)
	equal(t, decode(t, end[0].Data)["delta"], object{"stop_reason": "refusal", "stop_sequence": nil, "stop_details": m["stop_details"]})
	equal(t, end[1].Name, "message_stop")
}

const refusalDelta = `{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":null,"explanation":null}},"usage":{"output_tokens":3,"output_tokens_details":{"safety_tokens":1}}}`

func TestMessagesRefusalEOF(t *testing.T) {
	s := NewStream(Options{Source: chat, Target: messages})
	push(t, s, `{"type":"message_start","message":{"usage":{"input_tokens":2}}}`)
	push(t, s, `{"type":"content_block_start","content_block":{"type":"text","text":"draft"}}`)
	push(t, s, `{"type":"content_block_stop"}`)
	push(t, s, refusalDelta)
	end, err := s.Finish()
	check(t, err)
	equal(t, len(end), 2)
	equal(t, choice(t, end[0].Data)["finish_reason"], "content_filter")
	usage := obj(decode(t, end[0].Data)["usage"])
	equal(t, obj(usage["completion_tokens_details"])["safety_tokens"], json.Number("1"))
	equal(t, string(end[1].Data), "[DONE]")
}

func TestMessagesRefusalWithStop(t *testing.T) {
	s := NewStream(Options{Source: responses, Target: messages})
	push(t, s, `{"type":"message_start","message":{}}`)
	equal(t, len(push(t, s, refusalDelta)), 0)
	end := push(t, s, `{"type":"message_stop"}`)
	equal(t, len(end), 1)
	equal(t, end[0].Name, "response.incomplete")
	r := obj(decode(t, end[0].Data)["response"])
	equal(t, r["incomplete_details"], object{"reason": "content_filter"})
	tail, err := s.Finish()
	check(t, err)
	equal(t, len(tail), 0)

	body, err := json.Marshal(r)
	check(t, err)
	m, err := ConvertResponse(Options{Source: messages, Target: responses}, body)
	check(t, err)
	equal(t, decode(t, m)["stop_details"], object{"type": "refusal", "category": nil, "explanation": nil})
}

func TestMessagesTruncatedAfterStopReason(t *testing.T) {
	for _, reason := range []string{"end_turn", "max_tokens", "tool_use", "content_filter"} {
		s := NewStream(Options{Source: chat, Target: messages})
		push(t, s, `{"type":"message_delta","delta":{"stop_reason":"`+reason+`"}}`)
		_, err := s.Finish()
		equal(t, err, io.ErrUnexpectedEOF)
	}
}

func TestResponsesRefusalToMessages(t *testing.T) {
	s := NewStream(Options{Source: messages, Target: responses})
	push(t, s, `{"type":"response.created","response":{"id":"r"}}`)
	equal(t, len(push(t, s, `{"type":"response.refusal.delta","delta":"blo"}`)), 0)
	equal(t, len(push(t, s, `{"type":"response.refusal.done","refusal":"blocked"}`)), 0)
	end := push(t, s, `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"refusal","refusal":"blocked"}]}]}}`)
	equal(t, len(end), 2)
	delta := obj(decode(t, end[0].Data)["delta"])
	equal(t, delta["stop_reason"], "refusal")
	equal(t, obj(delta["stop_details"])["explanation"], "blocked")
	equal(t, s.Replayable(), false)
}
