package continuation

func (r *Recorder) consumeGemini(data []byte) bool {
	c := &r.converted
	m := decode(data)
	candidates, _ := m["candidates"].([]any)
	if c.finish != "" || text(m, "responseId") != r.raw.id || len(candidates) != 1 || !only(m, "responseId", "modelVersion", "candidates", "usageMetadata") {
		return false
	}
	candidate, _ := candidates[0].(object)
	if index(candidate, "index") != 0 || !only(candidate, "index", "content", "finishReason") {
		return false
	}
	if reason, ok := candidate["finishReason"]; ok {
		if reason != "STOP" {
			return false
		}
		c.finish = "STOP"
	}
	if _, ok := candidate["content"]; !ok {
		return c.finish != ""
	}
	content, _ := candidate["content"].(object)
	parts, _ := content["parts"].([]any)
	if content["role"] != "model" || len(parts) == 0 || !only(content, "role", "parts") {
		return false
	}
	for _, v := range parts {
		part, _ := v.(object)
		if s, ok := part["text"].(string); ok {
			if !only(part, "text") || len(c.calls) != 0 || !c.text.append(s) {
				return false
			}
			continue
		}
		fn, _ := part["functionCall"].(object)
		if !only(part, "functionCall") || !only(fn, "id", "name", "args") || !r.reserve(512) {
			return false
		}
		args, _ := fn["args"].(object)
		encoded, ok := objectArguments(args)
		call := &toolDelta{}
		if !ok || !bind(&call.id, fn["id"]) || !bind(&call.name, fn["name"]) || !call.args.append(encoded) {
			return false
		}
		if c.calls == nil {
			c.calls = map[int]*toolDelta{}
		}
		c.calls[len(c.calls)] = call
	}
	return true
}
