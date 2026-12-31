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
	calls         map[int]*toolDelta
	finish        string
	ended         bool
}

type toolDelta struct {
	id, name Digest
	args     fragment
}

func only(m object, keys ...string) bool {
	for k := range m {
		if !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}

// Match URP's re-encoding of object-valued arguments without rounding numbers.
func objectArguments(args object) (string, bool) {
	if args == nil {
		return "", false
	}
	b, err := json.Marshal(args)
	return string(b), err == nil
}

// Prove one assistant text followed by ordered function calls. Derive
// the exact Responses input URP will encode, not just a hash of visible text.
func (r *Recorder) projectConverted(list []any) Reason {
	d := initial
	for i, v := range list {
		item := v.(object)
		switch item["type"] {
		case "message":
			if i != 0 || !only(item, "type", "id", "role", "status", "content") {
				return unproven
			}
			parts, _ := item["content"].([]any)
			if len(parts) != 1 {
				return unproven
			}
			part, _ := parts[0].(object)
			s := text(part, "text")
			if s == "" || part["type"] != "output_text" || !only(part, "type", "text", "annotations", "logprobs") {
				return unproven
			}
			for _, k := range []string{"annotations", "logprobs"} {
				if a, ok := part[k].([]any); part[k] != nil && (!ok || len(a) > 0) {
					return unproven
				}
			}
			r.converted.expectedText = sha256.Sum256([]byte(s))
			d = d.add(strict(object{"type": "message", "role": "assistant", "content": []any{object{"type": "output_text", "text": s}}}))
		case "function_call":
			if !only(item, "type", "id", "status", "name", "call_id", "arguments") {
				return unproven
			}
			arg := text(item, "arguments")
			delivered := arg
			if r.proof.Profile == Gemini || r.proof.Profile == Messages {
				var ok bool
				arg, ok = objectArguments(decode([]byte(arg)))
				if !ok {
					return unproven
				}
				// Messages delivers raw partial_json but replays an input object.
				if r.proof.Profile == Gemini {
					delivered = arg
				}
			}
			o := r.raw.items[i]
			r.converted.expectedCalls = append(r.converted.expectedCalls, toolEcho{o.call, o.name, sha256.Sum256([]byte(delivered))})
			d = d.add(strict(object{"type": "function_call", "name": item["name"], "call_id": item["call_id"], "arguments": arg}))
		default:
			return unproven
		}
	}
	r.proof.OutAlt = d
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
		if idx < 0 || !only(call, "index", "type", "id", "function") || !only(fn, "name", "arguments") {
			return false
		}
		t := c.calls[idx]
		if t == nil {
			if idx != len(c.calls) || !r.reserve(512) || call["type"] != "function" || call["id"] == nil || fn["name"] == nil {
				return false
			}
			if c.calls == nil {
				c.calls = map[int]*toolDelta{}
			}
			t = &toolDelta{}
			c.calls[idx] = t
		} else if call["id"] != nil || fn["name"] != nil || call["type"] != nil && call["type"] != "function" {
			return false
		}
		if !bind(&t.id, call["id"]) || !bind(&t.name, fn["name"]) {
			return false
		}
		if fn["arguments"] != nil {
			s, ok := fn["arguments"].(string)
			if !ok || !t.args.append(s) {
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
		call := c.calls[idx]
		if call == nil || call.args.delta == nil || call.id != want.id || call.name != want.name || Digest(call.args.delta.Sum(nil)) != want.args {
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
