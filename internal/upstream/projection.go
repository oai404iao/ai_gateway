package upstream

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

const maxUsage = 2 << 20

// Project envelope fields without retaining output text, images or tool payloads.
// Only values at the root and its direct response/message objects are eligible.
type projection struct {
	root, envelope                       object
	depth                                int
	inString, escaped, key, colon, value bool
	field                                string
	buf                                  []byte
	captureDepth                         int
	limit                                int
	overflow, bad, done                  bool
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
	if p.depth == 1 {
		return p.root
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
	if p.key || p.captureDepth != 0 {
		if len(p.buf) < p.limit {
			p.buf = append(p.buf, b)
		} else {
			p.overflow = true
		}
	}
	if p.inString {
		switch {
		case p.escaped:
			p.escaped = false
		case b == '\\':
			p.escaped = true
		case b == '"':
			p.inString = false
			if p.key {
				p.key = false
				p.colon = true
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
		return
	}
	if p.colon {
		p.colon = false
		p.value = b == ':'
		if p.value {
			return
		}
		p.field = ""
	}
	if p.value {
		p.value = false
		m := p.current()
		if p.depth == 1 && (p.field == "response" || p.field == "message") && b == '{' {
			p.envelope = object{}
			m[p.field] = p.envelope
			p.depth++
			return
		}
		limit := 0
		switch p.field {
		case "usage":
			limit = maxUsage
		case "model", "service_tier", "type":
			limit = 3602
		case "error", "choices":
			limit = 16384
		}
		if limit != 0 {
			m[p.field] = nil
			if b == '{' || b == '[' || b == '"' {
				p.captureDepth = p.depth
				p.limit = limit
				p.overflow = false
				p.buf = append(p.buf[:0], b)
			}
		}
	} else if b == '"' && p.current() != nil && p.captureDepth == 0 {
		p.key = true
		p.overflow = false
		p.buf = append(p.buf[:0], b)
		p.limit = 128
	}
	switch b {
	case '"':
		p.inString = true
	case '{', '[':
		p.depth++
		if p.depth > 127 {
			p.bad = true
		}
	case '}', ']':
		p.depth--
		if p.depth == 0 {
			p.done = b == '}'
			p.bad = !p.done
			return
		}
		if p.captureDepth == p.depth {
			p.end()
		}
		if p.depth == 1 {
			p.envelope = nil
		}
	}
}

func (p *projection) end() {
	if !p.overflow {
		p.current()[p.field] = decode(p.buf)
	} else if p.field == "error" {
		p.current()[p.field] = true
	}
	p.captureDepth = 0
}

func space(b byte) bool { return b == ' ' || b == '\n' || b == '\r' || b == '\t' }
