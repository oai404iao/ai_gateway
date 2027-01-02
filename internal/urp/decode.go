package urp

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/google/uuid"
)

func (s *Stream) readTitle(m object) {
	if title, ok := m["title"].(string); ok {
		s.title = &title
	}
}

func (s *Stream) responsesEvent(kind string, a object) error {
	r := obj(a["response"])
	k := slot{number(a["output_index"]), number(a["content_index"])}
	switch kind {
	case "response.created", "response.in_progress", "response.queued":
		s.start(r)
	case "response.output_item.added", "response.output_item.done":
		return s.responseItem(k.item, obj(a["item"]))
	case "response.content_part.added", "response.content_part.done":
		return s.responsePart(k, obj(a["part"]))
	case "response.reasoning_text.delta":
		return s.reasoning(k, a["delta"], false)
	case "response.reasoning_text.done":
		return s.reasoning(k, a["text"], true)
	case "response.output_text.delta", "response.refusal.delta", "response.function_call_arguments.delta":
		typ := "text"
		if kind == "response.refusal.delta" {
			typ = "refusal"
		} else if kind == "response.function_call_arguments.delta" {
			typ = "call"
		}
		delta, ok := a["delta"].(string)
		if !ok {
			return unsupported("/delta")
		}
		return s.add(k, typ, str(a["call_id"]), str(a["name"]), delta, false)
	case "response.output_text.done":
		return s.add(k, "text", "", "", str(a["text"]), true)
	case "response.refusal.done":
		return s.add(k, "refusal", "", "", str(a["refusal"]), true)
	case "response.function_call_arguments.done":
		return s.add(k, "call", str(a["call_id"]), str(a["name"]), str(a["arguments"]), true)
	case "response.failed", "response.cancelled", "response.canceled":
		if r["error"] == nil {
			r = object{"code": kind, "message": kind, "usage": r["usage"]}
		}
		s.fail(r)
	case "response.completed", "response.incomplete":
		if r == nil {
			return io.ErrUnexpectedEOF
		}
		if r["error"] != nil || r["status"] == "failed" || r["status"] == "cancelled" || r["status"] == "canceled" {
			s.fail(r)
			return nil
		}
		if r["status"] != nil && r["status"] != "completed" && r["status"] != "incomplete" {
			return unsupported("/response/status")
		}
		if (s.snapshot || r["output"] != nil) && list(r["output"]) == nil {
			return unsupported("/response/output")
		}
		// Codex can omit the terminal snapshot. The continuation recorder
		// independently requires completed items and verifies their delivery.
		if len(list(r["output"])) == 0 && s.Provider != "codex" {
			s.unsafe = true
		}
		s.start(r)
		s.readTitle(r)
		s.readUsage(obj(r["usage"]))
		for i, v := range list(r["output"]) {
			if err := s.responseItem(i, obj(v)); err != nil {
				return err
			}
		}
		if kind == "response.incomplete" || r["status"] == "incomplete" {
			reason := str(obj(r["incomplete_details"])["reason"])
			if reason != "content_filter" && reason != "max_output_tokens" {
				s.fail(object{"code": "incomplete", "message": cmp.Or(reason, "response incomplete"), "usage": r["usage"]})
				return nil
			}
			if err := s.stop(reason); err != nil {
				return err
			}
		} else {
			s.finish = "stop"
		}
		_, err := s.complete()
		return err
	default:
		if strings.HasPrefix(kind, "response.reasoning") || kind == "response.output_text.annotation.added" {
			s.unsafe = true
			return nil
		}
		return unsupported("/type/" + kind)
	}
	return nil
}

func (s *Stream) responseItem(i int, a object) error {
	if a["phase"] != nil || a["encrypted_content"] != nil || a["namespace"] != nil {
		s.unsafe = true
	}
	switch a["type"] {
	case "message":
		if a["role"] != nil && a["role"] != "assistant" {
			return unsupported("/output/role")
		}
		if list(a["content"]) == nil && a["content"] != nil {
			return unsupported(index("/output", i) + "/content")
		}
		for j, v := range list(a["content"]) {
			if err := s.responsePart(slot{i, j}, obj(v)); err != nil {
				return err
			}
		}
	case "function_call":
		if a["namespace"] != nil && a["namespace"] != "" {
			return unsupported(index("/output", i) + "/namespace")
		}
		return s.add(slot{i, 0}, "call", str(a["call_id"]), str(a["name"]), str(a["arguments"]), true)
	case "reasoning":
		s.unsafe = true
		for j, v := range list(a["content"]) {
			p := obj(v)
			if p["type"] != "reasoning_text" {
				continue
			}
			if err := s.reasoning(slot{i, j}, p["text"], true); err != nil {
				return err
			}
		}
	default:
		return unsupported(index("/output", i) + "/type")
	}
	return nil
}

func (s *Stream) responsePart(k slot, a object) error {
	if len(list(a["annotations"])) != 0 {
		s.unsafe = true
	}
	switch a["type"] {
	case "reasoning_text":
		return s.reasoning(k, a["text"], true)
	case "output_text":
		v, ok := a["text"].(string)
		if !ok {
			return unsupported("/content/text")
		}
		return s.add(k, "text", "", "", v, true)
	case "refusal":
		return s.add(k, "refusal", "", "", str(a["refusal"]), true)
	default:
		return unsupported("/content/type")
	}
}

func (s *Stream) reasoning(k slot, value any, full bool) error {
	s.unsafe = true
	if value == nil {
		return nil
	}
	text, ok := value.(string)
	if !ok {
		return unsupported("/reasoning/text")
	}
	return s.add(k, "reasoning", "", "", text, full)
}

func (s *Stream) chatEvent(a object) error {
	s.readUsage(obj(a["usage"]))
	s.start(a)
	choices := list(a["choices"])
	if len(choices) == 0 && a["usage"] != nil {
		return nil
	}
	if len(choices) != 1 || number(obj(choices[0])["index"]) != 0 {
		return unsupported("/choices")
	}
	c := obj(choices[0])
	if c["server_tool_event"] != nil {
		return unsupported("/choices/0/server_tool_event")
	}
	d := obj(c["delta"])
	if s.snapshot {
		d = obj(c["message"])
		if d == nil {
			return unsupported("/choices/0/message")
		}
	}
	if d != nil {
		if err := fields(d, "/choices/0/delta", "role", "content", "tool_calls", "refusal", "annotations", "reasoning_content", "title"); err != nil {
			return err
		}
		s.readTitle(d)
		if len(list(d["annotations"])) > 0 {
			s.unsafe = true
		}
		for i, part := range []struct{ key, kind string }{{"reasoning_content", "reasoning"}, {"content", "text"}, {"refusal", "refusal"}} {
			if d[part.key] == nil {
				continue
			}
			v, ok := d[part.key].(string)
			if !ok {
				return unsupported("/choices/0/" + part.key)
			}
			if v == "" && !(part.kind == "reasoning" && s.snapshot) {
				continue
			}
			if err := s.add(slot{-1, i}, part.kind, "", "", v, false); err != nil {
				return err
			}
		}
		for i, raw := range list(d["tool_calls"]) {
			t := obj(raw)
			if t["type"] != nil && t["type"] != "function" {
				return unsupported("/tool_calls/type")
			}
			f := obj(t["function"])
			if !s.snapshot {
				i = number(t["index"])
			}
			if i < 0 {
				return unsupported("/tool_calls/index")
			}
			if err := s.add(slot{i, 0}, "call", str(t["id"]), str(f["name"]), str(f["arguments"]), false); err != nil {
				return err
			}
		}
	}
	if c["finish_reason"] != nil {
		return s.stop(str(c["finish_reason"]))
	}
	return nil
}

func (s *Stream) messagesEvent(kind string, a object) error {
	i := number(a["index"])
	k := slot{i, 0}
	switch kind {
	case "message_start":
		m := obj(a["message"])
		s.readUsage(obj(m["usage"]))
		s.start(m)
	case "content_block_start":
		return s.anthropicBlock(i, obj(a["content_block"]))
	case "content_block_delta":
		d := obj(a["delta"])
		switch d["type"] {
		case "text_delta":
			return s.add(k, "text", "", "", str(d["text"]), false)
		case "input_json_delta":
			return s.add(k, "call", "", "", str(d["partial_json"]), false)
		case "thinking_delta":
			return s.reasoning(k, d["thinking"], false)
		case "signature_delta":
			s.unsafe = true
		default:
			return unsupported("/delta/type")
		}
	case "content_block_stop":
		b := s.bySlot[k]
		if b != nil && b.kind == "call" && b.sent == 0 {
			if err := s.add(k, "call", "", "", "{}", true); err != nil {
				return err
			}
		}
		return s.closeBlock(b)
	case "message_delta":
		s.readUsage(obj(a["usage"]))
		d := obj(a["delta"])
		s.readTitle(d)
		if str(d["stop_reason"]) != "" {
			return s.messageStop(d)
		}
	case "message_stop":
		_, err := s.complete()
		return err
	default:
		return unsupported("/type/" + kind)
	}
	return nil
}

func (s *Stream) messageStop(m object) error {
	reason := str(m["stop_reason"])
	if err := s.stop(reason); err != nil {
		return err
	}
	s.refusalEOF = reason == "refusal"
	explanation := str(obj(m["stop_details"])["explanation"])
	if s.refusalEOF && s.Source != gemini && explanation != "" {
		return s.add(slot{-1, 0}, "refusal", "", "", explanation, true)
	}
	return nil
}

func (s *Stream) anthropicBlock(i int, b object) error {
	k := slot{i, 0}
	switch b["type"] {
	case "text":
		return s.add(k, "text", "", "", str(b["text"]), true)
	case "tool_use":
		args := ""
		if s.snapshot || len(obj(b["input"])) > 0 {
			v, err := json.Marshal(b["input"])
			if err != nil {
				return err
			}
			args = string(v)
		}
		return s.add(k, "call", str(b["id"]), str(b["name"]), args, true)
	case "thinking":
		return s.reasoning(k, b["thinking"], true)
	case "redacted_thinking":
		s.unsafe = true
		return nil
	default:
		return unsupported(index("/content", i) + "/type")
	}
}

// Gemini gives no part indices across frames. Only adjacent text of the same kind continues a block.
func (s *Stream) geminiSlot(kind string) slot {
	i := len(s.blocks)
	if kind != "call" && i > 0 && s.blocks[i-1].kind == kind {
		i--
	}
	return slot{i, 0}
}

func (s *Stream) geminiEvent(a object) error {
	usage := obj(a["usageMetadata"])
	if usage == nil {
		usage = obj(a["usage_metadata"])
	}
	s.readUsage(usage)
	s.start(a)
	cs := list(a["candidates"])
	if len(cs) == 0 {
		if reason := cmp.Or(str(obj(a["promptFeedback"])["blockReason"]), str(obj(a["prompt_feedback"])["block_reason"])); reason != "" {
			s.fail(object{"message": reason, "code": "content_filter", "usage": usage})
			return nil
		}
		if usage != nil {
			return nil
		}
		return errors.New("missing Gemini candidate")
	}
	if len(cs) != 1 || number(obj(cs[0])["index"]) != 0 {
		return unsupported("/candidates")
	}
	c := obj(cs[0])
	for i, part := range list(obj(c["content"])["parts"]) {
		p := obj(part)
		_, call := p[geminiKey(p, "functionCall", "function_call")]
		if key := geminiKey(p, "thoughtSignature", "thought_signature"); p[key] != nil {
			s.geminiSignature = index("/candidates/0/content/parts", i) + "/" + key
		}
		if s.geminiSignature != "" && (call || s.calls > 0) {
			return unsupported(s.geminiSignature)
		}
		if call {
			n, err := geminiFunction(p, index("/candidates/0/content/parts", i), "assistant")
			if err != nil {
				return err
			}
			if n.callID == "" {
				n.callID = "call_" + uuid.NewString()
			}
			if err := s.add(s.geminiSlot("call"), "call", n.callID, n.name, n.value, true); err != nil {
				return err
			}
			continue
		}
		if p["thought"] == true {
			if err := s.reasoning(s.geminiSlot("reasoning"), p["text"], false); err != nil {
				return err
			}
			continue
		}
		text, ok := p["text"].(string)
		if !ok {
			return unsupported("/candidates/0/content/parts")
		}
		if s.calls > 0 && s.Source == chat && text != "" {
			return unsupported(index("/candidates/0/content/parts", i))
		}
		if err := s.add(s.geminiSlot("text"), "text", "", "", text, false); err != nil {
			return err
		}
	}
	if reason := cmp.Or(str(c["finishReason"]), str(c["finish_reason"])); reason != "" {
		return s.stop(reason)
	}
	return nil
}
