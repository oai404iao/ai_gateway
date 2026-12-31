package urp

import (
	"encoding/json"
	"fmt"
	"strings"
)

func (s *Stream) emit(name string, m object) {
	if name != "" {
		m["type"] = name
	}
	if s.Source == responses {
		m["sequence_number"] = s.seq
		s.seq++
	}
	data, _ := json.Marshal(m)
	s.events = append(s.events, Event{Name: name, Data: data})
}

func (s *Stream) begin() {
	switch s.Source {
	case chat:
		s.chunk(object{"role": "assistant"}, nil)
	case responses:
		s.emit("response.created", object{"response": s.response(false)})
		s.emit("response.in_progress", object{"response": s.response(false)})
	case messages:
		s.emit("message_start", object{"message": s.message(false)})
	}
}

func (s *Stream) open(b *block) {
	switch s.Source {
	case chat:
		if b.kind == "call" {
			c := chatCall(b.callID, b.name, "")
			c["index"] = b.tool
			s.chunk(object{"tool_calls": []object{c}}, nil)
		}
	case responses:
		s.emit("response.output_item.added", object{"output_index": b.index, "item": s.item(b, false)})
		if b.kind != "call" {
			s.emit("response.content_part.added", object{"item_id": s.itemID(b), "output_index": b.index, "content_index": 0, "part": b.part(false)})
		}
	case messages:
		if b.kind != "call" {
			s.emit("content_block_start", object{"index": b.index, "content_block": object{"type": "text", "text": ""}})
		}
	}
}

func (s *Stream) delta(b *block, v string) {
	switch s.Source {
	case chat:
		switch b.kind {
		case "text":
			s.chunk(object{"content": v}, nil)
		case "refusal":
			s.chunk(object{"refusal": v}, nil)
		case "call":
			s.chunk(object{"tool_calls": []object{{"index": b.tool, "function": object{"arguments": v}}}}, nil)
		}
	case responses:
		m := object{"item_id": s.itemID(b), "output_index": b.index, "delta": v}
		if b.kind != "call" {
			m["content_index"] = 0
		}
		s.emit(b.event()+".delta", m)
	case messages:
		if b.kind != "call" {
			s.emit("content_block_delta", object{"index": b.index, "delta": object{"type": "text_delta", "text": v}})
		}
	case gemini:
		if b.kind == "text" {
			if len(s.geminiPending) > 0 {
				s.flushGemini("")
			}
			s.geminiPending = []object{{"text": v}}
		}
	}
}

func (s *Stream) endBlock(b *block) {
	switch s.Source {
	case gemini:
		if b.kind == "call" {
			s.geminiPending = append(s.geminiPending, b.googlePart())
		}
	case responses:
		m := object{"item_id": s.itemID(b), "output_index": b.index}
		if b.kind == "call" {
			m["arguments"] = b.content.String()
			m["name"] = b.name
		} else {
			m["content_index"] = 0
			m[b.kind] = b.content.String()
		}
		s.emit(b.event()+".done", m)
		if b.kind != "call" {
			s.emit("response.content_part.done", object{"item_id": s.itemID(b), "output_index": b.index, "content_index": 0, "part": b.part(true)})
		}
		s.emit("response.output_item.done", object{"output_index": b.index, "item": s.item(b, true)})
	case messages:
		// Messages blocks are sequential, even when upstream tool arguments interleave.
		if b.kind == "call" {
			s.emit("content_block_start", object{"index": b.index, "content_block": object{"type": "tool_use", "id": b.callID, "name": b.name, "input": object{}}})
			s.emit("content_block_delta", object{"index": b.index, "delta": object{"type": "input_json_delta", "partial_json": b.content.String()}})
		}
		s.emit("content_block_stop", object{"index": b.index})
	}
}

func (s *Stream) end() {
	switch s.Source {
	case chat:
		s.chunk(object{}, s.chatStop())
		if s.IncludeUsage && s.usage.seen {
			m := s.chatBase()
			m["choices"] = []object{}
			m["usage"] = s.usage.output(chat)
			s.emit("", m)
		}
		s.events = append(s.events, Event{Data: []byte("[DONE]")})
	case responses:
		r := s.response(true)
		s.emit("response."+str(r["status"]), object{"response": r})
	case messages:
		s.emit("message_delta", object{"delta": object{"stop_reason": s.anthropicStop(), "stop_sequence": nil}, "usage": s.usage.output(messages)})
		s.emit("message_stop", object{})
	case gemini:
		s.flushGemini(s.googleStop())
	}
}

func (s *Stream) chatBase() object {
	return object{"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.Model}
}

func (s *Stream) chunk(delta object, finish any) {
	m := s.chatBase()
	m["choices"] = []object{{"index": 0, "delta": delta, "finish_reason": finish}}
	if s.IncludeUsage {
		m["usage"] = nil
	}
	s.emit("", m)
}

func (s *Stream) chatStop() string {
	if s.finish == "stop" && s.calls > 0 {
		return "tool_calls"
	}
	return s.finish
}

func (s *Stream) anthropicStop() string {
	switch s.chatStop() {
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	case "content_filter":
		return "refusal"
	}
	return "end_turn"
}

func (s *Stream) googleStop() string {
	switch s.finish {
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	}
	return "STOP"
}

func (b *block) googlePart() object {
	if b.kind == "call" {
		return geminiCall(b.callID, b.name, json.RawMessage(b.content.String()))
	}
	return object{"text": b.content.String()}
}

// Google Chat saves each chunk as one model turn and drops the history if any
// chunk lacks content. Keep the last delta and parallel calls with the finish.
func (s *Stream) flushGemini(reason string) {
	s.emit("", s.google(s.geminiPending, reason))
	s.geminiPending = nil
}

func (s *Stream) google(parts []object, reason string) object {
	c := object{"index": 0}
	m := object{"responseId": s.id, "modelVersion": s.Model, "candidates": []object{c}}
	if len(parts) > 0 {
		c["content"] = object{"role": "model", "parts": parts}
	}
	if reason != "" {
		c["finishReason"] = reason
		if s.usage.seen {
			m["usageMetadata"] = s.usage.output(gemini)
		}
	}
	return m
}

func (s *Stream) message(done bool) object {
	parts := []object{}
	m := object{"type": "message", "id": s.id, "role": "assistant", "model": s.Model, "usage": s.usage.output(messages), "stop_reason": nil, "stop_sequence": nil}
	if done {
		m["stop_reason"] = s.anthropicStop()
		for _, b := range s.blocks {
			if b.kind == "call" {
				parts = append(parts, object{"type": "tool_use", "id": b.callID, "name": b.name, "input": json.RawMessage(b.content.String())})
			} else {
				parts = append(parts, object{"type": "text", "text": b.content.String()})
			}
		}
	}
	m["content"] = parts
	return m
}

func (b *block) event() string {
	switch b.kind {
	case "call":
		return "response.function_call_arguments"
	case "refusal":
		return "response.refusal"
	}
	return "response.output_text"
}

func (b *block) part(done bool) object {
	v := ""
	if done {
		v = b.content.String()
	}
	if b.kind == "refusal" {
		return object{"type": "refusal", "refusal": v}
	}
	return object{"type": "output_text", "text": v, "annotations": []any{}}
}

func (s *Stream) itemID(b *block) string {
	prefix := "msg"
	if b.kind == "call" {
		prefix = "fc"
	}
	return fmt.Sprintf("%s_%s_%d", prefix, s.id, b.index)
}

func (s *Stream) item(b *block, done bool) object {
	m := object{"id": s.itemID(b), "status": "in_progress"}
	if done {
		m["status"] = "completed"
		if s.finish == "length" || s.finish == "content_filter" {
			m["status"] = "incomplete"
		}
	}
	if b.kind == "call" {
		m["type"] = "function_call"
		m["call_id"] = b.callID
		m["name"] = b.name
		m["arguments"] = ""
		if done {
			m["arguments"] = b.content.String()
		}
	} else {
		m["type"] = "message"
		m["role"] = "assistant"
		m["content"] = []object{}
		if done {
			m["content"] = []object{b.part(true)}
		}
	}
	return m
}

func (s *Stream) response(done bool) object {
	m := object{"id": s.id, "object": "response", "created_at": s.created, "status": "in_progress", "error": nil, "incomplete_details": nil, "model": s.Model, "usage": nil}
	items := []object{}
	if done {
		m["status"] = "completed"
		if s.finish != "stop" {
			m["status"] = "incomplete"
			why := s.finish
			if why == "length" {
				why = "max_output_tokens"
			}
			m["incomplete_details"] = object{"reason": why}
		}
		for _, b := range s.blocks {
			items = append(items, s.item(b, true))
		}
		if s.usage.seen {
			m["usage"] = s.usage.output(responses)
		}
	}
	m["output"] = items
	return m
}

func (s *Stream) result() object {
	switch s.Source {
	case messages:
		return s.message(true)
	case responses:
		return s.response(true)
	case gemini:
		var parts []object
		for _, b := range s.blocks {
			parts = append(parts, b.googlePart())
		}
		return s.google(parts, s.googleStop())
	}
	var text, refusal strings.Builder
	var calls []object
	for _, b := range s.blocks {
		switch b.kind {
		case "call":
			calls = append(calls, chatCall(b.callID, b.name, b.content.String()))
		case "refusal":
			refusal.WriteString(b.content.String())
		default:
			text.WriteString(b.content.String())
		}
	}
	a := object{"role": "assistant", "content": text.String()}
	if refusal.Len() > 0 {
		a["refusal"] = refusal.String()
	}
	if len(calls) > 0 {
		a["tool_calls"] = calls
		if text.Len() == 0 {
			a["content"] = nil
		}
	}
	m := s.chatBase()
	m["object"] = "chat.completion"
	m["choices"] = []object{{"index": 0, "message": a, "finish_reason": s.chatStop()}}
	if s.usage.seen {
		m["usage"] = s.usage.output(chat)
	}
	return m
}
