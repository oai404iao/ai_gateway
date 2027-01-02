package continuation

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"slices"
)

type toolEcho struct{ id, name, args Digest }

type convertedStream struct {
	expectedText  Digest
	expectedCalls []toolEcho
	text          fragment
	calls         []toolDelta
	finish        string
	ended         bool
}

type toolDelta struct {
	id, name Digest
	args     fragment
}

func (r *Recorder) startCall(id, name any) *fragment {
	var call toolDelta
	if id == nil || name == nil || !r.reserve(512) || !bind(&call.id, id) || !bind(&call.name, name) {
		return nil
	}
	c := &r.converted
	c.calls = append(c.calls, call)
	return &c.calls[len(c.calls)-1].args
}

func only(m object, keys ...string) bool {
	for k := range m {
		if !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}

func objectArguments(args object) (string, bool) {
	if args == nil {
		return "", false
	}
	b, err := json.Marshal(args)
	return string(b), err == nil
}

type convertedItem struct{ exact, replay, delivered Digest }

func (r *Recorder) projectItem(i int, item object) *convertedItem {
	r.proof.replayMetadata(item)
	var projected object
	var delivered string
	switch item["type"] {
	case "message":
		omitNull(item, "phase")
		if i != 0 || !only(item, "type", "id", "role", "status", "content") {
			return nil
		}
		parts, _ := item["content"].([]any)
		if len(parts) != 1 {
			return nil
		}
		part, _ := parts[0].(object)
		delivered = text(part, "text")
		omitNull(part, "parsed")
		omitEmptyLists(part, "annotations", "logprobs")
		if delivered == "" || part["type"] != "output_text" || !only(part, "type", "text") {
			return nil
		}
		projected = object{"type": "message", "role": "assistant", "content": parts}
	case "function_call":
		omitNull(item, "namespace", "parsed_arguments", "encrypted_function_args")
		if !only(item, "type", "id", "status", "name", "call_id", "arguments") {
			return nil
		}
		arg := text(item, "arguments")
		delivered = arg
		if r.proof.Profile == Gemini || r.proof.Profile == Messages {
			var ok bool
			arg, ok = objectArguments(decode([]byte(arg)))
			if !ok {
				return nil
			}
			// Messages delivers raw partial_json but replays an input object.
			if r.proof.Profile == Gemini {
				delivered = arg
			}
		}
		projected = object{"type": "function_call", "name": item["name"], "call_id": item["call_id"], "arguments": arg}
	default:
		return nil
	}
	p := &convertedItem{exact: strict(projected), delivered: sha256.Sum256([]byte(delivered))}
	if r.proof.Profile == ReplayChat {
		p.replay = r.proof.replayItem(projected)
	}
	return p
}

func (r *Recorder) projectConverted() Reason {
	d, replay := initial, initial
	for i := range len(r.raw.items) {
		o := r.raw.items[i]
		p := o.converted
		if p == nil {
			return "projection_unsupported"
		}
		if o.kind == "message" {
			r.converted.expectedText = p.delivered
		} else {
			r.converted.expectedCalls = append(r.converted.expectedCalls, toolEcho{o.call, o.name, p.delivered})
		}
		d = d.add(p.exact)
		if r.proof.Profile == ReplayChat {
			replay = replay.add(p.replay)
		}
	}
	r.proof.OutAlt = d
	if r.proof.Profile == ReplayChat {
		r.proof.OutReplay = replay
	}
	return ""
}

func (r *Recorder) consumeChat(data []byte) bool {
	c := &r.converted
	if c.ended {
		return false
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		c.ended = true
		return c.finish != ""
	}
	m := decode(data)
	choices, ok := m["choices"].([]any)
	if !ok || m["error"] != nil || m["id"] != nil && text(m, "id") != r.raw.id {
		return false
	}
	if len(choices) == 0 {
		return m["usage"] != nil
	}
	choice, _ := choices[0].(object)
	if c.finish != "" || len(choices) != 1 || index(choice, "index") != 0 {
		return false
	}
	delta, _ := choice["delta"].(object)
	if !only(delta, "role", "content", "tool_calls", "refusal") || delta["refusal"] != nil || delta["role"] != nil && delta["role"] != "assistant" {
		return false
	}
	if delta["content"] != nil {
		s, ok := delta["content"].(string)
		if !ok || s != "" && (len(c.calls) > 0 || !c.text.append(s)) {
			return false
		}
	}
	calls, ok := delta["tool_calls"].([]any)
	if !ok && delta["tool_calls"] != nil {
		return false
	}
	for _, v := range calls {
		call, _ := v.(object)
		fn, _ := call["function"].(object)
		idx := index(call, "index")
		if idx < 0 || idx > len(c.calls) || !only(call, "index", "type", "id", "function") || !only(fn, "name", "arguments") {
			return false
		}
		if idx == len(c.calls) {
			if call["type"] != "function" || r.startCall(call["id"], fn["name"]) == nil {
				return false
			}
		} else if call["id"] != nil || fn["name"] != nil || call["type"] != nil && call["type"] != "function" {
			return false
		}
		if fn["arguments"] != nil {
			s, ok := fn["arguments"].(string)
			if !ok || !c.calls[idx].args.append(s) {
				return false
			}
		}
	}
	c.finish = text(choice, "finish_reason")
	return true
}

func (c *convertedStream) matches(profile Profile) bool {
	var actual Digest
	if c.text.delta != nil {
		actual = Digest(c.text.delta.Sum(nil))
	}
	if c.expectedText != actual || len(c.calls) != len(c.expectedCalls) {
		return false
	}
	for idx, want := range c.expectedCalls {
		call := &c.calls[idx]
		if call.args.delta == nil || call.id != want.id || call.name != want.name || Digest(call.args.delta.Sum(nil)) != want.args {
			return false
		}
	}
	if profile == Gemini {
		return c.finish == "STOP"
	}
	if profile == Messages {
		return c.ended && (len(c.calls) > 0 && c.finish == "tool_use" || len(c.calls) == 0 && c.finish == "end_turn")
	}
	return len(c.calls) > 0 && c.finish == "tool_calls" || len(c.calls) == 0 && c.finish == "stop"
}
