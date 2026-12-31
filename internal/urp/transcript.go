package urp

import (
	"encoding/json"
	"strings"
)

type message struct {
	role, path string
	nodes      []node
}
type node struct {
	kind, value, path, callID, name string
	media                           object
	blocks                          []object
}

func (r *request) decodeTranscript(m object) error {
	key, system := "messages", ""
	switch r.Source {
	case responses:
		key, system = "input", "instructions"
	case messages:
		system = "system"
	case gemini:
		key, system = "contents", "systemInstruction"
		if m["system_instruction"] != nil {
			if m[system] != nil {
				return unsupported("/system_instruction")
			}
			system = "system_instruction"
		}
	}
	if system != "" && m[system] != nil {
		v := m[system]
		p := "/" + system
		if r.Source == gemini {
			if err := fields(obj(v), p, "parts", "role"); err != nil {
				return err
			}
			v = obj(v)["parts"]
			p += "/parts"
		}
		ns, err := r.parts(v, p, "system")
		if err != nil {
			return err
		}
		r.instructions = ns
	}
	if s, ok := m[key].(string); ok && r.Source == responses {
		r.transcript = []message{{role: "user", path: "/input", nodes: []node{{kind: "text", value: s, path: "/input"}}}}
		return nil
	}
	if list(m[key]) == nil {
		return unsupported("/" + key)
	}
	for i, v := range list(m[key]) {
		p := index("/"+key, i)
		a := obj(v)
		role := str(a["role"])
		body := a["content"]
		partKey := "content"
		switch r.Source {
		case responses:
			switch a["type"] {
			case "reasoning":
				n, err := r.responseReasoning(a, p)
				if err != nil {
					return err
				}
				r.transcript = append(r.transcript, message{"assistant", p, []node{n}})
				continue
			case "function_call", "function_call_output":
				n := node{path: p, callID: str(a["call_id"])}
				k := "arguments"
				role = "assistant"
				keys := []string{"type", "call_id", "name", "arguments", "id", "status"}
				n.kind = "call"
				n.name = str(a["name"])
				if a["type"] == "function_call_output" {
					n.kind = "result"
					role = "user"
					k = "output"
					keys = []string{"type", "call_id", "output", "id", "status"}
				}
				if r.Target == chat && n.kind == "call" {
					dropNull(a, "parsed_arguments")
				}
				if err := fields(a, p, keys...); err != nil {
					return err
				}
				if n.kind == "result" && r.Target == chat {
					if err := r.resultContent(&n, a[k], p+"/"+k); err != nil {
						return err
					}
				} else {
					value, ok := a[k].(string)
					if !ok {
						return unsupported(p + "/" + k)
					}
					n.value = value
				}
				if err := r.itemMetadata(a, p); err != nil {
					return err
				}
				// Responses separates adjacent function calls into items; Chat groups them in one assistant turn.
				if n.kind == "call" && len(r.transcript) > 0 && r.transcript[len(r.transcript)-1].role == "assistant" {
					last := &r.transcript[len(r.transcript)-1]
					last.nodes = append(last.nodes, n)
				} else {
					r.transcript = append(r.transcript, message{role, p, []node{n}})
				}
				continue
			case nil, "message":
				if err := fields(a, p, "role", "type", "content", "id", "status"); err != nil {
					return err
				}
				if err := r.itemMetadata(a, p); err != nil {
					return err
				}
			default:
				return unsupported(p + "/type")
			}
		case chat:
			if role == "assistant" {
				ns, err := r.chatAssistant(a, p)
				if err != nil {
					return err
				}
				r.transcript = append(r.transcript, message{role, p, ns})
				continue
			}
			if role == "tool" {
				if err := fields(a, p, "role", "content", "tool_call_id"); err != nil {
					return err
				}
				n := node{kind: "result", callID: str(a["tool_call_id"]), path: p}
				if err := r.resultContent(&n, body, p+"/content"); err != nil {
					return err
				}
				if r.Target == messages && len(r.transcript) > 0 && r.transcript[len(r.transcript)-1].nodes[0].kind == "result" {
					last := &r.transcript[len(r.transcript)-1]
					last.nodes = append(last.nodes, n)
				} else {
					r.transcript = append(r.transcript, message{"user", p, []node{n}})
				}
				continue
			}
			fallthrough
		case messages:
			if err := fields(a, p, "role", "content"); err != nil {
				return err
			}
		case gemini:
			if err := fields(a, p, "role", "parts"); err != nil {
				return err
			}
			if role == "model" {
				role = "assistant"
			} else if role == "" || role == "function" {
				role = "user"
			}
			body = a["parts"]
			partKey = "parts"
		}
		if role != "user" && role != "assistant" && !(openAI(r.Source) && (role == "developer" || role == "system")) {
			return unsupported(p + "/role")
		}
		ns, err := r.parts(body, p+"/"+partKey, role)
		if err != nil {
			return err
		}
		if r.Source == gemini && a["role"] == "function" {
			for _, n := range ns {
				if n.kind != "result" {
					return unsupported(n.path)
				}
			}
		}
		if r.Target == chat && role == "assistant" && len(r.transcript) > 0 {
			last := &r.transcript[len(r.transcript)-1]
			// The Gemini SDK stores streamed thoughts, text and calls as individual model frames.
			frames := r.Source == gemini && (ns[0].kind != "reasoning" || last.nodes[len(last.nodes)-1].kind == "reasoning")
			if last.nodes[0].kind == "reasoning" && (r.Source == responses && len(last.nodes) == 1 || frames) {
				last.nodes = append(last.nodes, ns...)
				continue
			}
		}
		r.transcript = append(r.transcript, message{role, p, ns})
	}
	if r.Source == gemini && r.Target == responses && r.Stream {
		r.joinGeminiTextFrames(list(m[key]))
	}
	if r.Source == gemini || r.Target == gemini {
		if err := r.geminiTurns(); err != nil {
			return err
		}
	}
	return r.checkCalls()
}

func (r *request) itemMetadata(a object, p string) error {
	if a["status"] != nil && a["status"] != "completed" {
		return unsupported(p + "/status")
	}
	if a["id"] != nil {
		r.lose(p+"/id", "native item ID, not the tool call ID")
	}
	return nil
}

func (r *request) parts(v any, p, role string) ([]node, error) {
	if s, ok := v.(string); ok {
		return []node{{kind: "text", value: s, path: p}}, nil
	}
	if len(list(v)) == 0 {
		return nil, unsupported(p)
	}
	var ns []node
	for j, part := range list(v) {
		a := obj(part)
		q := index(p, j)
		if r.Source == gemini && r.Target == chat && a["thought"] == false {
			delete(a, "thought")
		}
		if r.Source == gemini && a["text"] == nil {
			n, err := r.geminiHistoryPart(a, q, role)
			if err != nil {
				return nil, err
			}
			ns = append(ns, n)
			continue
		}
		n := node{path: q}
		switch a["type"] {
		case nil, "text", "input_text", "output_text":
			if a["type"] == nil && r.Source != gemini {
				return nil, unsupported(q + "/type")
			}
			n.kind = "text"
			if r.Source == gemini && r.Target == chat && role == "assistant" && a["thought"] == true {
				n.kind = "reasoning"
				delete(a, "thought")
			}
			if r.Target == chat && r.Source == responses && a["type"] == "output_text" {
				dropNull(a, "parsed")
			}
			if err := fields(a, q, "type", "text", "annotations", "logprobs"); err != nil {
				return nil, err
			}
			for _, k := range []string{"annotations", "logprobs"} {
				if a[k] != nil && (list(a[k]) == nil || len(list(a[k])) > 0) {
					return nil, unsupported(q + "/" + k)
				}
			}
			text, ok := a["text"].(string)
			if !ok {
				return nil, unsupported(q + "/text")
			}
			n.value = text
		case "image_url", "input_image", "image", "file", "input_file":
			media, err := r.mediaPart(a, q, role)
			if err != nil {
				return nil, err
			}
			n.kind, n.media = "media", media
		case "thinking":
			if r.Source != messages || r.Target != chat || role != "assistant" {
				return nil, unsupported(q)
			}
			if err := fields(a, q, "type", "thinking"); err != nil {
				return nil, err
			}
			text, ok := a["thinking"].(string)
			if !ok {
				return nil, unsupported(q + "/thinking")
			}
			n.kind, n.value = "reasoning", text
		case "tool_use":
			if r.Source != messages || role != "assistant" || obj(a["input"]) == nil {
				return nil, unsupported(q)
			}
			if err := fields(a, q, "type", "id", "name", "input"); err != nil {
				return nil, err
			}
			args, err := json.Marshal(a["input"])
			if err != nil {
				return nil, err
			}
			n.kind, n.callID, n.name, n.value = "call", str(a["id"]), str(a["name"]), string(args)
		case "tool_result":
			if r.Source != messages || role != "user" {
				return nil, unsupported(q)
			}
			if err := fields(a, q, "type", "tool_use_id", "content", "is_error"); err != nil {
				return nil, err
			}
			if a["is_error"] == true {
				return nil, unsupported(q + "/is_error")
			}
			if r.Target == chat {
				n.kind, n.callID = "result", str(a["tool_use_id"])
				if err := r.resultContent(&n, a["content"], q+"/content"); err != nil {
					return nil, err
				}
				break
			}
			text, ok := a["content"].(string)
			if !ok {
				parts := list(a["content"])
				if len(parts) != 1 || obj(parts[0])["type"] != "text" {
					return nil, unsupported(q + "/content")
				}
				t := obj(parts[0])
				if err := fields(t, q+"/content/0", "type", "text"); err != nil {
					return nil, err
				}
				text, ok = t["text"].(string)
				if !ok {
					return nil, unsupported(q + "/content/0/text")
				}
			}
			n.kind, n.callID, n.value = "result", str(a["tool_use_id"]), text
		case "refusal":
			if !openAI(r.Target) || role != "assistant" {
				return nil, unsupported(q)
			}
			if err := fields(a, q, "type", "refusal"); err != nil {
				return nil, err
			}
			n.kind, n.value = "refusal", str(a["refusal"])
		default:
			return nil, unsupported(q + "/type")
		}
		ns = append(ns, n)
	}
	return ns, nil
}

func (r *request) encodeTranscript() error {
	var items []object
	if len(r.instructions) > 0 {
		switch r.Target {
		case responses:
			if len(r.instructions) != 1 || r.instructions[0].kind != "text" {
				return unsupported(r.instructions[0].path)
			}
			r.out["instructions"] = r.instructions[0].value
		case chat:
			r.transcript = append([]message{{role: "system", nodes: r.instructions}}, r.transcript...)
		case messages:
			r.out["system"] = textParts(r.instructions, false)
		case gemini:
			r.out["systemInstruction"] = object{"parts": textParts(r.instructions, true)}
		}
	} else if r.Provider == "codex" {
		r.out["instructions"] = ""
	}
	for i, m := range r.transcript {
		if !openAI(r.Target) && (m.role == "system" || m.role == "developer") {
			if m.role != "system" || i != 0 || len(r.instructions) > 0 {
				return unsupported(m.path + "/role")
			}
			if r.Target == messages {
				r.out["system"] = textParts(m.nodes, false)
			} else {
				r.out["systemInstruction"] = object{"parts": textParts(m.nodes, true)}
			}
			continue
		}
		switch r.Target {
		case gemini:
			role := m.role
			if role == "assistant" {
				role = "model"
			}
			parts, err := r.geminiParts(m.nodes)
			if err != nil {
				return err
			}
			items = append(items, object{"role": role, "parts": parts})
		case messages:
			var parts []object
			for _, n := range m.nodes {
				switch n.kind {
				case "reasoning":
					parts = append(parts, object{"type": "thinking", "thinking": n.value})
				case "media":
					parts = append(parts, n.media)
				case "text":
					parts = append(parts, object{"type": "text", "text": n.value})
				case "call":
					a, err := parse([]byte(n.value))
					if err != nil {
						return unsupported(n.path + "/arguments")
					}
					parts = append(parts, object{"type": "tool_use", "id": n.callID, "name": n.name, "input": a})
				case "result":
					parts = append(parts, object{"type": "tool_result", "tool_use_id": n.callID, "content": n.result()})
				default:
					return unsupported(n.path)
				}
			}
			items = append(items, object{"role": m.role, "content": parts})
		default:
			out, err := r.openAIItems(m)
			if err != nil {
				return err
			}
			items = append(items, out...)
		}
	}
	if items == nil {
		items = []object{}
	}
	key := "messages"
	if r.Target == responses {
		key = "input"
	} else if r.Target == gemini {
		key = "contents"
	}
	r.out[key] = items
	return nil
}

func textParts(ns []node, google bool) []object {
	var a []object
	for _, n := range ns {
		p := object{"text": n.value}
		if !google {
			p["type"] = "text"
		}
		a = append(a, p)
	}
	return a
}

func (r *request) openAIItems(m message) ([]object, error) {
	var items, parts, calls []object
	var reasoning strings.Builder
	hasReasoning := false
	flush := func() {
		if len(parts) == 0 && len(calls) == 0 && !hasReasoning {
			return
		}
		a := object{"role": m.role, "content": parts}
		if r.Target == responses {
			a["type"] = "message"
		} else {
			a["content"] = chatContent(m.role, parts)
			if hasReasoning {
				a["reasoning_content"] = reasoning.String()
				if len(parts) == 0 && len(calls) == 0 {
					a["content"] = ""
				}
			}
			if len(calls) > 0 {
				a["tool_calls"] = calls
			}
		}
		items = append(items, a)
		parts = nil
		calls = nil
	}
	for _, n := range m.nodes {
		switch n.kind {
		case "reasoning":
			if len(calls) > 0 || len(parts) > 0 {
				return nil, unsupported(n.path)
			}
			if r.Target == responses {
				items = append(items, object{"type": "reasoning", "summary": []object{}, "content": []object{{"type": "reasoning_text", "text": n.value}}})
			} else {
				hasReasoning = true
				reasoning.WriteString(n.value)
			}
		case "text":
			if len(calls) > 0 {
				return nil, unsupported(n.path)
			}
			kind := "text"
			if r.Target == responses {
				kind = "input_text"
				if m.role == "assistant" {
					kind = "output_text"
				}
			}
			parts = append(parts, object{"type": kind, "text": n.value})
		case "media":
			parts = append(parts, n.media)
		case "refusal":
			parts = append(parts, object{"type": "refusal", "refusal": n.value})
		case "call":
			if r.Target == responses {
				flush()
				items = append(items, object{"type": "function_call", "call_id": n.callID, "name": n.name, "arguments": n.value})
			} else {
				calls = append(calls, chatCall(n.callID, n.name, n.value))
			}
		case "result":
			flush()
			if r.Target == responses {
				items = append(items, object{"type": "function_call_output", "call_id": n.callID, "output": n.result()})
			} else {
				items = append(items, object{"role": "tool", "tool_call_id": n.callID, "content": n.result()})
			}
		}
	}
	flush()
	return items, nil
}

func chatCall(id, name, args string) object {
	return object{"id": id, "type": "function", "function": object{"name": name, "arguments": args}}
}
