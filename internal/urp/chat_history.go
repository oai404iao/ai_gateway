package urp

import (
	"encoding/json"
	"strconv"
	"strings"
)

func dropNull(m object, keys ...string) {
	for _, key := range keys {
		if m[key] == nil {
			delete(m, key)
		}
	}
}

func (r *request) responseReasoning(a object, p string) (node, error) {
	n := node{kind: "reasoning", path: p}
	if r.Target != chat {
		return n, unsupported(p + "/type")
	}
	if err := fields(a, p, "type", "id", "status", "summary", "content", "encrypted_content"); err != nil {
		return n, err
	}
	if a["encrypted_content"] != nil {
		return n, unsupported(p + "/encrypted_content")
	}
	if s := a["summary"]; s != nil && (list(s) == nil || len(list(s)) > 0) {
		return n, unsupported(p + "/summary")
	}
	if len(list(a["content"])) == 0 {
		return n, unsupported(p + "/content")
	}
	var text strings.Builder
	for i, part := range list(a["content"]) {
		b, q := obj(part), index(p+"/content", i)
		if err := fields(b, q, "type", "text"); err != nil {
			return n, err
		}
		v, ok := b["text"].(string)
		if !ok || b["type"] != "reasoning_text" {
			return n, unsupported(q)
		}
		text.WriteString(v)
	}
	n.value = text.String()
	return n, r.itemMetadata(a, p)
}

func (r *request) chatAssistant(a object, p string) ([]node, error) {
	dropNull(a, "annotations", "audio", "function_call", "parsed")
	if annotations := list(a["annotations"]); annotations != nil && len(annotations) == 0 {
		delete(a, "annotations")
	}
	if err := fields(a, p, "role", "content", "tool_calls", "refusal", "reasoning_content"); err != nil {
		return nil, err
	}
	var ns []node
	if a["reasoning_content"] != nil {
		value, ok := a["reasoning_content"].(string)
		if !ok || r.Provider == "codex" {
			return nil, unsupported(p + "/reasoning_content")
		}
		ns = append(ns, node{kind: "reasoning", value: value, path: p + "/reasoning_content"})
	}
	body := a["content"]
	empty := body == "" && (len(ns) > 0 || len(list(a["tool_calls"])) > 0)
	if body != nil && !empty {
		parts, err := r.parts(body, p+"/content", "assistant")
		if err != nil {
			return nil, err
		}
		ns = append(ns, parts...)
	}
	if a["refusal"] != nil {
		ns = append(ns, node{kind: "refusal", value: str(a["refusal"]), path: p + "/refusal"})
	}
	if a["tool_calls"] != nil && list(a["tool_calls"]) == nil {
		return nil, unsupported(p + "/tool_calls")
	}
	for j, v := range list(a["tool_calls"]) {
		t := obj(v)
		q := index(p+"/tool_calls", j)
		if t["index"] != nil && t["index"] != json.Number(strconv.Itoa(j)) {
			return nil, unsupported(q + "/index")
		}
		if err := fields(t, q, "type", "id", "function", "index"); err != nil {
			return nil, err
		}
		if t["type"] != "function" {
			return nil, unsupported(q + "/type")
		}
		f := obj(t["function"])
		dropNull(f, "parsed_arguments")
		if err := fields(f, q+"/function", "name", "arguments"); err != nil {
			return nil, err
		}
		args, ok := f["arguments"].(string)
		if !ok {
			return nil, unsupported(q + "/function/arguments")
		}
		ns = append(ns, node{kind: "call", callID: str(t["id"]), name: str(f["name"]), value: args, path: q})
	}
	if len(ns) == 0 {
		return nil, unsupported(p + "/content")
	}
	return ns, nil
}

func chatContent(role string, parts []object) any {
	if len(parts) == 1 && parts[0]["type"] == "text" {
		return parts[0]["text"]
	}
	if len(parts) < 2 || role != "assistant" {
		return parts
	}
	var text strings.Builder
	for _, part := range parts {
		if part["type"] != "text" {
			return parts
		}
		text.WriteString(str(part["text"]))
	}
	return text.String()
}
