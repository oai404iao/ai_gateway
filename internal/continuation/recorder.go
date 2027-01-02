package continuation

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"strconv"
	"strings"
)

// Recorder observes each stream independently: transformations may split or
// combine fragments. Only explicit upstream ownership conflicts stop delivery.
type Recorder struct {
	proof                    Proof
	parent                   string
	allowMissingEcho, echoed bool
	raw, sent                stream
	controls                 map[int]bool
	restore                  func([]byte) []byte
	converted                convertedStream
	messages                 messageStream
	reason                   Reason
	budget                   int
}

func NewRecorder(full Effective, parent string, allowMissingEcho bool) *Recorder {
	r := &Recorder{
		proof:  Proof{Shape: full.Shape, Base: full.Base, Inputs: full.Inputs, Profile: full.Profile, Version: version, turn: full.turn},
		parent: parent, allowMissingEcho: allowMissingEcho, budget: 256 << 10,
	}
	if full.input == nil {
		r.reason = "unsupported"
	}
	return r
}

// Restore accepts only the host's deterministic per-attempt identity mapping.
func (r *Recorder) Restore(f func([]byte) []byte) { r.restore = f }

func (r *Recorder) reserve(n int) bool { r.budget -= n; return r.budget >= 0 }

func (r *Recorder) fail(reason Reason) {
	if r.reason == "" {
		r.reason = reason
	}
}

func (r *Recorder) Raw(event []byte) Reason {
	if bytes.Equal(bytes.TrimSpace(event), []byte("[DONE]")) {
		if !r.raw.completed {
			r.fail("terminal_missing")
		}
		return ""
	}
	// Check the envelope even if the optional output proof is already lost.
	d := jsontext.NewDecoder(bytes.NewBuffer(event), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if !r.envelope(d, false) {
		if r.reason == "response_conflict" {
			return r.reason
		}
		r.fail("invalid_event")
		return ""
	}
	if r.reason == "" {
		r.reason = r.observe(&r.raw, decode(event), event)
	}
	return ""
}

// Read only the root and response object. Skip extensions without materializing
// them; even repeated ID fields must agree before relay can meter the frame.
func (r *Recorder) envelope(d *jsontext.Decoder, nested bool) bool {
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return false
	}
	for d.PeekKind() != '}' {
		key, err := d.ReadToken()
		if err != nil {
			return false
		}
		name := key.String()
		if !nested && name == "response" && d.PeekKind() == '{' {
			if !r.envelope(d, true) {
				return false
			}
			continue
		}
		isID := nested && name == "id" || !nested && name == "response_id"
		if d.PeekKind() != '"' || !(isID || name == "previous_response_id") {
			if (isID || name == "previous_response_id") && d.PeekKind() != 'n' {
				r.fail("invalid_event")
			}
			if _, err := d.ReadValue(); err != nil {
				return false
			}
			continue
		}
		tok, err := d.ReadToken()
		if err != nil {
			return false
		}
		id := tok.String()
		switch {
		case id == "":
			r.fail("invalid_event")
		case name == "previous_response_id":
			if id != r.parent {
				r.reason = "response_conflict"
				return false
			}
			r.echoed = true
		case id == r.parent || r.raw.id != "" && r.raw.id != id:
			r.reason = "response_conflict"
			return false
		case validID(id):
			r.raw.id = id
		default:
			r.fail("invalid_event")
		}
	}
	_, err := d.ReadToken()
	return err == nil
}

func IsControl(kind string) bool {
	switch kind {
	case "codex.response.metadata", "codex.rate_limits", "response.metadata", "responsesapi.websocket_timing":
		return true
	}
	return false
}

func (r *Recorder) Delivered(event []byte) {
	if r.reason != "" {
		return
	}
	switch r.proof.Profile {
	case Chat, ReplayChat:
		if !r.consumeChat(event) {
			r.reason = "delivery_changed"
		}
		return
	case Gemini:
		if !r.consumeGemini(event) {
			r.reason = "delivery_changed"
		}
		return
	case Messages:
		if !r.consumeMessages(event) {
			r.reason = "delivery_changed"
		}
		return
	}
	if bytes.Equal(bytes.TrimSpace(event), []byte("[DONE]")) {
		if !r.sent.completed {
			r.reason = "delivery_incomplete"
		}
		return
	}
	r.reason = r.observe(&r.sent, decode(event), event)
}

func (r *Recorder) Finish(flushed bool) (Proof, string, Reason) {
	if r.budget < 0 && r.reason != "response_conflict" {
		return Proof{}, "", "proof_budget"
	}
	if r.reason != "" {
		return Proof{}, "", r.reason
	}
	if !r.raw.completed {
		return Proof{}, "", "terminal_missing"
	}
	if !flushed {
		return Proof{}, "", "delivery_incomplete"
	}
	if r.parent != "" && !r.echoed && !r.allowMissingEcho {
		return Proof{}, "", "parent_not_echoed"
	}
	if r.proof.Profile.projection() != "" {
		if !r.converted.matches(r.proof.Profile) {
			return Proof{}, "", "delivery_changed"
		}
	} else {
		if !r.sent.completed {
			return Proof{}, "", "delivery_incomplete"
		}
		if r.raw.id != r.sent.id || r.raw.hasOutput != r.sent.hasOutput || len(r.raw.items) != len(r.sent.items) {
			return Proof{}, "", "delivery_changed"
		}
		for index, item := range r.raw.items {
			sent := r.sent.items[index]
			if item.restored != sent.exact || item.backfill != sent.backfill {
				return Proof{}, "", "delivery_changed"
			}
			for k, v := range item.parts {
				part := sent.parts[k]
				if v.delta != nil && (part == nil || part.delta == nil) {
					return Proof{}, "", "delivery_changed"
				}
			}
		}
	}
	return r.proof, r.raw.id, ""
}

type stream struct {
	id                   string
	seq                  int
	gap, implicit        bool
	completed, hasOutput bool
	items                map[int]*output
}

func index(m object, key string) int {
	n, ok := m[key].(json.Number)
	if !ok {
		return -1
	}
	i, err := strconv.Atoi(string(n))
	if err != nil || i < 0 {
		return -1
	}
	return i
}

func validID(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= 1024 }

// The bridge consumes numbered metadata before SSE delivery.
func (r *Recorder) sequence(s *stream, m object, kind string) Reason {
	control := IsControl(kind)
	_, numbered := m["sequence_number"]
	if control && (!numbered || s.items == nil || s.seq < 0) {
		return ""
	}
	seq := index(m, "sequence_number")
	if numbered && seq < 0 {
		return "sequence_invalid"
	}
	if kind != "response.created" {
		if numbered != (s.seq >= 0) || numbered && seq <= s.seq {
			return "sequence_invalid"
		}
		for n := s.seq + 1; n < seq; n++ {
			if s == &r.raw || !r.controls[n] {
				s.gap = true
				break
			}
		}
	}
	if control && s == &r.raw && r.proof.Profile.projection() == "" {
		if !r.reserve(32) {
			return "proof_budget"
		}
		if r.controls == nil {
			r.controls = make(map[int]bool)
		}
		r.controls[seq] = true
	}
	s.seq = seq
	return ""
}

func (r *Recorder) observe(s *stream, m object, event []byte) Reason {
	kind := text(m, "type")
	switch kind {
	case "":
		return "invalid_event"
	case "error", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		return "terminal_invalid"
	}
	resp, _ := m["response"].(object)
	if m["error"] != nil || resp["error"] != nil {
		if s == &r.sent {
			return "delivery_changed"
		}
		return "terminal_invalid"
	}
	if s == &r.sent {
		for _, parent := range []any{m["previous_response_id"], resp["previous_response_id"]} {
			if parent != nil && (r.parent == "" || parent != r.parent) {
				return "delivery_changed"
			}
		}
	}
	if transformations, ok := resp["input_transformations"].([]any); resp["input_transformations"] != nil && (!ok || len(transformations) > 0) {
		return "input_transformed"
	}
	if IsControl(kind) {
		return r.sequence(s, m, kind)
	}
	if s.completed {
		return "terminal_invalid"
	}
	if kind == "response.created" {
		if s.items != nil || !validID(text(resp, "id")) {
			return "invalid_event"
		}
		s.id = text(resp, "id")
		s.items = make(map[int]*output)
	} else if s.items == nil {
		return "missing_created"
	}
	if reason := r.sequence(s, m, kind); reason != "" {
		return reason
	}
	if (m["response_id"] != nil && text(m, "response_id") != s.id) || (resp["id"] != nil && text(resp, "id") != s.id) {
		return "invalid_event"
	}
	switch kind {
	case "response.created", "response.in_progress", "response.queued":
		return ""
	case "response.completed":
		return r.complete(s, resp)
	}
	idx := index(m, "output_index")
	if _, indexed := m["output_index"]; !indexed && kind == "response.output_item.done" && (len(s.items) == 0 || s.implicit) {
		// Some Codex streams emit only done items in wire order. Never infer
		// their position in an indexed or interleaved stream.
		s.implicit = true
		idx = len(s.items)
	} else if idx < 0 || s.implicit {
		return "output_invalid"
	}
	out := s.items[idx]
	if out == nil {
		if !r.reserve(512) {
			return "proof_budget"
		}
		out = &output{}
		s.items[idx] = out
	}
	item, _ := m["item"].(object)
	if kind == "response.output_item.added" || kind == "response.output_item.done" {
		switch item["type"] {
		case "message", "function_call", "custom_tool_call", "reasoning":
		default:
			return "output_unsupported"
		}
	}
	if !out.observe(r, m, kind) {
		return "output_invalid"
	}
	if out.done && s == &r.raw {
		if r.proof.Profile.projection() != "" {
			out.converted = r.projectItem(idx, item)
			return ""
		}
		out.restored = out.exact
		if r.proof.Profile.nativeReplay() {
			out.alt = r.proof.replayItem(item)
		}
		if r.restore != nil {
			if restored := r.restore(event); !bytes.Equal(restored, event) {
				mapped, _ := decode(restored)["item"].(object)
				if mapped == nil {
					return "delivery_changed"
				}
				out.restored = strict(mapped)
			}
		}
	}
	return ""
}

func (r *Recorder) complete(s *stream, resp object) Reason {
	list, ok := resp["output"].([]any)
	if text(resp, "id") != s.id || (resp["status"] != nil && resp["status"] != "completed") || resp["incomplete_details"] != nil || resp["output"] != nil && !ok {
		return "terminal_invalid"
	}
	// Codex may omit, null or empty the terminal output after streaming all
	// done items. A non-empty list is independent evidence, never a prefix.
	s.hasOutput = len(list) > 0
	if s.gap && !s.hasOutput {
		return "sequence_gap"
	}
	if len(s.items) == 0 || s.hasOutput && len(list) != len(s.items) {
		return "output_missing"
	}
	exact, alt := initial, initial
	ids := map[Digest]bool{}
	calls := map[Digest]bool{}
	for i := range len(s.items) {
		state := s.items[i]
		if state == nil || !state.done {
			return "output_missing"
		}
		if state.id != (Digest{}) && ids[state.id] || state.call != (Digest{}) && calls[state.call] {
			return "output_invalid"
		}
		ids[state.id], calls[state.call] = true, true
		d := state.exact
		if s.hasOutput {
			item, _ := list[i].(object)
			d = strict(item)
			if d != state.exact {
				if state.kind != "reasoning" {
					return "output_changed"
				}
				if r.proof.Profile != Pi || !state.backfillReasoning(item) {
					return "reasoning_changed"
				}
				state.alt = r.proof.replayItem(item)
			}
		}
		exact = exact.add(d)
		if s == &r.raw && r.proof.Profile.nativeReplay() {
			alt = alt.add(state.alt)
		}
	}
	s.completed = true
	if s != &r.raw {
		return ""
	}
	r.proof.Outputs = len(s.items)
	r.proof.OutExact = exact
	if r.proof.Profile.nativeReplay() {
		r.proof.OutAlt = alt
	}
	if r.proof.Profile.projection() != "" {
		return r.projectConverted()
	}
	return ""
}
