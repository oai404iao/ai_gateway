package upstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/urp"
)

var ErrResponseTransform = errors.New("response transform failed")

const MaxResponseJSONBytes = 8 << 20

type DeliveryCodec interface {
	Push(urp.Event) ([]urp.Event, error)
	Finish() ([]urp.Event, error)
	Replayable() bool
	Close()
}

// Presentation is the client-facing writer. Observe unmodified upstream bytes separately.
type Presentation struct {
	Codec                                       DeliveryCodec
	Cross                                       bool
	ScriptError                                 error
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

func (p *Presentation) Close() {
	if p.Codec != nil {
		p.Codec.Close()
	}
}
func (p *Presentation) Replayable() bool {
	return p.finished && p.err == nil && p.ScriptError == nil && (p.Codec == nil || p.Codec.Replayable())
}
func (p *Presentation) fail(err error) error {
	p.err = fmt.Errorf("%w: %w", ErrResponseTransform, err)
	return p.err
}

func (p *Presentation) flush() error {
	b := p.buf
	p.buf = p.buf[:0]
	if cap(p.buf) > 64<<10 {
		p.buf = nil
	}
	if p.passthrough {
		return p.emit(b)
	}
	if p.sse && p.Transform != nil && len(b) > 0 {
		var err error
		b, err = p.Transform(b)
		if err != nil {
			return p.fail(err)
		}
	}
	if p.Codec == nil {
		return p.present(b)
	}
	e := urp.Event{Data: b}
	if p.sse {
		e = frameEvent(b)
		if e.Data == nil {
			return p.emit(b)
		}
	}
	events, err := p.Codec.Push(e)
	if err != nil {
		return p.fail(err)
	}
	if p.sse && !p.Cross && len(events) > 0 {
		// A native event keeps the upstream id, comments and delimiter, even when a buffered tail precedes it.
		if err := p.events(events[:len(events)-1]); err != nil {
			return err
		}
		next := events[len(events)-1].Data
		if !bytes.Equal(e.Data, next) {
			b = rewriteFrame(b, func([]byte) []byte { return next })
		}
		return p.present(b)
	}
	return p.events(events)
}

func SSEFrame(name string, data []byte) ([]byte, error) {
	if strings.ContainsAny(name, "\x00\r\n") {
		return nil, errors.New("invalid event name")
	}
	var frame bytes.Buffer
	frame.Grow(len(name) + len(data) + 16)
	if name != "" {
		frame.WriteString("event: " + name + "\n")
	}
	for line := range lines(data) {
		frame.WriteString("data: ")
		frame.Write(bytes.TrimRight(line, "\r\n"))
		frame.WriteByte('\n')
	}
	frame.WriteByte('\n')
	return frame.Bytes(), nil
}

func (p *Presentation) events(events []urp.Event) error {
	for _, e := range events {
		b := e.Data
		if p.sse {
			var err error
			b, err = SSEFrame(e.Name, b)
			if err != nil {
				return p.fail(err)
			}
		}
		if err := p.present(b); err != nil {
			return err
		}
	}
	return nil
}

func (p *Presentation) present(b []byte) error {
	if p.sse {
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
		if p.Cross {
			return 0, p.fail(errors.New("JSON exceeds conversion limit"))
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
			if p.Transform != nil || p.Cross {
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
	if err := p.flush(); err != nil || p.Codec == nil {
		return err
	}
	events, err := p.Codec.Finish()
	if err != nil {
		return p.fail(err)
	}
	return p.events(events)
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

func frameEvent(frame []byte) urp.Event {
	var e urp.Event
	for line := range lines(frame) {
		name, value, _ := bytes.Cut(bytes.TrimRight(line, "\r\n"), []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(name) {
		case "event":
			e.Name = string(value)
		case "data":
			if e.Data != nil {
				e.Data = append(e.Data, '\n')
			} else {
				e.Data = []byte{}
			}
			e.Data = append(e.Data, value...)
		}
	}
	return e
}

func stripFrame(frame []byte) []byte {
	if !bytes.Contains(frame, []byte(`"attribution"`)) {
		return frame
	}
	return rewriteFrame(frame, StripAttribution)
}

func rewriteFrame(frame []byte, fn func([]byte) []byte) []byte {
	data := frameEvent(frame).Data
	if data == nil {
		return frame
	}
	next := fn(data)
	if bytes.Equal(next, data) {
		return frame
	}
	out := make([]byte, 0, len(frame)-len(data)+len(next))
	first := true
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
