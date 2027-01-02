package clientinfo

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

type Info struct {
	Client
	SessionID, Source string
	Invalid           bool
	conflictingCodex  bool
}

const (
	turnSource = "x-codex-turn-metadata"
	bodySource = "client_metadata.session_id"
)

func FromHeader(h http.Header, op string) Info {
	s := collect(h)
	kinds := s.identify()
	i := Info{Client: kinds.client()}
	responses := op == "responses" || op == "responses-ws"
	// A generic header is a session source only if every matching client accepts it.
	const (
		session = 1 << iota
		xSession
	)
	shared := session | xSession
	for _, kind := range kinds {
		var accepted int
		switch kind {
		case Codex:
			i.conflictingCodex = i.Conflict
			accepted = session
		case ClaudeCode:
			i.read(s, "x-claude-code-session-id")
		case OpenCode:
			i.read(s, "x-opencode-session-id")
		case Pi:
			if responses {
				accepted = session
				if op == "responses" && !i.Conflict {
					accepted |= xSession
				}
			} else if op == "chat_completion" {
				var pi Info
				pi.read(s, "session_id")
				if !i.Conflict {
					pi.read(s, "x-session-id")
				}
				if pi.Source != "" {
					pi.read(s, "x-session-affinity")
					i.merge(pi)
				}
			}
		case GrokBuild:
			i.read(s, "x-grok-session-id")
		case ZCode:
			accepted = xSession
		case DSH:
			i.read(s, "x-deepseek-harness-session-id")
			if responses {
				accepted = session
			}
		case OMP, Other:
			accepted = session | xSession
		}
		shared &= accepted
	}
	if i.Kind == Codex || i.conflictingCodex {
		var turn Info
		for _, raw := range s[turnSource] {
			turn.metadata(turnSource, []byte(raw), nil)
		}
		if turn.Source != "" {
			i.merge(turn)
			return i
		}
	}
	if shared&session != 0 {
		i.read(s, "session-id")
	}
	if shared&xSession != 0 {
		i.read(s, "x-session-id")
	}
	return i
}

func (i *Info) read(s signals, name string) {
	for _, v := range s[name] {
		i.addID(name, v)
	}
}

func (i *Info) merge(other Info) {
	if i.Source == "" || i.Source == "session-id" || (i.Source == turnSource && other.Source == bodySource) {
		i.SessionID, i.Source, i.Invalid = other.SessionID, other.Source, other.Invalid
		return
	}
	i.Invalid = i.Invalid || other.Invalid || i.SessionID != other.SessionID
}

// WithMetadata uses the allowlisted Responses client_metadata object. A Codex
// cache override can change the handshake header without changing the root ID.
func (i Info) WithMetadata(raw []byte) Info {
	if (i.Kind != Codex && !i.conflictingCodex) || len(raw) == 0 {
		return i
	}
	var body, turn Info
	body.metadata(bodySource, raw, &turn)
	if body.Source != "" {
		i.merge(body)
	} else if turn.Source != "" {
		i.merge(turn)
	}
	return i
}

func (i *Info) metadata(source string, raw []byte, turn *Info) {
	if !json.Valid(raw) {
		return
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, _ := d.Token(); tok != json.Delim('{') {
		return
	}
	// Decode members individually so duplicate session_id keys cannot hide a conflict.
	for d.More() {
		name, _ := d.Token()
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return
		}
		if name == turnSource && turn != nil {
			var nested string
			if json.Unmarshal(value, &nested) == nil {
				turn.metadata(turnSource, []byte(nested), nil)
			}
		}
		if name != "session_id" {
			continue
		}
		var id string
		if value[0] != '"' || json.Unmarshal(value, &id) != nil {
			i.Invalid, i.Source = true, source
			return
		}
		i.addID(source, id)
	}
}

func (i *Info) addID(source, value string) {
	v := strings.Trim(value, " ")
	if v == "" || i.Invalid {
		return
	}
	if i.Source == "" {
		i.Source = source
	}
	if len(v) > 512 || strings.IndexFunc(v, func(r rune) bool { return r < '!' || r > '~' || r == ',' }) >= 0 {
		i.Invalid = true
		return
	}
	if len(v) == 36 && uuid.Validate(v) == nil {
		v = strings.ToLower(v)
	}
	if i.SessionID != "" && i.SessionID != v {
		i.Invalid = true
		return
	}
	i.SessionID = v
}
