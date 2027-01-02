package continuation

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
)

type Profile uint16

const (
	Strict Profile = iota
	Pi
	Chat
	Gemini
	Messages
	Codex
	OpenCode
	ReplayChat
)

func SourceProfile(operation, client string) (Profile, bool) {
	switch operation {
	case "responses":
		switch client {
		case "codex":
			return Codex, true
		case "opencode":
			return OpenCode, true
		case "pi":
			return Pi, true
		}
		return Strict, true
	case "chat_completion":
		if client == "opencode" || client == "pi" {
			return ReplayChat, true
		}
		return Chat, true
	case "gemini_generate_content":
		return Gemini, true
	case "anthropic_messages":
		return Messages, true
	}
	return 0, false
}

func (p Profile) projection() string {
	switch p {
	case Chat, ReplayChat:
		return "chat"
	case Gemini:
		return "gemini"
	case Messages:
		return "messages"
	}
	return ""
}

type Reason string

const version = 1

type Proof struct {
	Shape, Base, OutExact Digest
	OutAlt                Digest // Native replay or the exact converted projection.
	OutReplay             Digest // Re-encoded arguments in the converted projection.
	turn                  Digest
	Inputs, Outputs       int
	Profile               Profile
	Version               uint16
}

type Effective struct {
	Shape, Base Digest
	turn        Digest
	Inputs      int
	Profile     Profile
	input       []byte
	items       []item
}

type item struct {
	exact      Digest
	start, end int
	callID     string
	name       string
	namespace  string
	kind       string
}

func text(m object, k string) string { s, _ := m[k].(string); return s }

func stripRequestMetadata(m object) {
	// Codex defaults a new task's root to its own turn. Inherited roots identify a branch.
	if id := text(m, "turn_id"); validID(id) && m["root_turn_id"] == id {
		delete(m, "root_turn_id")
	}
	delete(m, "turn_id")
	delete(m, "timestamp")
	delete(m, "request_id")
}

// StripPerTurnFields projects x-codex-turn-metadata for both the pool key and
// the request shape. The original header and body still feed response.create.
func StripPerTurnFields(m map[string]any) {
	stripRequestMetadata(m)
	if started, ok := m["turn_started_at_unix_ms"].(json.Number); ok {
		if _, err := started.Int64(); err == nil {
			delete(m, "turn_started_at_unix_ms")
		}
	}
}

func stableMetadata(m object) bool {
	if m == nil {
		return false
	}
	stripRequestMetadata(m)
	for _, key := range []string{"x-codex-turn-state", "ws_request_header_traceparent", "ws_request_header_tracestate"} {
		delete(m, key)
	}
	if raw, ok := m["x-codex-turn-metadata"]; ok {
		s, ok := raw.(string)
		if !ok {
			return false
		}
		turn := decode([]byte(s))
		if turn == nil {
			return false
		}
		StripPerTurnFields(turn)
		m["x-codex-turn-metadata"] = turn
	}
	return true
}

// Parse borrows the full effective body until this attempt ends. Only Proof may
// be kept on an idle connection.
func Parse(body []byte, profile Profile) (Effective, Reason) {
	var e Effective
	r := read(body)
	if token, err := r.ReadToken(); err != nil || token.Kind() != '{' || profile > ReplayChat {
		return Effective{}, "unsupported"
	}
	e.Base, e.Profile = initial, profile
	shape := object{}
	for r.PeekKind() != '}' {
		key, err := r.ReadToken()
		if err != nil {
			return Effective{}, "unsupported"
		}
		name := key.String()
		if name == "input" {
			if !e.scan(&r, body) {
				return Effective{}, "unsupported"
			}
			continue
		}
		v, ok := r.value()
		if !ok {
			return Effective{}, "unsupported"
		}
		switch name {
		case "previous_response_id", "conversation", "context_management", "prompt":
			if v != nil {
				return Effective{}, "unsupported"
			}
		case "truncation":
			if v != nil && v != "disabled" {
				return Effective{}, "unsupported"
			}
		case "client_metadata":
			meta, _ := v.(object)
			if id := text(meta, "turn_id"); profile == Codex && validID(id) {
				e.turn = Scope(id)
			}
			if !stableMetadata(meta) {
				return Effective{}, "unsupported"
			}
		case "stream_options":
			if options, ok := v.(object); ok {
				if _, ok := options["include_obfuscation"].(bool); ok {
					delete(options, "include_obfuscation")
				}
				if options["reasoning_summary_delivery"] == "sequential_cutoff" {
					delete(options, "reasoning_summary_delivery")
				}
				if len(options) == 0 {
					continue
				}
			}
		case "tools":
			tools, _ := v.([]any)
			for _, tool := range tools {
				m, _ := tool.(object)
				if m["defer_loading"] == true {
					return Effective{}, "unsupported"
				}
			}
		}
		shape[name] = v
	}
	if _, err := r.ReadToken(); err != nil || e.input == nil {
		return Effective{}, "unsupported"
	}
	if _, err := r.ReadToken(); err != io.EOF {
		return Effective{}, "unsupported"
	}
	e.Shape = digest("gw/ws/v1/shape", shape)
	return e, ""
}

func (e *Effective) scan(r *reader, body []byte) bool {
	if tok, err := r.ReadToken(); err != nil || tok.Kind() != '[' {
		return false
	}
	start := int(r.InputOffset()) - 1
	for r.PeekKind() != ']' {
		off := int(r.InputOffset())
		v, ok := r.value()
		m, isObject := v.(object)
		if !ok || !isObject || len(e.items) >= 65536 {
			return false
		}
		for strings.IndexByte(" \t\n\r,", body[off]) >= 0 {
			off++
		}
		i := item{start: off - start, end: int(r.InputOffset()) - start, kind: text(m, "type"), callID: text(m, "call_id"), exact: strict(m)}
		if len(i.callID) > 1024 || m["previous_response_id"] != nil || m["conversation"] != nil {
			return false
		}
		switch i.kind {
		case "item_reference", "compaction", "context_management", "tool_search_call", "tool_search_output":
			return false
		case "function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output":
			i.name, i.namespace = text(m, "name"), text(m, "namespace")
			if strings.HasSuffix(i.kind, "_output") && !ordinaryResult(m) {
				i.kind = "invalid_tool_output"
			}
		case "message", "":
			if ordinaryMessage(m) {
				i.kind = "new_message"
			} else {
				i.kind = "message"
			}
		default:
			i.kind = "other"
		}
		e.Base = e.Base.add(i.exact)
		e.items = append(e.items, i)
	}
	if _, err := r.ReadToken(); err != nil {
		return false
	}
	e.input = body[start:r.InputOffset()]
	e.Inputs = len(e.items)
	return true
}

func ordinaryMessage(m object) bool {
	switch m["role"] {
	case "user", "developer", "system":
		return (m["type"] == nil || m["type"] == "message") && (m["status"] == nil || m["status"] == "completed") &&
			only(m, "type", "id", "status", "role", "content", "internal_chat_message_metadata_passthrough") && ordinaryContent(m["content"])
	}
	return false
}

func ordinaryResult(m object) bool {
	return (m["status"] == nil || m["status"] == "completed") && (m["name"] == nil || text(m, "name") != "") &&
		(m["namespace"] == nil || text(m, "namespace") != "") &&
		only(m, "type", "id", "call_id", "status", "name", "namespace", "output", "internal_chat_message_metadata_passthrough") && ordinaryContent(m["output"])
}

func ordinaryContent(v any) bool {
	if _, ok := v.(string); ok {
		return true
	}
	parts, _ := v.([]any)
	for _, v := range parts {
		p, _ := v.(object)
		switch p["type"] {
		case "input_text":
			if _, ok := p["text"].(string); !ok {
				return false
			}
		case "input_file", "input_image":
		default:
			return false
		}
	}
	return len(parts) > 0
}

func (e Effective) Suffix(from int) []byte {
	if from == 0 {
		return e.input
	}
	if from < 0 || from >= len(e.items) {
		return nil
	}
	return append([]byte{'['}, e.input[e.items[from].start:]...)
}

type Decision struct {
	Index, From int
	Kind        string
	Reason      Reason
}

type span struct{ start, end int }

type echo struct {
	exact, replay Digest
	suffix        Reason
}

func (e Effective) checkSuffix(s span) Reason {
	if s.end == e.Inputs {
		return "empty_suffix"
	}
	pending := map[string]item{}
	for _, i := range e.items[s.start:s.end] {
		if i.kind == "function_call" || i.kind == "custom_tool_call" {
			if _, exists := pending[i.callID]; i.callID == "" || exists {
				return "invalid_tool_output"
			}
			pending[i.callID] = i
		}
	}
	if len(pending) != 0 {
		for _, i := range e.items[:s.start] {
			if _, exists := pending[i.callID]; exists {
				return "invalid_tool_output"
			}
		}
	}
	for _, i := range e.items[s.end:] {
		switch i.kind {
		case "function_call_output", "custom_tool_call_output":
			call, ok := pending[i.callID]
			if !ok || i.kind != call.kind+"_output" || i.name != "" && i.name != call.name || i.namespace != "" && i.namespace != call.namespace {
				return "invalid_tool_output"
			}
			delete(pending, i.callID)
		case "invalid_tool_output":
			return "invalid_tool_output"
		case "new_message":
		default:
			return "invalid_suffix"
		}
	}
	if len(pending) != 0 {
		return "invalid_tool_output"
	}
	return ""
}

func (e Effective) match(s span, p Proof, out *echo) string {
	exact, alt, kind := p.OutExact, p.OutAlt, "exact"
	if projected := p.Profile.projection(); projected != "" {
		exact, alt, kind = p.OutAlt, p.OutReplay, projected
	}
	if out.exact == exact {
		return kind
	}
	if alt == (Digest{}) || p.Profile.replayKind() == "" {
		return ""
	}
	if out.replay == (Digest{}) {
		out.replay = initial
		for _, i := range e.items[s.start:s.end] {
			out.replay = out.replay.add(p.replayItem(decode(e.input[i.start:i.end])))
		}
	}
	if out.replay == alt {
		return p.Profile.replayKind()
	}
	return ""
}

func Compare(full Effective, tips []Proof) Decision {
	miss := Decision{Index: -1, Reason: "cold"}
	if full.input == nil {
		miss.Reason = "unsupported"
		return miss
	}
	if len(tips) == 0 {
		return miss
	}
	marks := map[int]Digest{}
	for _, p := range tips {
		marks[p.Inputs] = Digest{}
	}
	base := initial
	for j, i := range full.items {
		if _, ok := marks[j]; ok {
			marks[j] = base
		}
		base = base.add(i.exact)
	}
	marks[full.Inputs] = base
	type segment struct {
		span
		turn Digest
	}
	segments := map[segment]*echo{}
	hit := Decision{Index: -1}
	stages := []Reason{"cold", "version_changed", "profile_changed", "shape_changed", "base_changed", "echo_missing", "echo_changed", "empty_suffix", "invalid_suffix", "invalid_tool_output"}
	fail := func(why Reason) {
		if slices.Index(stages, why) > slices.Index(stages, miss.Reason) {
			miss.Reason = why
		}
	}
	for index, p := range tips {
		if p.Version != version {
			fail("version_changed")
			continue
		}
		if p.Profile != full.Profile {
			fail("profile_changed")
			continue
		}
		if p.Shape != full.Shape {
			fail("shape_changed")
			continue
		}
		if p.Inputs < 0 || p.Inputs > full.Inputs || marks[p.Inputs] != p.Base {
			fail("base_changed")
			continue
		}
		if p.Outputs <= 0 || p.Outputs > full.Inputs-p.Inputs {
			fail("echo_missing")
			continue
		}
		s := span{p.Inputs, p.Inputs + p.Outputs}
		key := segment{s, p.turn}
		out := segments[key]
		if out == nil {
			out = &echo{exact: initial, suffix: full.checkSuffix(s)}
			for _, i := range full.items[s.start:s.end] {
				out.exact = out.exact.add(i.exact)
			}
			segments[key] = out
		}
		kind := full.match(s, p, out)
		if kind == "" {
			fail("echo_changed")
			continue
		}
		if out.suffix != "" {
			fail(out.suffix)
			continue
		}
		if hit.Index >= 0 {
			miss.Reason = "ambiguous"
			return miss
		}
		hit = Decision{Index: index, From: s.end, Kind: kind}
	}
	if hit.Index >= 0 {
		return hit
	}
	return miss
}
