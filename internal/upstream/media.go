package upstream

import "strings"

type mediaSummary struct {
	images           int64
	output, finished bool
}

func generatedPart(key string) bool {
	switch key {
	case "functionCall", "function_call", "functionResponse", "function_response", "executableCode", "executable_code", "codeExecutionResult", "code_execution_result", "toolCall", "tool_call", "toolResponse", "tool_response":
		return true
	}
	return false
}

// Buffered events and the incremental JSON projection use the same rules.
func mediaFrom(m object, key string) mediaSummary {
	if summary, ok := m[key].(mediaSummary); ok {
		return summary
	}
	var summary mediaSummary
	items, _ := m[key].([]any)
	for _, v := range items {
		item, _ := v.(object)
		summary.add(key, item)
	}
	return summary
}

func (s *mediaSummary) add(key string, item object) {
	switch key {
	case "data":
		if hasText(item["b64_json"]) || hasText(item["url"]) {
			s.images++
		}
	case "output":
		if item["type"] == "image_generation_call" && hasText(item["result"]) {
			s.images++
		}
	case "candidates":
		content, _ := item["content"].(object)
		parts := mediaFrom(content, "parts")
		s.images += parts.images
		s.output = s.output || parts.output
		s.finished = s.finished || hasText(item["finishReason"]) || hasText(item["finish_reason"])
	case "parts":
		blob, _ := item["inlineData"].(object)
		if blob == nil {
			blob, _ = item["inline_data"].(object)
		}
		s.output = s.output || hasText(item["text"]) || blob != nil
		if !s.output {
			for k, v := range item {
				if generatedPart(k) && v != nil {
					s.output = true
					break
				}
			}
		}
		mime, _ := blob["mimeType"].(string)
		if mime == "" {
			mime, _ = blob["mime_type"].(string)
		}
		// A thought image is an intermediate render, not a generated result.
		if item["thought"] != true && strings.HasPrefix(strings.ToLower(mime), "image/") && hasText(blob["data"]) {
			s.images++
		}
	}
}

// Fold arrays one element at a time. The deepest path retained is
// candidates[].content.parts[].inlineData; media strings need only a presence bit.
type mediaNode struct {
	key     string
	fields  object
	summary mediaSummary
}

func (p *projection) mediaValue(state, b byte) int {
	d := p.depth
	if d >= len(p.media) || p.captureDepth != 0 || p.counters || p.errorFields {
		return 0
	}
	n := &p.media[d]
	if state == '[' || state == 'a' {
		if b == '{' && n.key != "" && d+1 < len(p.media) {
			p.media[d+1] = mediaNode{key: n.key, fields: object{}}
		}
		return 0
	}
	key := p.field
	if b == '[' && (d == 1 && (key == "data" || key == "candidates" || key == "output") ||
		d == 2 && p.envelope != nil && key == "output" || n.key == "content" && key == "parts") {
		p.media[d+1] = mediaNode{key: key}
		return 0
	}
	if n.fields == nil {
		return 0
	}
	switch n.key {
	case "candidates":
		if key == "finishReason" || key == "finish_reason" {
			return 128
		}
		if key == "content" && b == '{' {
			p.media[d+1] = mediaNode{key: key, fields: object{}}
		}
	case "parts":
		switch key {
		case "thought":
			return 8
		case "text":
			return presenceOnly
		case "inlineData", "inline_data":
			if b == '{' {
				p.media[d+1] = mediaNode{key: key, fields: object{}}
			}
		default:
			if b == '{' && generatedPart(key) {
				n.fields[key] = true
			}
		}
	case "inlineData", "inline_data":
		if key == "mimeType" || key == "mime_type" {
			return 128
		}
		if key == "data" {
			return presenceOnly
		}
	case "data":
		if key == "b64_json" || key == "url" {
			return presenceOnly
		}
	case "output":
		if key == "type" {
			return 128
		}
		if key == "result" {
			return presenceOnly
		}
	}
	return 0
}

func (p *projection) closeMedia() {
	d := p.depth
	if d+1 >= len(p.media) || p.media[d+1].key == "" {
		return
	}
	n := p.media[d+1]
	p.media[d+1] = mediaNode{}
	if n.fields == nil {
		p.current()[n.key] = n.summary
	} else if n.key == p.media[d].key {
		p.media[d].summary.add(n.key, n.fields)
	} else {
		p.current()[n.key] = n.fields
	}
}
