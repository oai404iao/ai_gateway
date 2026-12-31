package quickjs

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strconv"
)

type descriptor struct {
	Type  string `json:"type"`
	Role  string `json:"role"`
	Index int    `json:"index"`
	Size  int    `json:"size"`
	Ref   int    `json:"ref"`
}

func (v *view) nodeCommand(cmd command) (string, error) {
	if cmd.Op == "nodes" {
		return v.nodes()
	}
	i, err := strconv.Atoi(cmd.Path)
	if err != nil || i < 0 {
		return "", errors.New("invalid node index")
	}
	if cmd.Op == "insert" {
		return "", v.insert(i, cmd.Value)
	}
	if i >= len(v.refs) || v.refs[i] == nil {
		return "", errors.New("not a text node")
	}
	x := v.refs[i]
	if cmd.Op == "readText" {
		return x.read(false)
	}
	b := jsontext.Value(cmd.Value)
	if b.Kind() != '"' || !b.IsValid() {
		return "", errors.New("node.text must be a string")
	}
	x.raw = b
	x.touch()
	return "", nil
}

func (v *view) messages() string {
	switch v.source {
	case "chat_completion", "anthropic_messages":
		return "messages"
	case "gemini_generate_content":
		return "contents"
	}
	return "input"
}

func (v *view) nodes() (string, error) {
	list := []descriptor{}
	add := func(role, kind string, x *value) {
		if len(v.refs) >= 8192 {
			panic(errors.New("node budget exceeded"))
		}
		d := descriptor{Role: role, Type: kind, Index: len(list), Ref: len(v.refs)}
		if x != nil {
			d.Size = len(x.raw)
		}
		list = append(list, d)
		v.refs = append(v.refs, x)
	}
	parts := func(role string, content *value) {
		if content.kind() == '"' {
			add(role, "text", content)
			return
		}
		if content.kind() != '[' {
			return
		}
		content.open()
		for _, part := range content.children {
			kind := part.get("type").text()
			text := part.get("text")
			if (kind == "text" || kind == "input_text" || kind == "output_text" || kind == "" && v.source == "gemini_generate_content") && text.kind() == '"' && part.get("thought").kind() != 't' && part.get("thoughtSignature") == nil && part.get("thought_signature") == nil && part.get("signature") == nil {
				add(role, "text", text)
				continue
			}
			if kind == "" {
				kind = "native"
			}
			if kind == "text" {
				kind = "signed_text"
			}
			add(role, kind, nil)
		}
	}
	switch v.source {
	case "anthropic_messages":
		parts("system", v.root.get("system"))
	case "gemini_generate_content":
		parts("system", v.root.get(v.root.alias("systemInstruction", "system_instruction"), "parts"))
	}
	input := v.root.get(v.messages())
	if input.kind() == '"' {
		parts("user", input)
	} else if input.kind() == '[' {
		input.open()
		for _, m := range input.children {
			role := m.get("role").text()
			kind := m.get("type").text()
			if role == "" && v.source == "gemini_generate_content" {
				role = "user"
			}
			if role == "model" {
				role = "assistant"
			}
			if kind != "" && kind != "message" || role == "tool" || role == "function" {
				if kind == "" {
					kind = "tool_result"
				}
				add(role, kind, nil)
				continue
			}
			if v.source == "gemini_generate_content" {
				parts(role, m.get("parts"))
			} else {
				parts(role, m.get("content"))
			}
			if m.get("tool_calls") != nil {
				add(role, "tool_call", nil)
			}
		}
	}
	b, err := json.Marshal(list)
	return string(b), err
}

func (v *view) insert(index int, raw string) error {
	var item struct {
		Role string  `json:"role"`
		Text *string `json:"text"`
	}
	if json.Unmarshal([]byte(raw), &item) != nil || item.Text == nil || !slices.Contains([]string{"system", "developer"}, item.Role) {
		return errors.New("expected a system or developer text instruction")
	}
	key := v.messages()
	messages := v.root.get(key)
	if v.source == "anthropic_messages" || v.source == "gemini_generate_content" {
		if item.Role != "system" || index != 0 {
			return errors.New("source requires leading system instruction")
		}
		parent := v.root
		key = "system"
		part := map[string]string{"type": "text", "text": *item.Text}
		if v.source == "gemini_generate_content" {
			name := parent.alias("systemInstruction", "system_instruction")
			if parent.get(name) == nil {
				if err := parent.put(name, rawValue([]byte(`{}`))); err != nil {
					return err
				}
			}
			parent = parent.get(name)
			key = "parts"
			delete(part, "type")
		}
		blocks := parent.get(key)
		if blocks == nil || blocks.kind() == '"' && key == "system" {
			a := rawValue([]byte(`[]`))
			a.open()
			if blocks != nil {
				old := rawValue([]byte(`{"type":"text"}`))
				_ = old.put("text", blocks)
				a.insert(0, old)
			}
			if err := parent.put(key, a); err != nil {
				return err
			}
			blocks = a
		}
		if blocks.kind() != '[' {
			return errors.New("expected system blocks")
		}
		blocks.open()
		b, _ := json.Marshal(part)
		blocks.insert(0, rawValue(b))
		return nil
	}
	if messages.kind() == '"' && key == "input" {
		user := rawValue([]byte(`{"role":"user"}`))
		_ = user.put("content", messages)
		messages = rawValue([]byte(`[]`))
		messages.insert(0, user)
		if err := v.root.put(key, messages); err != nil {
			return err
		}
	}
	if messages.kind() != '[' {
		return errors.New("expected message list")
	}
	messages.open()
	if index > len(messages.children) {
		return errors.New("invalid message index")
	}
	b, _ := json.Marshal(map[string]string{"role": item.Role, "content": *item.Text})
	messages.insert(index, rawValue(b))
	return nil
}
