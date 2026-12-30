package upstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var ErrResponseTransform = errors.New("response transform failed")

const MaxResponseJSONBytes = 8 << 20

// Presentation is the client-facing Responses writer. Observe unmodified upstream bytes separately.
type Presentation struct {
	Transform                                   func([]byte) ([]byte, error)
	PostProcess                                 func([]byte) []byte
	SkipStrip                                   bool
	w                                           io.Writer
	sse                                         bool
	buf                                         []byte
	passthrough, lineContent, afterCR, finished bool
	err                                         error
}

func NewPresentation(w io.Writer, sse bool) *Presentation { return &Presentation{w: w, sse: sse} }

func (p *Presentation) emit(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	n, err := p.w.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	p.err = err
	return err
}

func (p *Presentation) flush() error {
	b := p.buf
	if !p.passthrough {
		if p.sse {
			if p.Transform != nil && len(b) > 0 {
				var err error
				b, err = p.Transform(b)
				if err != nil {
					p.err = fmt.Errorf("%w: %w", ErrResponseTransform, err)
					return p.err
				}
			}
			if !p.SkipStrip {
				b = stripFrame(b)
			}
			if p.PostProcess != nil && len(b) > 0 {
				b = rewriteFrame(b, p.PostProcess)
			}
		} else {
			if !p.SkipStrip {
				b = StripAttribution(b)
			}
			if p.PostProcess != nil && len(b) > 0 {
				b = p.PostProcess(b)
			}
		}
	}
	p.buf = p.buf[:0]
	if cap(p.buf) > 64<<10 {
		p.buf = nil
	}
	return p.emit(b)
}

func (p *Presentation) Write(data []byte) (int, error) {
	if p.err != nil {
		return 0, p.err
	}
	if p.finished {
		return 0, io.ErrClosedPipe
	}
	if !p.sse {
		if !p.passthrough && len(data) <= MaxResponseJSONBytes-len(p.buf) {
			p.buf = append(p.buf, data...)
			return len(data), nil
		}
		p.passthrough = true
		if err := p.flush(); err != nil {
			return 0, err
		}
		if err := p.emit(data); err != nil {
			return 0, err
		}
		return len(data), nil
	}
	for i, c := range data {
		if len(p.buf) == maxFrame {
			if p.Transform != nil {
				p.err = fmt.Errorf("%w: event exceeds transform limit", ErrResponseTransform)
				return i, p.err
			}
			p.passthrough = true
			if err := p.flush(); err != nil {
				return i, err
			}
		}
		p.buf = append(p.buf, c)
		skip := p.afterCR && c == '\n'
		p.afterCR = c == '\r'
		if skip {
			if len(p.buf) == 1 {
				if err := p.flush(); err != nil {
					return i + 1, err
				}
			}
			continue
		}
		if c != '\n' && c != '\r' {
			p.lineContent = true
			continue
		}
		if !p.lineContent {
			if err := p.flush(); err != nil {
				return i + 1, err
			}
			p.passthrough = false
		}
		p.lineContent = false
	}
	if p.passthrough {
		return len(data), p.flush()
	}
	return len(data), nil
}

func (p *Presentation) Finish() error {
	if p.finished || p.err != nil {
		return p.err
	}
	p.finished = true
	return p.flush()
}

func StripAttribution(payload []byte) []byte {
	b, ok := strip(payload)
	if !ok {
		return payload
	}
	return b
}

func strip(payload []byte) ([]byte, bool) {
	if !bytes.Contains(payload, []byte(`"attribution"`)) {
		return nil, false
	}
	root, _ := decode(payload).(object)
	response, _ := root["response"].(object)
	changed := false
	for _, m := range []object{root, response} {
		usage, _ := m["usage"].(object)
		if _, ok := usage["attribution"]; ok {
			delete(usage, "attribution")
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	b, err := json.Marshal(root)
	return b, err == nil
}

func stripFrame(frame []byte) []byte {
	if !bytes.Contains(frame, []byte(`"attribution"`)) {
		return frame
	}
	var data []byte
	first := true
	for line := range lines(frame) {
		if payload, ok := dataField(line); ok {
			if !first {
				data = append(data, '\n')
			}
			first = false
			data = append(data, payload...)
		}
	}
	body, ok := strip(data)
	if !ok {
		return frame
	}
	out := make([]byte, 0, len(frame))
	first = true
	for line := range lines(frame) {
		if _, ok := dataField(line); !ok {
			out = append(out, line...)
			continue
		}
		if first {
			out = append(out, "data: "...)
			out = append(out, body...)
			out = append(out, line[len(bytes.TrimRight(line, "\r\n")):]...)
			first = false
		}
	}
	return out
}

func rewriteFrame(frame []byte, fn func([]byte) []byte) []byte {
	var data []byte
	first := true
	for line := range lines(frame) {
		if payload, ok := dataField(line); ok {
			if !first {
				data = append(data, '\n')
			}
			first = false
			data = append(data, payload...)
		}
	}
	if first {
		return frame
	}
	next := fn(data)
	if bytes.Equal(next, data) {
		return frame
	}
	out := make([]byte, 0, len(frame)-len(data)+len(next))
	first = true
	for line := range lines(frame) {
		if _, ok := dataField(line); !ok {
			out = append(out, line...)
			continue
		}
		if first {
			out = append(out, "data: "...)
			out = append(out, next...)
			out = append(out, line[len(bytes.TrimRight(line, "\r\n")):]...)
			first = false
		}
	}
	return out
}

func dataField(line []byte) ([]byte, bool) {
	name, value, _ := bytes.Cut(bytes.TrimRight(line, "\r\n"), []byte(":"))
	return bytes.TrimPrefix(value, []byte(" ")), string(name) == "data"
}

func lines(b []byte) func(func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for len(b) > 0 {
			n := bytes.IndexAny(b, "\r\n")
			if n < 0 {
				yield(b)
				return
			}
			n++
			if n < len(b) && b[n-1] == '\r' && b[n] == '\n' {
				n++
			}
			if !yield(b[:n]) {
				return
			}
			b = b[n:]
		}
	}
}
