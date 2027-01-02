package continuation

import (
	"encoding/json"
	"maps"
	"slices"
)

func (p Profile) nativeReplay() bool { return p == Codex || p == OpenCode || p == Pi }

func (p Profile) replayKind() string {
	switch p {
	case Codex:
		return "codex_replay"
	case OpenCode:
		return "opencode_replay"
	case Pi:
		return "pi_replay"
	case ReplayChat:
		return "chat_replay"
	}
	return ""
}

func (p Proof) replayItem(item object) Digest {
	m := maps.Clone(item)
	if p.Profile.nativeReplay() {
		if m["status"] == nil || m["status"] == "completed" {
			delete(m, "status")
		}
		omitNull(m, "id", "encrypted_content")
		p.replayMetadata(m)
		switch m["type"] {
		case "message":
			omitNull(m, "phase")
			if parts, ok := m["content"].([]any); ok {
				parts = slices.Clone(parts)
				for i, v := range parts {
					part, _ := v.(object)
					if part["type"] == "output_text" {
						part = maps.Clone(part)
						omitNull(part, "parsed")
						omitEmptyLists(part, "annotations", "logprobs")
						parts[i] = part
					}
				}
				m["content"] = parts
			}
		case "reasoning":
			omitEmptyLists(m, "content", "summary")
		case "function_call":
			omitNull(m, "namespace", "parsed_arguments", "encrypted_function_args")
		case "custom_tool_call":
			omitNull(m, "namespace")
		}
	}
	if (p.Profile == OpenCode || p.Profile == Pi || p.Profile == ReplayChat) && m["type"] == "function_call" {
		if args, ok := m["arguments"].(string); ok && len(args) <= 256<<10 {
			if parsed := decode([]byte(args)); parsed != nil {
				m["arguments"] = projectedArgs(parsed)
			}
		}
	}
	return strict(m)
}

// Codex stamps new history with the source turn and creation time. It never
// replays the producer's token count. Do not erase foreign IDs or tool metadata.
func (p Proof) replayMetadata(m object) {
	const key = "internal_chat_message_metadata_passthrough"
	meta, ok := m[key].(object)
	if !ok {
		omitNull(m, key)
		return
	}
	meta = maps.Clone(meta)
	for _, k := range []string{"create_time", "content_token_count"} {
		if _, number := meta[k].(json.Number); number {
			delete(meta, k)
		}
	}
	if id := text(meta, "turn_id"); p.Profile == Codex && id != "" && Scope(id) == p.turn {
		delete(meta, "turn_id")
	}
	if len(meta) == 0 {
		delete(m, key)
	} else {
		m[key] = meta
	}
}

func omitNull(m object, keys ...string) {
	for _, k := range keys {
		if m[k] == nil {
			delete(m, k)
		}
	}
}

func omitEmptyLists(m object, keys ...string) {
	for _, k := range keys {
		if a, ok := m[k].([]any); m[k] == nil || ok && len(a) == 0 {
			delete(m, k)
		}
	}
}
