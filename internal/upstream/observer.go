package upstream

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Facts struct {
	TerminalFrame     string          `json:"terminal_frame,omitempty"`
	RawUsage          json.RawMessage `json:"raw_usage,omitempty"`
	Usage             *Usage          `json:"usage,omitempty"`
	Model             string          `json:"model,omitempty"`
	ServiceTier       string          `json:"service_tier,omitempty"`
	Terminal          string          `json:"terminal,omitempty"`
	ErrorCode         string          `json:"error_code,omitempty"`
	ErrorSummary      string          `json:"error_summary,omitempty"`
	UsageClamped      bool            `json:"usage_clamped"`
	UsageInvalid      bool            `json:"usage_invalid"`
	OversizedSSEFrame bool            `json:"oversized_sse_frame"`
	MissingTerminal   bool            `json:"missing_terminal"`
}

type format uint8

const (
	responses format = iota
	chat
	images
	anthropic
	maxFrame = 8 << 20
	maxError = 16 << 10
)

type Observer struct {
	format                              format
	sse, success, finished, summarySeen bool
	capture                             bool
	facts                               Facts
	cumulative                          Usage
	json                                projection
	body                                []byte
	afterCR                             bool
	frame                               event
}

func NewObserver(operation string, sse bool) *Observer {
	o := &Observer{success: true, sse: sse, cumulative: Usage{InputTokens: -1, OutputTokens: -1}}
	switch operation {
	case "chat_completion", "chat_completions", "open_ai_chat_completions", "chat", "/v1/chat/completions":
		o.format = chat
	case "images_generation", "images_edit", "open_ai_images", "images", "/v1/images/generations", "/v1/images/edits":
		o.format = images
	case "anthropic_messages", "messages", "/v1/messages":
		o.format = anthropic
	}
	return o
}

func (o *Observer) CaptureDiagnostics() { o.capture = true }

func (o *Observer) SetStatus(status int) { o.success = status >= 200 && status < 300 }

func (o *Observer) Snapshot() Facts { return o.facts }

func (o *Observer) Push(b []byte) {
	if o.finished || o.facts.Terminal != "" {
		return
	}
	if !o.sse {
		if !o.success {
			o.body = append(o.body, b[:min(len(b), maxError+1-len(o.body))]...)
		}
		for _, c := range b {
			o.json.push(c)
		}
		if o.json.done && !o.json.bad && o.json.root != nil {
			o.observe(o.json.root, "", false, false)
			o.json.root = nil
		}
		return
	}
	for _, c := range b {
		skip := o.afterCR && c == '\n'
		if o.capture && (!skip || len(o.frame.raw) > 0) && len(o.frame.raw) <= 64<<10 {
			o.frame.raw = append(o.frame.raw, c)
		}
		o.afterCR = c == '\r'
		if skip {
			continue
		}
		e := &o.frame
		e.size++
		if e.size > maxFrame {
			o.facts.OversizedSSEFrame = true
		}
		if c == '\n' || c == '\r' {
			if e.column == 0 {
				o.dispatch()
				if o.facts.Terminal != "" {
					return
				}
			} else {
				e.endLine()
			}
		} else {
			e.push(c)
		}
	}
}

func (o *Observer) Finish() Facts {
	if o.finished {
		return o.facts
	}
	o.finished = true
	if o.sse {
		if o.frame.size > 0 && o.facts.Terminal == "" {
			o.frame.endLine()
			o.dispatch()
		}
		o.facts.MissingTerminal = o.success && o.facts.Terminal == "" && (o.format == responses || o.format == anthropic)
	} else {
		if o.json.bad || !o.json.done {
			if o.facts.Usage != nil || o.json.field == "usage" {
				o.recordUsage(nil, false)
			}
		}
		if !o.success && len(o.body) > 0 {
			o.describeError(decode(o.body), o.body)
		}
	}
	return o.facts
}

type event struct {
	size, column    int
	field           [6]byte
	mode            byte
	trim, hasData   bool
	name, data, raw []byte
	projected       *projection
}

func (e *event) start() {
	switch string(e.field[:min(e.column, len(e.field))]) {
	case "event":
		e.mode = 'e'
		e.name = e.name[:0]
	case "data":
		e.mode = 'd'
		if e.hasData {
			e.payload('\n')
		}
		e.hasData = true
	default:
		e.mode = '-'
	}
	e.trim = true
}

func (e *event) endLine() {
	if e.mode == 0 && e.column != 0 {
		e.start()
	}
	e.mode = 0
	e.column = 0
}

func (e *event) push(c byte) {
	if e.mode == 0 {
		if c == ':' {
			e.start()
		} else if e.column < len(e.field) {
			e.field[e.column] = c
		}
		e.column++
		return
	}
	e.column++
	if e.trim {
		e.trim = false
		if c == ' ' {
			return
		}
	}
	switch e.mode {
	case 'e':
		if len(e.name) <= 128 {
			e.name = append(e.name, c)
		}
	case 'd':
		e.payload(c)
	}
}

func (e *event) payload(c byte) {
	if e.projected == nil && len(e.data) < maxFrame {
		e.data = append(e.data, c)
		return
	}
	if e.projected == nil {
		e.projected = &projection{}
		for _, v := range e.data {
			e.projected.push(v)
		}
		e.data = nil
	}
	e.projected.push(c)
}

func (o *Observer) dispatch() {
	e := &o.frame
	var m object
	if p := e.projected; p != nil {
		if !p.bad && p.done {
			m = p.root
		}
	} else if e.hasData {
		m, _ = decode(e.data).(object)
	}
	if e.hasData || len(e.name) > 0 {
		o.observe(m, string(e.name), bytes.Equal(e.data, []byte("[DONE]")), e.size > maxFrame)
	}
	if o.capture && o.facts.Terminal != "" && len(e.raw) <= 64<<10 {
		o.facts.TerminalFrame = string(bytes.TrimRight(e.raw, "\r\n"))
	}
	data := e.data
	if cap(data) > 64<<10 {
		data = nil
	}
	*e = event{data: data[:0], name: e.name[:0], raw: e.raw[:0]}
}

var tierPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,31}$`)

func (o *Observer) observe(m object, eventName string, done, oversized bool) {
	response, _ := m["response"].(object)
	message, _ := m["message"].(object)
	for _, src := range []object{response, m, message} {
		if model, ok := src["model"].(string); ok && utf8.RuneCountInString(model) <= 300 && strings.IndexFunc(model, unicode.IsControl) < 0 && strings.TrimSpace(model) != "" {
			o.facts.Model = strings.TrimSpace(model)
			break
		}
	}
	if oversized && o.format == chat {
		return
	}
	usage, _ := m["usage"].(object)
	msgUsage, _ := message["usage"].(object)
	for _, src := range []object{m, response, usage, msgUsage} {
		raw, _ := src["service_tier"].(string)
		tier := strings.TrimSpace(raw)
		if tierPattern.MatchString(tier) && !strings.EqualFold(tier, "auto") {
			o.facts.ServiceTier = strings.ToLower(tier)
			break
		}
	}
	terminal := false
	if o.sse {
		kind, _ := m["type"].(string)
		failed := m["error"] != nil || kind == "error" || eventName == "error"
		if o.format == responses || o.format == anthropic {
			for _, name := range []string{kind, eventName} {
				switch name {
				case "response.completed":
					done = true
				case "message_stop":
					done = done || o.format == anthropic
				case "response.failed", "response.incomplete", "response.cancelled":
					failed = true
				}
			}
		}
		if failed {
			o.facts.Terminal = "failed"
			o.describeError(m, o.frame.data)
		} else if done {
			o.facts.Terminal = "completed"
			if m == nil && !bytes.Equal(o.frame.data, []byte("[DONE]")) && !(o.format == anthropic && eventName == "message_stop") {
				o.recordUsage(nil, true)
				return
			}
		}
		terminal = o.facts.Terminal != ""
		if choices, ok := m["choices"].([]any); ok && o.format == chat {
			terminal = terminal || len(choices) == 0
			for _, item := range choices {
				choice, _ := item.(object)
				terminal = terminal || choice["finish_reason"] != nil
			}
		}
	}
	present := false
	for _, src := range []object{m, response, message} {
		if value, ok := src["usage"]; ok {
			if o.capture {
				o.facts.RawUsage = nil
				if raw, err := json.Marshal(value); err == nil && len(raw) <= 64<<10 {
					o.facts.RawUsage = raw
				}
			}
			present = true
			if value != nil {
				o.recordUsage(value, terminal)
				return
			}
		}
	}
	if present {
		o.recordUsage(nil, terminal)
	}
}

func (o *Observer) describeError(v any, data []byte) {
	m, _ := v.(object)
	r, _ := m["response"].(object)
	nested := m["error"]
	if nested == nil {
		nested = r["error"]
	}
	err, _ := nested.(object)
	for _, key := range []any{err["code"], err["type"], m["code"]} {
		switch k := key.(type) {
		case string:
			o.facts.ErrorCode = clean(k, 100, false)
		case json.Number:
			o.facts.ErrorCode = clean(string(k), 100, false)
		}
		if o.facts.ErrorCode != "" {
			break
		}
	}
	msg, _ := nested.(string)
	if msg == "" {
		msg, _ = err["message"].(string)
	}
	if msg == "" {
		msg, _ = m["message"].(string)
	}
	if msg != "" {
		msg += "\n\n"
	}
	if text, ok := v.(string); ok {
		msg = text
	} else {
		var pretty bytes.Buffer
		if len(data) <= maxError && json.Indent(&pretty, data, "", "  ") == nil {
			data = pretty.Bytes()
		}
		msg += string(data[:min(len(data), maxError+1)])
	}
	o.facts.ErrorSummary = clean(msg, maxError, true)
}

func clean(s string, limit int, multiline bool) string {
	if multiline {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	}
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) {
			return ' '
		}
		return r
	}, s))
	if len(s) <= limit {
		return s
	}
	n := limit - len("…")
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
