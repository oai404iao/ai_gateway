package continuation

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"strconv"
	"strings"
)

const unproven Reason = "output_unproven"

// Recorder observes each stream independently: transformations may split or
// combine fragments. Only explicit upstream ownership conflicts stop delivery.
type Recorder struct {
	proof                    Proof
	parent                   string
	allowMissingEcho, echoed bool
	raw, sent                stream
	restored                 Digest
	restore                  func([]byte) []byte
	converted                convertedStream
	messages                 messageStream
	reason                   Reason
	budget                   int
}

func NewRecorder(full Effective, parent string, allowMissingEcho bool) *Recorder {
	r := &Recorder{
		proof:  Proof{Shape: full.Shape, Base: full.Base, Inputs: full.Inputs, Profile: full.Profile, Version: version},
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

func (r *Recorder) Raw(event []byte) Reason {
	if bytes.Equal(bytes.TrimSpace(event), []byte("[DONE]")) {
		if !r.raw.completed {
			r.reason = unproven
		}
		return ""
	}
	// Check the envelope even if the optional output proof is already lost.
	d := jsontext.NewDecoder(bytes.NewBuffer(event), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	kind, ok := r.envelope(d, false)
	if !ok {
		if r.reason == "response_conflict" {
			return r.reason
		}
		r.reason = unproven
		return ""
	}
	if r.reason == "" && !IsControl(kind) {
		r.reason = r.observe(&r.raw, decode(event), event)
	}
	return ""
}

// Read only the root and response object. Skip extensions without materializing
// them; even repeated ID fields must agree before relay can meter the frame.
func (r *Recorder) envelope(d *jsontext.Decoder, nested bool) (string, bool) {
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return "", false
	}
	var kind string
	for d.PeekKind() != '}' {
		key, err := d.ReadToken()
		if err != nil {
			return "", false
		}
		name := key.String()
		if !nested && name == "response" && d.PeekKind() == '{' {
			if _, ok := r.envelope(d, true); !ok {
				return "", false
			}
			continue
		}
		isID := nested && name == "id" || !nested && name == "response_id"
		isType := !nested && name == "type"
		if d.PeekKind() != '"' || !(isID || isType || name == "previous_response_id") {
			if name == "previous_response_id" && d.PeekKind() != 'n' {
				r.reason = unproven
			}
			if _, err := d.ReadValue(); err != nil {
				return "", false
			}
			continue
		}
		tok, err := d.ReadToken()
		if err != nil {
			return "", false
		}
		id := tok.String()
		switch {
		case isType:
			kind = id
		case id == "":
			r.reason = unproven
		case name == "previous_response_id":
			if id != r.parent {
				r.reason = "response_conflict"
				return "", false
			}
			r.echoed = true
		case id == r.parent || r.raw.id != "" && r.raw.id != id:
			r.reason = "response_conflict"
			return "", false
		case validID(id):
			r.raw.id = id
		default:
			r.reason = unproven
		}
	}
	_, err := d.ReadToken()
	return kind, err == nil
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
	case Chat:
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
			r.reason = unproven
		}
		return
	}
	r.reason = r.observe(&r.sent, decode(event), event)
}

func (r *Recorder) Finish(flushed bool) (Proof, string, Reason) {
	if r.reason != "" {
		return Proof{}, "", r.reason
	}
	if !flushed || !r.raw.completed || r.parent != "" && !r.echoed && !r.allowMissingEcho {
		return Proof{}, "", unproven
	}
	if r.proof.Profile.projection() != "" {
		if !r.converted.matches(r.proof.Profile) {
			return Proof{}, "", "delivery_changed"
		}
	} else {
		if !r.sent.completed || r.raw.id != r.sent.id || r.sent.out != r.restored || len(r.raw.items) != len(r.sent.items) {
			return Proof{}, "", "delivery_changed"
		}
		for index, item := range r.raw.items {
			for k, v := range item.parts {
				part := r.sent.items[index].parts[k]
				if v.delta != nil && (part == nil || part.delta == nil) {
					return Proof{}, "", "delivery_changed"
				}
			}
		}
	}
	return r.proof, r.raw.id, ""
}

type stream struct {
	id        string
	seq       int
	completed bool
	items     map[int]*output
	out       Digest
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

func (r *Recorder) observe(s *stream, m object, event []byte) Reason {
	kind := text(m, "type")
	if IsControl(kind) {
		return ""
	}
	switch kind {
	case "", "error", "response.failed", "response.incomplete", "response.cancelled":
		return unproven
	}
	resp, _ := m["response"].(object)
	if transformations, ok := resp["input_transformations"].([]any); resp["input_transformations"] != nil && (!ok || len(transformations) > 0) {
		return unproven
	}
	if s.completed {
		return unproven
	}
	seq := index(m, "sequence_number")
	if _, ok := m["sequence_number"]; ok && seq < 0 {
		return unproven
	}
	if kind == "response.created" {
		if s.items != nil || !validID(text(resp, "id")) {
			return unproven
		}
		s.id = text(resp, "id")
		s.items = make(map[int]*output)
	} else if s.items == nil || (s.seq >= 0 && seq != s.seq+1) || (s.seq < 0 && seq >= 0) {
		return unproven
	}
	s.seq = seq
	if (m["response_id"] != nil && text(m, "response_id") != s.id) || (resp["id"] != nil && text(resp, "id") != s.id) {
		return unproven
	}
	switch kind {
	case "response.created", "response.in_progress", "response.queued":
		return ""
	case "response.completed":
		return r.complete(s, resp, event)
	}
	idx := index(m, "output_index")
	if idx < 0 {
		return unproven
	}
	out := s.items[idx]
	if out == nil {
		if !r.reserve(512) {
			return unproven
		}
		out = &output{}
		s.items[idx] = out
	}
	if !out.observe(r, m, kind) {
		return unproven
	}
	return ""
}

func (r *Recorder) complete(s *stream, resp object, event []byte) Reason {
	list, _ := resp["output"].([]any)
	if text(resp, "id") != s.id || (resp["status"] != nil && resp["status"] != "completed") || resp["error"] != nil || resp["incomplete_details"] != nil || len(list) == 0 || len(list) != len(s.items) {
		return unproven
	}
	s.out = initial
	pi := initial
	ids := map[Digest]bool{}
	calls := map[Digest]bool{}
	for i, v := range list {
		item, _ := v.(object)
		state := s.items[i]
		if item == nil || state == nil || !state.done {
			return unproven
		}
		if strict(item) != state.exact {
			if item["type"] == "reasoning" {
				return "reasoning_changed"
			}
			return unproven
		}
		if state.id != (Digest{}) && ids[state.id] || state.call != (Digest{}) && calls[state.call] {
			return unproven
		}
		ids[state.id], calls[state.call] = true, true
		s.out = s.out.add(state.exact)
		if s == &r.raw && r.proof.Profile == Pi {
			pi = pi.add(piDigest(item, state.exact))
		}
	}
	s.completed = true
	if s != &r.raw {
		return ""
	}
	r.proof.Outputs = len(list)
	r.proof.OutExact = s.out
	r.restored = s.out
	if r.proof.Profile == Pi && pi != s.out {
		r.proof.OutAlt = pi
	}
	if r.proof.Profile.projection() != "" {
		return r.projectConverted(list)
	}
	if r.restore != nil {
		restored, _ := decode(r.restore(event))["response"].(object)
		items, _ := restored["output"].([]any)
		if len(items) != len(list) {
			return unproven
		}
		r.restored = initial
		for _, v := range items {
			m, _ := v.(object)
			r.restored = r.restored.add(strict(m))
		}
	}
	return ""
}
