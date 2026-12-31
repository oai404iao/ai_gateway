package urp

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type slot struct{ item, part int }
type block struct {
	kind, name, callID string
	content            strings.Builder
	digest             hash.Hash
	sent               int
	index, tool        int
	closed             bool
}

// A stream belongs to exactly one upstream attempt. Output indices are not
// call indices: a reasoning item can precede two interleaved calls.
type Stream struct {
	Options
	id                                  string
	title                               *string
	created                             int64
	started, terminal, unsafe, snapshot bool
	finish                              string
	refusalEOF                          bool
	refusals                            []*block
	seq, calls                          int
	blocks                              []*block
	pendingCalls                        []*block
	bySlot                              map[slot]*block
	callIDs                             map[string]bool
	geminiSignature                     string
	geminiPending                       []object
	usage                               object
	events                              []Event
	failure                             object
}

func NewStream(o Options) *Stream { return &Stream{Options: o, bySlot: map[slot]*block{}} }

func (s *Stream) Replayable() bool {
	return s.terminal && !s.unsafe && s.failure == nil && s.finish == "stop" && len(s.blocks) > 0 && s.Target == responses && (s.Source == chat || s.Source == gemini || s.Source == messages)
}

// Finish signals clean EOF. DeepSeek Messages can end at a refusal delta
// instead of message_stop. Chat and Gemini may send usage after the stop reason.
func (s *Stream) Finish() ([]Event, error) {
	if s.terminal || s.Source == s.Target {
		return nil, nil
	}
	if s.Target == chat || s.Target == gemini || s.refusalEOF {
		s.events = nil
		return s.complete()
	}
	return nil, io.ErrUnexpectedEOF
}

func (s *Stream) Push(e Event) ([]Event, error) {
	if s.Source == s.Target {
		return []Event{e}, nil
	}
	s.events = nil
	if bytes.Equal(bytes.TrimSpace(e.Data), []byte("[DONE]")) {
		if s.terminal {
			return nil, nil
		}
		if s.Target != chat || s.finish == "" {
			return nil, io.ErrUnexpectedEOF
		}
		return s.complete()
	}
	if s.terminal {
		return nil, errors.New("event after terminal")
	}
	a, err := s.parseWire(e.Data)
	if err != nil {
		return nil, err
	}
	kind := cmp.Or(str(a["type"]), e.Name)
	if e.Name != "" && str(a["type"]) != "" && kind != e.Name {
		return nil, errors.New("conflicting SSE event type")
	}
	if kind == "error" || a["error"] != nil {
		s.fail(a)
		return s.events, nil
	}
	switch kind {
	case "ping", "heartbeat", "keepalive", "keep-alive":
		return nil, nil
	case "codex.rate_limits", "codex.response.metadata":
		if s.Provider == "codex" && s.Target == responses {
			return nil, nil
		}
	}
	switch s.Target {
	case responses:
		err = s.responsesEvent(kind, a)
	case chat:
		err = s.chatEvent(a)
	case messages:
		err = s.messagesEvent(kind, a)
	case gemini:
		err = s.geminiEvent(a)
	default:
		err = unsupported("/operation")
	}
	if err != nil {
		return nil, err
	}
	return s.events, nil
}

func number(v any) int {
	if n, ok := v.(json.Number); ok {
		i, _ := strconv.Atoi(n.String())
		return i
	}
	i, _ := strconv.Atoi(str(v))
	return i
}

func (s *Stream) start(a object) {
	if s.started {
		return
	}
	s.started = true
	s.id = cmp.Or(str(a["id"]), str(a["responseId"]), str(a["response_id"]))
	if s.id == "" {
		s.id = "gen_" + uuid.NewString()
	}
	s.created = int64(cmp.Or(number(a["created"]), number(a["created_at"]), int(time.Now().Unix())))
	if !s.snapshot {
		s.begin()
	}
}

func (s *Stream) add(k slot, kind, id, name, value string, full bool) error {
	s.start(nil)
	objectArgs := s.Source == messages || s.Source == gemini
	b := s.bySlot[k]
	if s.Target == chat && b != nil && b.closed && kind != "call" {
		b = nil
	}
	// Messages carries refusals in stop_details, not in indexed content blocks.
	detail := kind == "refusal" && s.Source == messages
	if detail && b == nil {
		b = &block{kind: kind}
		s.bySlot[k] = b
		s.refusals = append(s.refusals, b)
		s.unsafe = true
	}
	if b == nil {
		if kind == "call" && (id == "" || name == "") {
			return unsupported("/tool_call")
		}
		if kind == "refusal" && s.Source == gemini {
			return unsupported("/" + kind)
		}
		if kind == "call" && (s.Source == gemini || s.Target == gemini) {
			if s.callIDs == nil {
				s.callIDs = map[string]bool{}
			}
			if s.callIDs[id] {
				return &Unsupported{"/tool_call/id", "duplicate call ID"}
			}
			s.callIDs[id] = true
		}
		b = &block{kind: kind, name: name, callID: id, index: len(s.blocks), tool: s.calls}
		if !s.snapshot && s.Target == responses && !(objectArgs && kind == "call") {
			b.digest = sha256.New()
		}
		if !s.snapshot && objectArgs && len(s.blocks) > 0 {
			last := s.blocks[len(s.blocks)-1]
			if last.kind != "call" {
				if err := s.closeBlock(last); err != nil {
					return err
				}
			} else if kind != "call" {
				for _, prev := range s.blocks {
					if err := s.closeBlock(prev); err != nil {
						return err
					}
				}
			}
		}
		s.bySlot[k] = b
		// Chat can interleave argument fragments with later thinking. Messages
		// and Gemini need complete objects, so emit these calls together at EOF.
		if !s.snapshot && objectArgs && s.Target == chat && kind == "call" {
			s.pendingCalls = append(s.pendingCalls, b)
		} else {
			s.blocks = append(s.blocks, b)
		}
		if kind == "call" {
			s.calls++
		} else if kind == "refusal" || kind == "reasoning" || len(s.blocks) > 1 {
			s.unsafe = true
		}
		if !s.snapshot {
			s.open(b)
		}
	} else if b.kind != kind || id != "" && id != b.callID || name != "" && name != b.name {
		return errors.New("inconsistent output identity")
	}
	if full && b.sent > 0 {
		// Done events may be the only source of arguments, or a cumulative snapshot.
		// Only emit a missing suffix. Bytes already sent cannot be retracted.
		if !b.hasPrefix(value) {
			s.unsafe = true
			if kind == "text" {
				// An event transform can change the delivered delta but not the native snapshot.
				return nil
			}
			return errors.New("conflicting output snapshot")
		}
		value = value[b.sent:]
	}
	if value != "" {
		if b.closed {
			return errors.New("delta after block stop")
		}
		b.sent += len(value)
		if b.digest != nil {
			io.WriteString(b.digest, value)
		} else if s.snapshot || s.Source == responses || kind == "refusal" || objectArgs && kind == "call" {
			b.content.WriteString(value)
		}
		if !s.snapshot && !detail {
			s.delta(b, value)
		}
	}
	return nil
}

func (b *block) hasPrefix(value string) bool {
	if b.digest == nil {
		return strings.HasPrefix(value, b.content.String())
	}
	if len(value) < b.sent {
		return false
	}
	prefix := sha256.Sum256([]byte(value[:b.sent]))
	return bytes.Equal(prefix[:], b.digest.Sum(nil))
}

func (s *Stream) closeBlock(b *block) error {
	if b == nil || b.closed {
		return nil
	}
	if b.kind == "call" && (s.Source == messages || s.Source == gemini) {
		if _, err := s.parseWire([]byte(b.content.String())); err != nil {
			return unsupported("/arguments")
		}
	}
	b.closed = true
	if !s.snapshot {
		s.endBlock(b)
	}
	return nil
}

func (s *Stream) complete() ([]Event, error) {
	if s.finish == "" {
		return nil, io.ErrUnexpectedEOF
	}
	if s.finish == "aborted" || s.finish == "insufficient_system_resource" {
		s.fail(object{"code": s.finish, "message": s.finish})
		return s.events, nil
	}
	if len(s.refusals) > 0 {
		s.finish = "content_filter"
	}
	s.start(nil)
	for _, b := range s.pendingCalls {
		b.index = len(s.blocks)
		s.blocks = append(s.blocks, b)
	}
	s.pendingCalls = nil
	for _, b := range s.blocks {
		if err := s.closeBlock(b); err != nil {
			return nil, err
		}
	}
	s.terminal = true
	if !s.snapshot {
		s.end()
	}
	return s.events, nil
}

func (s *Stream) fail(a object) {
	s.terminal = true
	s.failure = errorBody(s.Source, 502, a)
	if s.Source == responses {
		s.start(a)
		s.readUsage(obj(a["usage"]))
		s.failure = s.response(true)
		if !s.snapshot {
			s.emit("response.failed", object{"response": s.failure})
		}
		return
	}
	if s.Source == chat && obj(a["usage"]) != nil {
		s.readUsage(obj(a["usage"]))
		s.failure["usage"] = s.usageOutput()
		if !s.snapshot {
			s.failure["choices"] = []object{}
		}
	}
	if s.snapshot {
		return
	}
	if s.Source == gemini && len(s.geminiPending) > 0 {
		s.flushGemini("")
	}
	name := ""
	if s.Source == messages {
		name = "error"
	}
	s.emit(name, s.failure)
}

func ConvertResponse(o Options, body []byte) ([]byte, error) {
	if o.Source == o.Target {
		return body, nil
	}
	a, err := o.parseWire(body)
	if err != nil {
		return nil, err
	}
	s := NewStream(o)
	s.snapshot = true
	if a["error"] != nil {
		s.fail(a)
	} else {
		switch o.Target {
		case responses:
			status := str(a["status"])
			if status == "" && list(a["output"]) != nil {
				status = "completed"
			}
			err = s.responsesEvent("response."+status, object{"response": a})
		case chat:
			err = s.chatEvent(a)
		case messages:
			s.readUsage(obj(a["usage"]))
			s.readTitle(a)
			s.start(a)
			for i, p := range list(a["content"]) {
				if err = s.anthropicBlock(i, obj(p)); err != nil {
					return nil, err
				}
			}
			err = s.messageStop(a)
		case gemini:
			err = s.geminiEvent(a)
		default:
			err = unsupported("/operation")
		}
	}
	if err != nil {
		return nil, err
	}
	if !s.terminal {
		if _, err = s.complete(); err != nil {
			return nil, err
		}
	}
	if s.failure != nil {
		return json.Marshal(s.failure)
	}
	return json.Marshal(s.result())
}

func (s *Stream) stop(reason string) error {
	if s.Target == chat && (reason == "aborted" || reason == "insufficient_system_resource") {
		s.finish = reason
		return nil
	}
	switch reason {
	case "end_turn", "stop_sequence", "stop", "STOP", "tool_calls", "tool_use":
		s.finish = "stop"
	case "max_tokens", "max_output_tokens", "length", "MAX_TOKENS":
		s.finish = "length"
	case "refusal", "content_filter", "SAFETY", "BLOCKLIST", "PROHIBITED_CONTENT", "RECITATION":
		s.finish = "content_filter"
	default:
		return unsupported("/finish_reason")
	}
	return nil
}
