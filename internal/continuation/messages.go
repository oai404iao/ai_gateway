package continuation

type messageStream struct {
	started bool
	next    int
	block   *fragment
}

func (r *Recorder) consumeMessages(data []byte) bool {
	s, c := &r.messages, &r.converted
	m := decode(data)
	if !s.started {
		msg, _ := m["message"].(object)
		parts, ok := msg["content"].([]any)
		s.started = m["type"] == "message_start" && only(m, "type", "message") && msg["type"] == "message" &&
			msg["id"] == r.raw.id && msg["role"] == "assistant" && ok && len(parts) == 0 && msg["stop_reason"] == nil && msg["stop_sequence"] == nil &&
			only(msg, "type", "id", "role", "model", "content", "usage", "stop_reason", "stop_sequence")
		return s.started
	}
	if c.finish != "" {
		if c.ended || m["type"] != "message_stop" || !only(m, "type") {
			return false
		}
		c.ended = true
		return true
	}
	delta, _ := m["delta"].(object)
	if m["type"] == "message_delta" {
		c.finish = text(delta, "stop_reason")
		return s.block == nil && c.finish != "" && delta["stop_sequence"] == nil && only(delta, "stop_reason", "stop_sequence") && only(m, "type", "delta", "usage")
	}
	if index(m, "index") != s.next {
		return false
	}
	switch m["type"] {
	case "content_block_start":
		if s.block != nil || !only(m, "type", "index", "content_block") {
			return false
		}
		b, _ := m["content_block"].(object)
		switch b["type"] {
		case "text":
			s.block = &c.text
			v, ok := b["text"].(string)
			return s.next == 0 && ok && only(b, "type", "text") && s.block.append(v)
		case "tool_use":
			input, ok := b["input"].(object)
			if !ok || len(input) != 0 || !only(b, "type", "id", "name", "input") || !r.reserve(512) {
				return false
			}
			if c.calls == nil {
				c.calls = map[int]*toolDelta{}
			}
			call := &toolDelta{}
			c.calls[len(c.calls)] = call
			s.block = &call.args
			return bind(&call.id, b["id"]) && bind(&call.name, b["name"])
		}
	case "content_block_delta":
		if s.block == nil || !only(m, "type", "index", "delta") {
			return false
		}
		kind, field := "input_json_delta", "partial_json"
		if s.block == &c.text {
			kind, field = "text_delta", "text"
		}
		v, ok := delta[field].(string)
		return ok && delta["type"] == kind && only(delta, "type", field) && s.block.append(v)
	case "content_block_stop":
		if s.block == nil || !only(m, "type", "index") {
			return false
		}
		s.block = nil
		s.next++
		return true
	}
	return false
}
