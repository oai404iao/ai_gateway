package continuation

import (
	"crypto/sha256"
	"hash"
	"io"
	"strings"
)

type output struct {
	kind                             string
	id, call, name, namespace, phase Digest
	exact, alt, restored, backfill   Digest
	addedCipher                      Digest
	added, done                      bool
	parts                            map[partKey]*fragment
	converted                        *convertedItem
}

type partKey struct {
	kind  string
	index int
}

type fragment struct {
	delta hash.Hash
	done  Digest
}

func (f *fragment) append(s string) bool {
	if f.done != (Digest{}) {
		return false
	}
	if f.delta == nil {
		f.delta = sha256.New()
	}
	io.WriteString(f.delta, s)
	return true
}

func (f *fragment) matches(s string) bool {
	d := sha256.Sum256([]byte(s))
	return (f.done == (Digest{}) || f.done == d) && (f.delta == nil || Digest(f.delta.Sum(nil)) == d)
}

func bind(d *Digest, field any) bool {
	if field == nil {
		return true
	}
	s, ok := field.(string)
	if !ok || !validID(s) {
		return false
	}
	v := sha256.Sum256([]byte(s))
	if *d != (Digest{}) && v != *d {
		return false
	}
	*d = v
	return true
}

func (o *output) observe(r *Recorder, m object, kind string) bool {
	if o.done || !bind(&o.id, m["item_id"]) || !bind(&o.call, m["call_id"]) || !bind(&o.name, m["name"]) {
		return false
	}
	switch kind {
	case "response.output_item.added", "response.output_item.done":
		item, _ := m["item"].(object)
		typ := text(item, "type")
		if o.kind != "" && o.kind != typ {
			return false
		}
		o.kind = typ
		if !bind(&o.id, item["id"]) || !bind(&o.call, item["call_id"]) || !bind(&o.name, item["name"]) || !bind(&o.phase, item["phase"]) || !bind(&o.namespace, item["namespace"]) {
			return false
		}
		if kind == "response.output_item.added" {
			if o.added {
				return false
			}
			o.added = true
			if cipher := text(item, "encrypted_content"); cipher != "" {
				o.addedCipher = sha256.Sum256([]byte(cipher))
			}
			for _, field := range []string{"content", "summary"} {
				if parts, ok := item[field].([]any); item[field] != nil && (!ok || len(parts) > 0) {
					return false
				}
			}
			return (item["arguments"] == nil || item["arguments"] == "") && (item["input"] == nil || item["input"] == "")
		}
		if o.id != (Digest{}) && item["id"] == nil || o.phase != (Digest{}) && item["phase"] == nil || o.namespace != (Digest{}) && item["namespace"] == nil || item["status"] != nil && item["status"] != "completed" {
			return false
		}
		if o.addedCipher != (Digest{}) && sha256.Sum256([]byte(text(item, "encrypted_content"))) != o.addedCipher {
			return false
		}
		switch typ {
		case "message":
			contents, _ := item["content"].([]any)
			if item["role"] != "assistant" || len(contents) == 0 {
				return false
			}
		case "function_call", "custom_tool_call":
			field := "arguments"
			if typ == "custom_tool_call" {
				field = "input"
			}
			if _, ok := item[field].(string); !ok || item["name"] == nil || item["call_id"] == nil {
				return false
			}
		}
		for k, p := range o.parts {
			value, ok := k.get(item)
			if !ok || !p.matches(value) {
				return false
			}
		}
		o.done = true
		o.exact = strict(item)
		return true
	case "response.content_part.added", "response.reasoning_summary_part.added":
		part, _ := m["part"].(object)
		return part != nil && (part["text"] == nil || part["text"] == "")
	case "response.content_part.done", "response.reasoning_summary_part.done":
		part, _ := m["part"].(object)
		if part == nil {
			return false
		}
		key := partKey{text(part, "type"), index(m, "content_index")}
		if key.kind != "output_text" && key.kind != "reasoning_text" && key.kind != "summary_text" {
			return false
		}
		if kind == "response.reasoning_summary_part.done" {
			key.index = index(m, "summary_index")
		}
		return o.fragment(r, key, part["text"], false, true)
	}
	key := partKey{index: index(m, "content_index")}
	field := "text"
	switch kind {
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		key = partKey{"arguments", 0}
		field = "arguments"
	case "response.custom_tool_call_input.delta", "response.custom_tool_call_input.done":
		key = partKey{"input", 0}
		field = "input"
	case "response.output_text.delta", "response.output_text.done":
		key.kind = "output_text"
	case "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done":
		key = partKey{"summary_text", index(m, "summary_index")}
	case "response.reasoning_text.delta", "response.reasoning_text.done":
		key.kind = "reasoning_text"
	case "response.refusal.delta", "response.refusal.done":
		key.kind = "refusal"
		field = "refusal"
	default:
		return false
	}
	delta := strings.HasSuffix(kind, ".delta")
	if delta {
		field = "delta"
	}
	return o.fragment(r, key, m[field], delta, false)
}

// Pi fills an absent reasoning signature from the terminal item with the same
// ID. Removing only that field must recover the entire original done item.
func (o *output) backfillReasoning(item object) bool {
	cipher := text(item, "encrypted_content")
	if cipher == "" || o.id == (Digest{}) {
		return false
	}
	delete(item, "encrypted_content")
	match := strict(item) == o.exact
	if !match {
		item["encrypted_content"] = nil
		match = strict(item) == o.exact
	}
	item["encrypted_content"] = cipher
	if match {
		o.backfill = sha256.Sum256([]byte(cipher))
	}
	return match
}

func (o *output) fragment(r *Recorder, key partKey, value any, delta, partDone bool) bool {
	s, ok := value.(string)
	if !ok || key.index < 0 {
		return false
	}
	if o.parts == nil {
		o.parts = make(map[partKey]*fragment)
	}
	f := o.parts[key]
	if f == nil {
		if !r.reserve(512) {
			return false
		}
		f = &fragment{}
		o.parts[key] = f
	}
	if delta {
		return f.append(s)
	}
	if f.done != (Digest{}) && !partDone || !f.matches(s) {
		return false
	}
	f.done = sha256.Sum256([]byte(s))
	return true
}

func (k partKey) get(m object) (string, bool) {
	field := "content"
	switch k.kind {
	case "arguments":
		s, ok := m["arguments"].(string)
		return s, ok && m["type"] == "function_call"
	case "input":
		s, ok := m["input"].(string)
		return s, ok && m["type"] == "custom_tool_call"
	case "summary_text":
		field = "summary"
	}
	list, _ := m[field].([]any)
	if k.index >= len(list) {
		return "", false
	}
	part, _ := list[k.index].(object)
	name := "text"
	if k.kind == "refusal" {
		name = "refusal"
	}
	s, ok := part[name].(string)
	return s, ok && part["type"] == k.kind
}
