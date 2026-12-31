package continuation

import (
	"io"
	"strings"
)

type Profile uint16

const (
	Strict Profile = iota
	Pi
	Chat
	Gemini
	Messages
)

func SourceProfile(operation, client string) (Profile, bool) {
	switch operation {
	case "responses":
		if client == "pi" {
			return Pi, true
		}
		return Strict, true
	case "chat_completion":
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
	case Chat:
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
	OutAlt                Digest // Pi arguments or the converted Responses replay projection, selected by Profile.
	Inputs, Outputs       int
	Profile               Profile
	Version               uint16
}

type Effective struct {
	Shape, Base Digest
	Inputs      int
	Profile     Profile
	input       []byte
	items       []item
}

type item struct {
	exact      Digest
	start, end int
	callID     string
	kind       string
}

func text(m object, k string) string { s, _ := m[k].(string); return s }

func stableMetadata(m object) bool {
	if m == nil {
		return false
	}
	for _, key := range []string{"turn_id", "x-codex-turn-state", "ws_request_header_traceparent", "ws_request_header_tracestate", "timestamp", "request_id"} {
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
		for _, key := range []string{"turn_id", "timestamp", "request_id"} {
			delete(turn, key)
		}
		m["x-codex-turn-metadata"] = turn
	}
	return true
}

// Parse borrows the full effective body until this attempt ends. Only Proof may
// be kept on an idle connection.
func Parse(body []byte, profile Profile) (Effective, Reason) {
	var e Effective
	r := read(body)
	if token, err := r.ReadToken(); err != nil || token.Kind() != '{' || profile > Messages {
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
			if !stableMetadata(meta) {
				return Effective{}, "unsupported"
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
		case "function_call_output":
			if !ordinaryContent(m["output"]) {
				i.kind = "invalid"
			}
		case "function_call":
		case "message", "":
			if m["role"] == "user" && ordinaryContent(m["content"]) && (m["type"] == nil || m["type"] == "message") {
				i.kind = "new_user"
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

func ordinaryContent(v any) bool {
	if _, ok := v.(string); ok {
		return true
	}
	parts, _ := v.([]any)
	for _, v := range parts {
		p, _ := v.(object)
		switch p["type"] {
		case "input_text", "input_file", "input_image":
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
	exact, pi Digest
	valid     bool
}

func (e Effective) segment(s span) echo {
	out := echo{exact: initial}
	pending := map[string]bool{}
	for _, i := range e.items[s.start:s.end] {
		out.exact = out.exact.add(i.exact)
		if i.kind == "function_call" {
			if i.callID == "" || pending[i.callID] {
				return out
			}
			pending[i.callID] = true
		}
	}
	for _, i := range e.items[:s.start] {
		if pending[i.callID] {
			return out
		}
	}
	for _, i := range e.items[s.end:] {
		switch i.kind {
		case "function_call_output":
			if !pending[i.callID] {
				return out
			}
			delete(pending, i.callID)
		case "new_user":
		default:
			return out
		}
	}
	out.valid = len(pending) == 0
	return out
}

// Only parse embedded arguments when an otherwise viable Pi echo misses strict comparison.
func (e Effective) piEcho(s span) Digest {
	d := initial
	for _, i := range e.items[s.start:s.end] {
		exact := i.exact
		if i.kind == "function_call" {
			exact = piDigest(decode(e.input[i.start:i.end]), exact)
		}
		d = d.add(exact)
	}
	return d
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
	segments := map[span]echo{}
	hit := Decision{Index: -1}
	miss.Reason = "shape_changed"
	for index, p := range tips {
		if p.Version != version || p.Shape != full.Shape || p.Profile != full.Profile {
			continue
		}
		if p.Inputs < 0 || p.Inputs > full.Inputs || marks[p.Inputs] != p.Base {
			miss.Reason = "base_changed"
			continue
		}
		if p.Outputs <= 0 || p.Outputs > full.Inputs-p.Inputs {
			miss.Reason = "echo_changed"
			continue
		}
		s := span{p.Inputs, p.Inputs + p.Outputs}
		out, ok := segments[s]
		if !ok {
			out = full.segment(s)
			segments[s] = out
		}
		kind := "exact"
		if projected := full.Profile.projection(); projected != "" {
			if out.exact != p.OutAlt {
				miss.Reason = "echo_changed"
				continue
			}
			kind = projected
		} else if out.exact != p.OutExact {
			if full.Profile == Pi && p.OutAlt != (Digest{}) && out.pi == (Digest{}) {
				out.pi = full.piEcho(s)
				segments[s] = out
			}
			if full.Profile != Pi || p.OutAlt == (Digest{}) || out.pi != p.OutAlt {
				miss.Reason = "echo_changed"
				continue
			}
			kind = "pi_args_ws_v1"
		}
		if s.end == full.Inputs {
			miss.Reason = "empty_suffix"
			continue
		}
		if !out.valid {
			miss.Reason = "invalid_suffix"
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
