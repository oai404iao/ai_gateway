package urp

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
)

const syntheticCallID = "assigned a local call ID by Gemini turn and position"

// HasSyntheticCallID distinguishes local transcript links from caller-provided replay evidence.
func HasSyntheticCallID(losses []Loss) bool {
	return slices.ContainsFunc(losses, func(l Loss) bool { return l.Reason == syntheticCallID })
}

func geminiKey(m object, camel, snake string) string {
	if _, ok := m[snake]; ok {
		return snake
	}
	return camel
}

func geminiFunction(p object, path, role string) (node, error) {
	n := node{path: path, kind: "call"}
	key, payload := geminiKey(p, "functionCall", "function_call"), "args"
	if role == "user" {
		key, payload = geminiKey(p, "functionResponse", "function_response"), "response"
		n.kind = "result"
	} else if role != "assistant" {
		return n, unsupported(path)
	}
	if p["thought"] == false {
		delete(p, "thought")
	}
	if err := fields(p, path, key); err != nil {
		return n, err
	}
	f := obj(p[key])
	n.path += "/" + key
	if err := fields(f, n.path, "id", "name", payload); err != nil {
		return n, err
	}
	n.name, n.callID = str(f["name"]), str(f["id"])
	if n.name == "" {
		return n, unsupported(n.path + "/name")
	}
	if _, ok := f["id"]; ok && n.callID == "" {
		return n, unsupported(n.path + "/id")
	}
	v, ok := f[payload]
	if !ok && n.kind == "call" {
		v = object{}
	}
	if obj(v) == nil {
		return n, unsupported(n.path + "/" + payload)
	}
	data, err := json.Marshal(v)
	n.value = string(data)
	return n, err
}

// Gemini's chat SDK stores each streamed delta as a model Content. Only join a
// whole run of plain text frames bounded by user turns.
func (r *request) joinGeminiTextFrames(contents []any) {
	turns := r.transcript[:0]
	for i := 0; i < len(contents); i++ {
		m := r.transcript[i]
		if i > 0 && i+2 < len(contents) && obj(contents[i-1])["role"] == "user" && obj(contents[i+1])["role"] == "model" {
			var text strings.Builder
			j := i
			for ; j < len(contents) && obj(contents[j])["role"] == "model"; j++ {
				parts := list(obj(contents[j])["parts"])
				if len(parts) != 1 || len(obj(parts[0])) != 1 || str(obj(parts[0])["text"]) == "" {
					break
				}
				text.WriteString(str(obj(parts[0])["text"]))
			}
			if j > i+1 && j < len(contents) && obj(contents[j])["role"] == "user" {
				m.nodes[0].value = text.String()
				i = j - 1
			}
		}
		turns = append(turns, m)
	}
	r.transcript = turns
}

// GenerateContent requires one adjacent response group. Without IDs it pairs
// same-name parallel calls by position, never across turns.
func (r *request) geminiTurns() error {
	turns := r.transcript[:0]
	for i := 0; i < len(r.transcript); i++ {
		m := r.transcript[i]
		// Responses can emit more assistant items between a call and its result.
		if r.Source == responses && m.nodes[len(m.nodes)-1].kind == "call" {
			for i+1 < len(r.transcript) && r.transcript[i+1].role == "assistant" {
				i++
				m.nodes = append(m.nodes, r.transcript[i].nodes...)
			}
		}
		turns = append(turns, m)
		var calls []*node
		for j, n := range m.nodes {
			if n.kind == "result" {
				return unsupported(n.path)
			}
			if n.kind == "call" {
				calls = append(calls, &m.nodes[j])
			}
		}
		if len(calls) == 0 {
			continue
		}
		if i+1 == len(r.transcript) {
			return unsupported(calls[0].path)
		}
		i++
		next := r.transcript[i]
		for r.Target == gemini && len(next.nodes) < len(calls) && i+1 < len(r.transcript) && r.transcript[i+1].nodes[0].kind == "result" {
			i++
			next.nodes = append(next.nodes, r.transcript[i].nodes...)
		}
		if len(next.nodes) < len(calls) {
			return unsupported(next.path)
		}
		byID := map[string]node{}
		for j := range next.nodes {
			n := &next.nodes[j]
			if j >= len(calls) {
				if n.kind != "text" && !(r.Target == chat && n.kind == "media") {
					return unsupported(n.path)
				}
				continue
			}
			if n.kind != "result" {
				return unsupported(n.path)
			}
			if r.Source == gemini && n.callID == "" {
				c := calls[j]
				if c.callID != "" || c.name != n.name {
					return unsupported(n.path)
				}
				c.callID = "call_" + uuid.NewString()
				n.callID = c.callID
				r.lose(c.path+"/id", syntheticCallID)
			}
			byID[n.callID] = *n
		}
		for j, c := range calls {
			result, ok := byID[c.callID]
			if !ok || c.callID == "" || r.Source == gemini && result.name != c.name {
				return unsupported(c.path)
			}
			if r.Target == gemini {
				result.name = c.name
				next.nodes[j] = result
			}
		}
		turns = append(turns, next)
	}
	r.transcript = turns
	return nil
}

func geminiCall(id, name string, args any) object {
	return object{"functionCall": object{"id": id, "name": name, "args": args}}
}

func (r *request) geminiParts(nodes []node) ([]object, error) {
	parts := make([]object, 0, len(nodes))
	for _, n := range nodes {
		switch n.kind {
		case "reasoning":
			parts = append(parts, object{"thought": true, "text": n.value})
		case "media":
			parts = append(parts, n.media)
		case "text":
			parts = append(parts, object{"text": n.value})
		case "call":
			args, err := r.parseWire([]byte(n.value))
			if err != nil {
				return nil, unsupported(n.path + "/arguments")
			}
			parts = append(parts, geminiCall(n.callID, n.name, args))
		case "result":
			result, err := r.parseWire([]byte(n.value))
			if err != nil {
				result = object{"output": n.value}
				r.lose(n.path, "wrapped the original tool result string in functionResponse.response.output")
			}
			response := object{"id": n.callID, "name": n.name, "response": result}
			if n.blocks != nil {
				response["parts"] = n.blocks
			}
			parts = append(parts, object{"functionResponse": response})
		default:
			return nil, unsupported(n.path)
		}
	}
	return parts, nil
}

func (r *request) geminiHistoryPart(a object, path, role string) (node, error) {
	if r.Target != chat || role != "user" {
		return geminiFunction(a, path, role)
	}
	if a["inlineData"] != nil || a["inline_data"] != nil || a["fileData"] != nil || a["file_data"] != nil {
		media, err := geminiImage(a, path)
		return node{kind: "media", media: media, path: path}, err
	}
	key := geminiKey(a, "functionResponse", "function_response")
	f := obj(a[key])
	if f["parts"] == nil {
		return geminiFunction(a, path, role)
	}
	media := list(f["parts"])
	if media == nil {
		return node{}, unsupported(path + "/" + key + "/parts")
	}
	delete(f, "parts")
	n, err := geminiFunction(a, path, role)
	if err != nil || len(media) == 0 {
		return n, err
	}
	value := obj(f["response"])
	if text, ok := value["output"].(string); ok && len(value) == 1 {
		// An object-shaped string would be reparsed as the result itself on replay.
		if _, err := r.parseWire([]byte(text)); err != nil {
			n.value = text
			r.lose(n.path+"/response/output", "projected a single-key output object as tool result text")
		}
	}
	if n.value != "" {
		n.blocks = append(n.blocks, object{"type": "text", "text": n.value})
	}
	for i, raw := range media {
		part, err := geminiImage(obj(raw), index(n.path+"/parts", i))
		if err != nil {
			return n, err
		}
		n.blocks = append(n.blocks, part)
	}
	return n, nil
}
