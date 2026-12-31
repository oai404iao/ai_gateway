package upstream

import (
	"bytes"
	"cmp"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/protocol"
)

type Facts struct {
	ModelError        bool            `json:"-"`
	ChatFinished      bool            `json:"-"`
	ChatSummary       bool            `json:"-"`
	Events            int             `json:"events,omitempty"`
	ProtocolEvent     bool            `json:"protocol_event,omitempty"`
	Output            bool            `json:"output,omitempty"`
	InvalidProtocol   bool            `json:"-"`
	Malformed         bool            `json:"malformed,omitempty"`
	UsageState        string          `json:"usage_state"`
	TerminalFrame     string          `json:"terminal_frame,omitempty"`
	RawUsage          json.RawMessage `json:"raw_usage,omitempty"`
	Usage             *Usage          `json:"usage,omitempty"`
	ImageCount        int64           `json:"image_count,omitempty"`
	DurationSeconds   string          `json:"duration_seconds,omitempty"`
	Model             string          `json:"model,omitempty"`
	ServiceTier       string          `json:"service_tier,omitempty"`
	Terminal          string          `json:"terminal,omitempty"`
	ErrorCode         string          `json:"error_code,omitempty"`
	failureCode       string
	disableCode       string
	ErrorSummary      string `json:"error_summary,omitempty"`
	UsageClamped      bool   `json:"usage_clamped"`
	UsageInvalid      bool   `json:"usage_invalid"`
	OversizedSSEFrame bool   `json:"oversized_sse_frame"`
	MissingTerminal   bool   `json:"missing_terminal"`
}

// FailureCode is the provider's routing signal; ErrorCode preserves the wire code for diagnostics.
func (f Facts) FailureCode() string { return cmp.Or(f.failureCode, f.ErrorCode) }

var structuredCode = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}$`)

// DisableCode excludes display text, input validation echoes and incomplete evidence.
func (f Facts) DisableCode() string {
	if f.Malformed || f.OversizedSSEFrame {
		return ""
	}
	return f.disableCode
}

func modelRejection(value any) bool {
	code, _ := value.(string)
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "model_not_found", "model_not_supported", "unsupported_model", "invalid_model", "model_unavailable":
		return true
	}
	return false
}

func modelError(fields object) bool {
	param, _ := fields["param"].(string)
	return strings.EqualFold(strings.TrimSpace(param), "model") || modelRejection(fields["code"]) || modelRejection(fields["type"])
}

const (
	responses = protocol.Responses
	chat      = protocol.Chat
	images    = protocol.Images
	anthropic = protocol.Anthropic
	gemini    = protocol.Gemini
	maxFrame  = 8 << 20
	maxError  = 16 << 10
)

type Disposition int

const (
	Ignore Disposition = iota
	Metadata
	Complete
	Interrupted
	Failed
	Invalid
)

type Observation interface {
	SetStatus(int)
	SetChatRequest([]byte)
	CaptureDiagnostics()
	Push([]byte)
	PushEvent([]byte) int
	Snapshot() Facts
	Finish() Facts
	WebSocket([]byte) Facts
	IsMetadataControl(string) bool
}

type Observer struct {
	FailureCode                         func(code, errorType string) string
	Classify                            func(map[string]any) Disposition
	MetadataControl                     func(string) bool
	CompareUsageSources                 bool
	format                              protocol.Format
	sse, success, finished, summarySeen bool
	streamComplete, usageReady          bool
	capture                             bool
	expectedChoices                     int64
	finishedChoices                     map[int64]bool
	chatFailure                         string
	invalidChoices, invalidTier         bool
	facts                               Facts
	cumulative                          Usage
	json                                projection
	body                                []byte
	afterCR                             bool
	frame                               event
}

func NewObserver(operation string, sse bool) *Observer {
	o := &Observer{format: protocol.ForOperation(operation), facts: Facts{UsageState: "missing"}, success: true, sse: sse, cumulative: Usage{InputTokens: -1, OutputTokens: -1}}
	switch operation {
	case "responses-ws":
		o.Classify = webSocketDisposition
	case "chat_completions", "open_ai_chat_completions", "chat", "/v1/chat/completions":
		o.format = chat
	case "open_ai_images", "images", "/v1/images/generations", "/v1/images/edits":
		o.format = images
	case "messages", "/v1/messages":
		o.format = anthropic
	case "gemini":
		o.format = gemini
	}
	if o.format == "" {
		o.format = responses
	}
	if o.format == chat {
		o.expectedChoices = 1
		o.json.chat = true
		o.frame.chat = true
	}
	return o
}

func webSocketDisposition(m object) Disposition {
	switch m["type"] {
	case "response.created", "response.in_progress":
		return Metadata
	case "response.completed":
		return Complete
	case "response.incomplete":
		response, _ := m["response"].(object)
		details, _ := response["incomplete_details"].(object)
		if details["reason"] == "interrupted" {
			return Interrupted
		}
		return Failed
	case "response.failed", "response.cancelled", "error":
		return Failed
	}
	return Ignore
}

func (o *Observer) IsMetadataControl(kind string) bool {
	return o.MetadataControl != nil && o.MetadataControl(kind)
}

func (o *Observer) WebSocket(b []byte) Facts {
	if o.stopped() {
		return o.facts
	}
	o.facts.Events++
	m, _ := decode(b).(object)
	o.frame.data = b
	o.observe(m, "", false, false)
	o.frame.data = nil
	if o.capture && o.facts.Terminal != "" && len(b) <= 64<<10 {
		o.facts.TerminalFrame = string(b)
	}
	return o.facts
}
func (o *Observer) CaptureDiagnostics() { o.capture = true }

func (o *Observer) SetStatus(status int) { o.success = status >= 200 && status < 300 }

func (o *Observer) Snapshot() Facts {
	f := o.facts
	// Parsed model errors can veto a disable without confirming delivery of the envelope.
	if !o.success && !o.sse && !o.finished {
		_, _, model := errorDetails(o.json.root)
		f.ModelError = model || o.json.overflowModelError()
	}
	return f
}

func (p *projection) overflowModelError() bool {
	f := p.overflowFields
	return f != nil && f.errorFields && modelError(f.root)
}

func (o *Observer) stopped() bool {
	return o.finished || o.facts.Terminal != "" || o.facts.Malformed
}

func (o *Observer) Push(b []byte) {
	for len(b) > 0 {
		n := o.PushEvent(b)
		if n == 0 {
			return
		}
		b = b[n:]
	}
}

// PushEvent consumes at most one SSE frame, including comment-only frames.
// A zero return on nonempty input means the observer has stopped.
func (o *Observer) PushEvent(b []byte) int {
	if o.stopped() {
		return 0
	}
	if !o.sse {
		if !o.success {
			o.body = append(o.body, b[:min(len(b), maxError+1-len(o.body))]...)
		}
		for _, c := range b {
			o.json.push(c)
		}
		return len(b)
	}
	for i, c := range b {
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
				if c == '\r' && i+1 < len(b) && b[i+1] == '\n' {
					o.afterCR = false
					return i + 2
				}
				return i + 1
			}
			e.endLine()
		} else {
			e.push(c)
		}
	}
	return len(b)
}

// Finish signals a clean EOF. On read failure or cancellation use Snapshot.
func (o *Observer) Finish() Facts {
	if o.finished {
		return o.facts
	}
	o.finished = true
	if o.sse {
		if o.frame.size > 0 && o.facts.Terminal == "" && !o.facts.Malformed {
			o.frame.endLine()
			o.dispatch()
		}
		if o.facts.ChatFinished && o.facts.Terminal == "" && !o.facts.Malformed {
			o.complete()
		}
		if o.streamComplete && o.facts.Terminal == "" && !o.facts.Malformed {
			o.facts.Terminal = "completed"
			if o.usageReady {
				o.facts.UsageState = "final"
			}
		}
	} else if o.json.bad || !o.json.done {
		o.facts.Malformed = true
		// Completed model fields can veto a disable even if the sample ends inside the message.
		if o.json.overflowModelError() {
			o.facts.ModelError = true
		}
		if _, ok := o.json.root["usage"]; ok || o.json.field == "usage" {
			o.recordUsage(nil, false)
		}
	} else {
		o.facts.Events++
		o.observe(o.json.root, "", false, false)
	}
	if !o.success {
		o.facts.Terminal = "failed"
		if len(o.body) > 0 {
			o.describeError(o.json.root, o.body)
		}
	}
	o.facts.MissingTerminal = o.facts.Terminal == "incomplete" || o.facts.Terminal == "" && !(o.sse && o.format == images)
	return o.facts
}

type event struct {
	size, column        int
	field               [6]byte
	mode                byte
	trim, hasData, chat bool
	name, data, raw     []byte
	projected           *projection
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
		e.projected = &projection{chat: e.chat}
		for _, v := range e.data {
			e.projected.push(v)
		}
		e.data = nil
	}
	e.projected.push(c)
}

func (o *Observer) dispatch() {
	e := &o.frame
	if e.size > 1 {
		o.facts.Events++
	}
	var m object
	if p := e.projected; p != nil {
		if !p.bad && p.done {
			m = p.root
		}
	} else if e.hasData {
		m, _ = decode(e.data).(object)
	}
	name := string(e.name)
	if e.hasData || name == "error" || name == "message_stop" || failedKind(name) {
		o.observe(m, name, bytes.Equal(bytes.TrimSpace(e.data), []byte("[DONE]")), e.size > maxFrame)
	}
	if o.capture && o.facts.Terminal != "" && len(e.raw) <= 64<<10 {
		o.facts.TerminalFrame = string(bytes.TrimRight(e.raw, "\r\n"))
	}
	data := e.data
	if cap(data) > 64<<10 {
		data = nil
	}
	*e = event{chat: e.chat, data: data[:0], name: e.name[:0], raw: e.raw[:0]}
}

var tierPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,31}$`)

func (o *Observer) observeTier(m, response, message object) {
	usage, _ := m["usage"].(object)
	responseUsage, _ := response["usage"].(object)
	msgUsage, _ := message["usage"].(object)
	geminiUsageMeta, _ := m["usageMetadata"].(object)
	if geminiUsageMeta == nil {
		geminiUsageMeta, _ = m["usage_metadata"].(object)
	}
	tierValid := true
	tier := ""
	for _, src := range []object{m, response, message, usage, responseUsage, msgUsage, geminiUsageMeta} {
		val := src["service_tier"]
		if val == nil && o.format == gemini {
			val = src["serviceTier"]
		}
		if val == nil {
			continue
		}
		raw, _ := val.(string)
		trimmed := strings.TrimSpace(raw)
		if !tierPattern.MatchString(trimmed) {
			tierValid = false
			continue
		}
		v := strings.ToLower(trimmed)
		if v == "auto" {
			continue
		}
		if tier != "" && tier != v {
			tierValid = false
			continue
		}
		tier = v
	}
	if !tierValid && o.CompareUsageSources {
		o.invalidTier = true
		o.facts.ServiceTier = ""
	} else if tier != "" {
		o.invalidTier = false
		o.facts.ServiceTier = tier
	}
}

// A failed Chat choice can still be followed by usage and [DONE].
func (o *Observer) complete() {
	if o.chatFailure != "" {
		o.facts.Terminal = "failed"
		o.facts.ErrorCode = o.chatFailure
		return
	}
	o.facts.Terminal = "completed"
}

func (o *Observer) observe(m object, eventName string, done, oversized bool) {
	kind, _ := m["type"].(string)
	response, _ := m["response"].(object)
	message, _ := m["message"].(object)
	if done && eventName != "error" && !failedKind(eventName) {
		if o.format == chat {
			o.facts.ProtocolEvent = true
			if !o.chatComplete() {
				o.facts.Terminal = "incomplete"
				o.facts.MissingTerminal = true
				return
			}
			o.complete()
		}
		return
	}
	if (heartbeat(kind) || heartbeat(eventName)) && m["error"] == nil && eventName != "error" && kind != "error" {
		return
	}
	if m == nil && eventName != "error" && !failedKind(eventName) && !(o.format == anthropic && eventName == "message_stop") {
		o.facts.Malformed = true
		o.recordUsage(nil, false)
		return
	}
	o.facts.ProtocolEvent = true
	disposition := o.disposition(m, response, kind, eventName)
	eventKind := cmp.Or(kind, eventName)
	output := o.generated(m, eventKind)
	switch o.format {
	case gemini:
		candidates := mediaFrom(m, "candidates")
		output = candidates.output
		o.facts.ImageCount += candidates.images
		o.streamComplete = o.streamComplete || candidates.finished || geminiBlocked(m)
	case images:
		if !o.sse {
			o.facts.ImageCount = mediaFrom(m, "data").images
		}
	case responses:
		// Only the terminal output contains the results. Partial previews and
		// output_item.done can refer to the same image.
		if disposition == Complete {
			if response != nil {
				o.facts.ImageCount = mediaFrom(response, "output").images
			} else {
				o.facts.ImageCount = mediaFrom(m, "output").images
			}
		}
	}
	o.facts.Output = o.facts.Output || output
	if o.sse && o.Classify != nil && disposition == Ignore && !output {
		return
	}
	for _, src := range []object{response, m, message} {
		rawModel := src["model"]
		if rawModel == nil && o.format == gemini {
			rawModel = src["modelVersion"]
			if rawModel == nil {
				rawModel = src["model_version"]
			}
		}
		if model, ok := rawModel.(string); ok && utf8.RuneCountInString(model) <= 300 && strings.IndexFunc(model, unicode.IsControl) < 0 && strings.TrimSpace(model) != "" {
			o.facts.Model = strings.TrimSpace(model)
			break
		}
	}
	if oversized && o.format == chat && disposition != Failed && m["choices"] == nil {
		return
	}
	o.observeTier(m, response, message)
	for _, src := range []object{m, response, message} {
		if d := parseDurationSeconds(src["duration"]); d != "" {
			o.facts.DurationSeconds = d
			break
		}
		if u, ok := src["usage"].(object); ok {
			if d := parseDurationSeconds(u["seconds"]); d != "" {
				o.facts.DurationSeconds = d
				break
			}
			if d := parseDurationSeconds(u["audio_duration_seconds"]); d != "" {
				o.facts.DurationSeconds = d
				break
			}
		}
	}
	if o.format == chat && (disposition == Complete || o.sse && disposition == Ignore) {
		o.observeChoices(m)
		if disposition == Complete && !o.chatComplete() {
			disposition = Ignore
		}
	}
	switch disposition {
	case Metadata:
		return
	case Complete:
		o.complete()
	case Interrupted:
		o.facts.Terminal = "interrupted"
	case Invalid, Failed:
		o.facts.Terminal = "failed"
		if o.sse || o.success {
			o.describeError(m, o.frame.data)
		}
		if disposition == Invalid {
			o.facts.InvalidProtocol = true
			o.recordUsage(nil, true)
			return
		}
	}
	terminal := o.facts.Terminal != ""
	chatDelta := false
	if o.format == chat && o.sse && !terminal {
		choices, ok := m["choices"].([]any)
		chatDelta = len(choices) > 0
		terminal = ok && o.chatComplete() && (!chatDelta || o.facts.ChatFinished)
		if ok {
			o.facts.ChatSummary = false
		}
	}
	if terminal && o.CompareUsageSources {
		var previous *Usage
		valid, clamped := !o.invalidTier, false
		for _, src := range []object{m, response, message} {
			value, ok := src["usage"]
			if !ok {
				continue
			}
			o.captureUsage(value)
			o.recordUsage(value, true)
			clamped = clamped || o.facts.UsageClamped
			valid = valid && o.facts.UsageState == "final" && (previous == nil || previous.sameBillableTokens(*o.facts.Usage))
			previous = o.facts.Usage
		}
		o.facts.UsageClamped = o.facts.UsageClamped || clamped
		if !valid && o.facts.UsageState == "final" {
			o.facts.UsageState = "partial"
		}
		return
	}
	if o.format == gemini {
		value, ok := m["usageMetadata"]
		if !ok {
			value, ok = m["usage_metadata"]
		}
		if ok && value != nil {
			o.captureUsage(value)
			o.recordUsage(value, terminal)
		} else if output {
			// Metadata is cumulative, not a delta. A later output chunk needs
			// a covering snapshot; a metadata-free stop marker does not.
			o.usageReady = false
		}
		return
	}
	if o.format == images && o.sse {
		if (kind == "image_generation.completed" || kind == "image_edit.completed") && hasText(m["b64_json"]) {
			o.facts.ImageCount++
			o.streamComplete = true
			o.usageReady = false
			if value := m["usage"]; value != nil {
				o.captureUsage(value)
				o.recordUsage(value, terminal)
			}
		}
		return
	}
	if o.format == anthropic {
		o.streamComplete = false
	}
	present := false
	for _, src := range []object{m, response, message} {
		if value, ok := src["usage"]; ok {
			if value == nil && chatDelta {
				continue
			}
			o.captureUsage(value)
			present = true
			if value != nil {
				o.recordUsage(value, terminal)
				if o.format == anthropic && o.usageReady && eventKind == "message_delta" {
					o.streamComplete = (eventName == "" || eventName == eventKind) && refusalWithOutputCount(m)
				}
				if o.format == chat && o.sse && !chatDelta && terminal && m["choices"] != nil {
					o.facts.ChatSummary = o.facts.UsageState == "final"
				}
				return
			}
		}
	}
	if present {
		o.recordUsage(nil, terminal)
	}
	if !present && o.format == anthropic && disposition == Complete && o.facts.Usage != nil {
		o.recordUsage(object{}, true)
	}
}

func (o *Observer) captureUsage(value any) {
	if !o.capture {
		return
	}
	o.facts.RawUsage = nil
	if raw, err := json.Marshal(value); err == nil && len(raw) <= 64<<10 {
		o.facts.RawUsage = raw
	}
}

func errorDetails(m object) (object, string, bool) {
	r, _ := m["response"].(object)
	nested := m["error"]
	if nested == nil {
		nested = r["error"]
	}
	err, _ := nested.(object)
	msg, _ := nested.(string)
	return err, msg, modelError(err) || modelRejection(m["code"])
}

func (o *Observer) describeError(v any, data []byte) {
	m, _ := v.(object)
	err, msg, model := errorDetails(m)
	code, _ := err["code"].(string)
	status, _ := err["status"].(string)
	typ, _ := err["type"].(string)
	if model {
		o.facts.ModelError = true
	}
	_, codeOverflow := err["code"].(projectedStringOverflow)
	if id := cmp.Or(code, status, typ); !codeOverflow && err["param"] == nil && structuredCode.MatchString(id) {
		o.facts.disableCode = id
	}
	for _, key := range []any{code, status, typ, err["code"], m["code"]} {
		switch k := key.(type) {
		case string:
			if k != "" {
				o.facts.ErrorCode = clean(k, 100, false)
			}
		case json.Number:
			o.facts.ErrorCode = clean(string(k), 100, false)
		}
		if o.facts.ErrorCode != "" {
			break
		}
	}
	if o.FailureCode != nil {
		o.facts.failureCode = o.FailureCode(o.facts.ErrorCode, typ)
	}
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
