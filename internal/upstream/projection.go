package upstream

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

const maxUsage = 2 << 20
const presenceOnly = len(`""`)
const maxJSONDepth = 10000 // Match encoding/json for frames decoded without projection.

type projectedStringOverflow struct{}

// Project envelope fields without retaining output text, images or tool payloads.
type projection struct {
	root, envelope, metadata object
	depth                    int
	inString, escaped, key   bool
	expect                   []byte
	literal                  []byte
	hex, nRune               int
	runeBuf                  [utf8.UTFMax]byte
	field                    string
	buf                      []byte
	captureDepth             int
	limit                    int
	overflow, bad, done      bool
	scalar, counters         bool
	errorFields              bool
	chat, inChoices          bool
	media                    [8]mediaNode
	overflowFields           *projection
}

func decode(b []byte) any {
	if !utf8.Valid(b) || !json.Valid(b) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil
	}
	return v
}

func (p *projection) current() object {
	if p.depth < len(p.media) && p.media[p.depth].key != "" {
		return p.media[p.depth].fields
	}
	if p.depth == 1 {
		return p.root
	}
	if p.depth == 3 {
		return p.metadata
	}
	if p.depth == 2 {
		return p.envelope
	}
	return nil
}

func (p *projection) push(b byte) {
	if p.bad {
		return
	}
	if p.done {
		if !space(b) {
			p.bad = true
		}
		return
	}
	if len(p.literal) > 0 && (space(b) || b == ',' || b == '}' || b == ']') {
		if !json.Valid(p.literal) {
			p.bad = true
			return
		}
		p.literal = p.literal[:0]
		if p.scalar {
			p.end()
		}
	}
	if p.overflowFields != nil {
		p.overflowFields.push(b)
	}
	if p.key || p.captureDepth != 0 {
		if len(p.buf) < p.limit {
			p.buf = append(p.buf, b)
		} else {
			if !p.overflow && !p.key && !p.counters && !p.errorFields && (p.field == "usage" || p.field == "usageMetadata" || p.field == "error" && p.buf[0] == '{') {
				// Retain short classification and billing fields even when auxiliary data is large.
				p.overflowFields = &projection{counters: p.field == "usage" || p.field == "usageMetadata", errorFields: p.field == "error"}
				for _, c := range p.buf {
					p.overflowFields.push(c)
				}
				p.overflowFields.push(b)
			}
			p.overflow = true
		}
	}
	if p.inString {
		p.stringByte(b)
		return
	}
	if len(p.literal) > 0 {
		// Only syntax is checked here. Keep two digits per run to detect leading
		// zeroes; captured values retain their original bytes in p.buf.
		if n := len(p.literal); n >= 2 && digit(b) && digit(p.literal[n-1]) && digit(p.literal[n-2]) {
			return
		}
		if len(p.literal) >= 1024 {
			p.bad = true
			return
		}
		p.literal = append(p.literal, b)
		return
	}
	if space(b) {
		return
	}
	if p.depth == 0 {
		if b != '{' {
			p.bad = true
			return
		}
		p.root = object{}
		p.depth = 1
		p.expect = append(p.expect, 0, '{')
		return
	}
	// Track syntax even in discarded output: a projected usage object alone
	// does not prove that the enclosing document is valid JSON.
	state := p.expect[p.depth]
	switch state {
	case '{', 'k':
		if state == '{' && b == '}' {
			p.close()
			return
		}
		if b != '"' {
			p.bad = true
			return
		}
		p.expect[p.depth] = ':'
		p.inString = true
		if p.current() != nil && p.captureDepth == 0 {
			p.key = true
			p.overflow = false
			p.buf = append(p.buf[:0], b)
			p.limit = 128
		}
		return
	case ':':
		p.bad = b != ':'
		p.expect[p.depth] = 'v'
		return
	case '}', ']':
		if b == state {
			p.close()
			return
		}
		if b != ',' {
			p.bad = true
			return
		}
		if state == '}' {
			p.expect[p.depth] = 'k'
		} else {
			p.expect[p.depth] = 'a'
		}
		return
	case '[':
		if b == ']' {
			p.close()
			return
		}
		fallthrough
	case 'a':
		p.expect[p.depth] = ']'
	case 'v':
		p.expect[p.depth] = '}'
	}
	if b == '{' || b == '[' {
		if p.depth == maxJSONDepth {
			p.bad = true
			return
		}
		p.expect = append(p.expect[:p.depth+1], b)
	}
	mediaLimit := p.mediaValue(state, b)
	if p.inChoices && p.depth == 2 && (state == '[' || state == 'a') {
		choices, _ := p.root["choices"].([]any)
		if b != '{' || len(choices) >= maxChoices {
			p.root["choices"] = nil
			p.inChoices = false
		} else {
			p.metadata = object{}
			p.root["choices"] = append(choices, p.metadata)
		}
	}
	if state == 'v' && p.current() != nil && p.captureDepth == 0 {
		m := p.current()
		if p.chat && p.depth == 1 && p.field == "choices" && b == '[' {
			p.inChoices = true
			m[p.field] = []any{}
			p.depth++
			return
		}
		nested := p.field == "response" || p.field == "message"
		if p.counters {
			nested = p.field == "input_tokens_details" || p.field == "output_tokens_details" || p.field == "prompt_tokens_details" || p.field == "completion_tokens_details"
		}
		if p.depth == 1 && nested && b == '{' {
			p.envelope = object{}
			m[p.field] = p.envelope
			p.depth++
			return
		}
		if p.depth == 2 && !p.counters && p.field == "usage_metadata" && b == '{' {
			p.metadata = object{}
			m[p.field] = p.metadata
			p.depth++
			return
		}
		limit := 0
		if p.depth < len(p.media) && p.media[p.depth].key != "" {
			limit = mediaLimit
		} else if p.errorFields {
			switch p.field {
			case "code", "status", "type", "param":
				limit = 3602
			}
		} else if p.inChoices {
			switch p.field {
			case "index", "finish_reason":
				limit = 128
			case "delta":
				if b != 'n' {
					m[p.field] = true
				}
			}
		} else if p.metadata != nil {
			if p.field == "amount" {
				limit = 128
			}
		} else if p.counters {
			switch p.field {
			case "input_tokens", "output_tokens", "total_tokens", "prompt_tokens", "completion_tokens", "cached_tokens", "cache_write_tokens", "cache_creation_tokens", "reasoning_tokens", "thinking_tokens", "codex_rollout_budget_units", "prompt_cache_hit_tokens", "prompt_cache_miss_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "service_tier", "serviceTier", "seconds", "audio_duration_seconds", "input_tokens_details", "output_tokens_details", "prompt_tokens_details", "completion_tokens_details", "promptTokenCount", "cachedContentTokenCount", "candidatesTokenCount", "toolUsePromptTokenCount", "thoughtsTokenCount", "totalTokenCount", "prompt_token_count", "cached_content_token_count", "candidates_token_count", "tool_use_prompt_token_count", "thoughts_token_count", "total_token_count":
				limit = 128
			}
		} else {
			switch p.field {
			case "b64_json":
				limit = presenceOnly
			case "usage", "usageMetadata":
				limit = maxUsage
			case "model", "modelVersion", "model_version", "service_tier", "serviceTier", "type", "object", "status", "code", "message", "delta", "id", "responseId", "response_id", "incomplete_details", "usage_metadata", "promptFeedback", "prompt_feedback", "end_turn", "duration":
				limit = 3602
			case "error", "choices":
				limit = 16384
			}
		}
		if limit != 0 {
			m[p.field] = nil
			p.scalar = b != '{' && b != '[' && b != '"'
			p.captureDepth = p.depth
			p.limit = limit
			p.overflow = false
			p.buf = append(p.buf[:0], b)
		}
	}
	switch b {
	case '"':
		p.inString = true
	case '{', '[':
		p.depth++
	default:
		if !(b == 't' || b == 'n' || b == 'f' || b == '-' || b >= '0' && b <= '9') {
			p.bad = true
			return
		}
		p.literal = append(p.literal, b)
	}
}

func (p *projection) close() {
	p.depth--
	p.closeMedia()
	if p.depth == 0 {
		p.done = true
		return
	}
	if p.captureDepth == p.depth {
		p.end()
	}
	if p.depth == 2 {
		p.metadata = nil
	}
	if p.depth == 1 {
		p.envelope = nil
		p.inChoices = false
	}
}

func (p *projection) stringByte(b byte) {
	switch {
	case p.hex > 0:
		p.hex--
		p.bad = !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F')
	case p.escaped:
		p.escaped = false
		if b == 'u' {
			p.hex = 4
		} else {
			p.bad = bytes.IndexByte([]byte(`"\/bfnrt`), b) < 0
		}
	case p.nRune != 0 || b >= utf8.RuneSelf:
		p.runeBuf[p.nRune] = b
		p.nRune++
		if r := p.runeBuf[:p.nRune]; utf8.FullRune(r) {
			p.bad = !utf8.Valid(r)
			p.nRune = 0
		}
	case b == '\\':
		p.escaped = true
	case b == '"':
		p.inString = false
		if p.key {
			p.key = false
			p.field = ""
			if !p.overflow {
				p.field, _ = decode(p.buf).(string)
			}
		} else if p.captureDepth == p.depth {
			p.end()
		}
	case b < 32:
		p.bad = true
	}
}

func (p *projection) end() {
	p.scalar = false
	if u := p.overflowFields; u != nil {
		if u.done && !u.bad {
			p.current()[p.field] = u.root
		} else {
			p.current()[p.field] = false
		}
		p.overflowFields = nil
	} else if !p.overflow {
		p.current()[p.field] = decode(p.buf)
	} else if p.errorFields && p.buf[0] == '"' {
		p.current()[p.field] = projectedStringOverflow{}
	} else if p.counters || p.errorFields || p.field == "service_tier" || p.field == "amount" || p.field == "end_turn" || p.field == "usage_metadata" {
		p.current()[p.field] = struct{}{}
	} else if (p.field == "delta" || p.limit == presenceOnly) && p.buf[0] == '"' {
		p.current()[p.field] = "…"
	} else if p.field == "error" {
		p.current()[p.field] = true
	}
	p.captureDepth = 0
}

func space(b byte) bool { return b == ' ' || b == '\n' || b == '\r' || b == '\t' }
func digit(b byte) bool { return b >= '0' && b <= '9' }
