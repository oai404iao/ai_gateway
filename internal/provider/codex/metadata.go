package codex

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

func pruneTurn(turn map[string]any, derived, filter bool) {
	for key := range turn {
		switch key {
		case "installation_id", "workspaces":
			// Always supplied by the destination credential and workspace settings.
		case "session_id", "thread_id", "window_id", "turn_id", "window_number", "context_window_id",
			"request_kind", "history_initialization", "forked_from_thread_id", "forked_from_ordinal_exclusive",
			"parent_thread_id", "parent_turn_id", "root_turn_id", "subagent_kind", "thread_source", "turn_trigger",
			"predecessor_response_ids", "compaction", "tool_namespaces_info", "guardian_recorded_items":
			if !derived {
				continue
			}
		default:
			if !filter {
				continue
			}
		}
		delete(turn, key)
	}
}

func pruneClient(client map[string]any, derived, filter, ws bool) {
	for key := range client {
		switch key {
		case turnHeader:
			continue
		case "x-codex-installation-id":
			delete(client, key)
		case "session_id", "thread_id", "turn_id", windowHeader, "originator", "x-openai-subagent",
			"x-codex-parent-thread-id", "parent_turn_id", "root_turn_id":
			if derived {
				delete(client, key)
			}
		case "x-codex-turn-state":
			if filter && text(client, key) == "" {
				delete(client, key)
			}
		case provider.ResponsesLiteKey:
			if !filter {
				continue
			}
			if ws && provider.IsResponsesLite(text(client, key)) {
				client[key] = "true"
			} else {
				delete(client, key)
			}
		default:
			if filter {
				delete(client, key)
			}
		}
	}
}

func keepHeader(name, op string, derived bool) bool {
	switch strings.ToLower(name) {
	case "session-id", "thread-id", windowHeader, "x-client-request-id", turnHeader:
		return !derived
	case "x-codex-image-turn-id":
		return !derived && (op == "images_generation" || op == "images_edit")
	case "x-codex-turn-state", "x-codex-beta-features", "x-openai-internal-codex-responses-lite":
		return op == "responses" || op == "responses-ws"
	case "openai-beta":
		return op == "responses-ws"
	}
	return false
}

func (p Provider) FilterHeaders(in provider.Input, plan *transform.Plan) error {
	h := in.Headers
	derived := p.UsesSessionSeed(in.Client)
	if in.FilterClientMetadata {
		for name := range h {
			if !keepHeader(name, in.Operation, derived) {
				delete(h, name)
			}
		}
		provider.FilterResponsesHeaders(h, in.Operation)
		if in.TierFromHeader != "" {
			h.Set("OpenAI-Service-Tier", in.TierFromHeader)
		}
	} else if derived {
		for _, key := range []string{"Session-Id", "Session_Id", "X-Session-Id", "Thread-Id", "Thread_Id", windowHeader, "X-Client-Request-Id", "X-Codex-Image-Turn-Id"} {
			h.Del(key)
		}
	} else {
		return nil
	}
	for name, values := range h {
		direct := strings.EqualFold(name, turnHeader)
		if !direct && (!in.FilterClientMetadata || !plan.RenamesRequestHeader(name, turnHeader)) {
			continue
		}
		if len(values) != 1 {
			return provider.ErrInvalid
		}
		turn := parseTurn(values[0])
		pruneTurn(turn, derived, in.FilterClientMetadata)
		if direct && len(turn) == 0 {
			delete(h, name)
		} else {
			h.Set(name, turnJSON(turn))
		}
	}
	return nil
}

func (p Provider) FilterJSON(in provider.Input) ([]byte, error) {
	if !in.FilterClientMetadata || in.Operation == "web_search" || in.Operation == "images_edit" {
		return in.Body, nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(in.Body, &fields) != nil || fields == nil {
		return nil, provider.ErrInvalid
	}
	delete(fields, "user")
	delete(fields, "metadata")
	derived := p.UsesSessionSeed(in.Client)
	if derived {
		delete(fields, "prompt_cache_key")
	}
	if raw := fields["client_metadata"]; raw != nil {
		var client map[string]any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if d.Decode(&client) != nil {
			return nil, provider.ErrInvalid
		}
		pruneClient(client, derived, true, in.Operation == "responses-ws")
		turn := parseTurn(text(client, turnHeader))
		pruneTurn(turn, derived, true)
		delete(client, turnHeader)
		if len(turn) > 0 {
			client[turnHeader] = turnJSON(turn)
		}
		if len(client) == 0 {
			delete(fields, "client_metadata")
		} else {
			b, err := json.Marshal(client)
			if err != nil {
				return nil, err
			}
			fields["client_metadata"] = b
		}
	}
	return json.Marshal(fields)
}
