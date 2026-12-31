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
			s.emit("content_block_start", object{"index": b.index, "content_block": b.messageText("", "")})
		}
	}
}

func (s *Stream) delta(b *block, v string) {
	switch s.Source {
	case chat:
		switch b.kind {
		case "reasoning":
			s.chunk(object{"reasoning_content": v}, nil)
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
			s.emit("content_block_delta", object{"index": b.index, "delta": b.messageText(v, "_delta")})
		}
	case gemini:
		if b.kind == "text" || b.kind == "reasoning" {
			if len(s.geminiPending) > 0 {
				s.flushGemini("")
			}
			s.geminiPending = []object{b.googleText(v)}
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
			if b.kind == "refusal" {
				m["refusal"] = b.content.String()
			} else {
				m["text"] = b.content.String()
			}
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

func (s *Stream) putTitle(m object) {
	if s.title != nil {
		m["title"] = *s.title
	}
}

func (s *Stream) end() {
	switch s.Source {
	case chat:
		delta := object{}
		s.putTitle(delta)
		s.chunk(delta, s.chatStop())
		s.events = append(s.events, Event{Data: []byte("[DONE]")})
	case responses:
		r := s.response(true)
		s.emit("response."+str(r["status"]), object{"response": r})
	case messages:
		delta := object{"stop_sequence": nil}
		s.putMessageStop(delta)
		s.emit("message_delta", object{"delta": delta, "usage": s.usageOutput()})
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
	if finish != nil && s.usage != nil {
		m["usage"] = s.usageOutput()
	} else if s.IncludeUsage {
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

func (s *Stream) putMessageStop(m object) {
	s.putTitle(m)
	switch s.chatStop() {
	case "length":
		m["stop_reason"] = "max_tokens"
	case "tool_calls":
		m["stop_reason"] = "tool_use"
	case "content_filter":
		m["stop_reason"] = "refusal"
		details := object{"type": "refusal", "category": nil, "explanation": nil}
		var explanation strings.Builder
		for _, b := range s.refusals {
			explanation.WriteString(b.content.String())
		}
		if explanation.Len() > 0 {
			details["explanation"] = explanation.String()
		}
		m["stop_details"] = details
	default:
		m["stop_reason"] = "end_turn"
	}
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
	return b.googleText(b.content.String())
}

func (b *block) googleText(v string) object {
	p := object{"text": v}
	if b.kind == "reasoning" {
		p["thought"] = true
	}
	return p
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
		if s.usage != nil {
			m["usageMetadata"] = s.usageOutput()
		}
	}
	return m
}

func (b *block) messageText(v, suffix string) object {
	kind := "text"
	if b.kind == "reasoning" {
		if suffix == "" {
			return object{"type": "thinking", "thinking": v, "signature": ""}
		}
		kind = "thinking"
	}
	return object{"type": kind + suffix, kind: v}
}

func (s *Stream) message(done bool) object {
	parts := []object{}
	m := object{"type": "message", "id": s.id, "role": "assistant", "model": s.Model, "usage": s.usageOutput(), "stop_reason": nil, "stop_sequence": nil}
	if done {
		s.putMessageStop(m)
		if s.finish == "content_filter" && len(s.blocks) == 0 {
			parts = append(parts, object{"type": "text", "text": ""})
		}
		for _, b := range s.blocks {
			if b.kind == "call" {
				parts = append(parts, object{"type": "tool_use", "id": b.callID, "name": b.name, "input": json.RawMessage(b.content.String())})
			} else {
				parts = append(parts, b.messageText(b.content.String(), ""))
			}
		}
	}
	m["content"] = parts
	return m
}

func (b *block) event() string {
	switch b.kind {
	case "reasoning":
		return "response.reasoning_text"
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
	if b.kind == "reasoning" {
		return object{"type": "reasoning_text", "text": v}
	}
	return object{"type": "output_text", "text": v, "annotations": []any{}}
}

func (s *Stream) itemID(b *block) string {
	prefix := "msg"
	if b.kind == "call" {
		prefix = "fc"
	} else if b.kind == "reasoning" {
		prefix = "rs"
	}
	return fmt.Sprintf("%s_%s_%d", prefix, s.id, b.index)
}

func (s *Stream) item(b *block, done bool) object {
	m := object{"id": s.itemID(b), "status": "in_progress"}
	if done {
		m["status"] = "completed"
		if s.finish == "length" || s.finish == "content_filter" || s.failure != nil {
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
		if b.kind == "reasoning" {
			m["type"] = "reasoning"
			m["summary"] = []any{}
		} else {
			m["type"] = "message"
			m["role"] = "assistant"
		}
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
		s.putTitle(m)
		m["status"] = "completed"
		if s.failure != nil {
			m["status"] = "failed"
			m["error"] = s.failure["error"]
		} else if s.finish != "stop" {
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
		if s.usage != nil {
			m["usage"] = s.usageOutput()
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
	var text, refusal, reasoning strings.Builder
	hasReasoning := false
	var calls []object
	for _, b := range s.blocks {
		switch b.kind {
		case "call":
			calls = append(calls, chatCall(b.callID, b.name, b.content.String()))
		case "refusal":
			refusal.WriteString(b.content.String())
		case "reasoning":
			hasReasoning = true
			reasoning.WriteString(b.content.String())
		default:
			text.WriteString(b.content.String())
		}
	}
	a := object{"role": "assistant", "content": text.String()}
	s.putTitle(a)
	if hasReasoning {
		a["reasoning_content"] = reasoning.String()
	}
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
	if s.usage != nil {
		m["usage"] = s.usageOutput()
	}
	return m
}
