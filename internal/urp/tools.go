package urp

import "fmt"

func (r *request) tools(m object) error {
	if m["tools"] != nil {
		declarations := list(m["tools"])
		if declarations == nil {
			return unsupported("/tools")
		}
		if r.Source == gemini {
			var err error
			declarations, err = geminiDeclarations(declarations)
			if err != nil {
				return err
			}
		}
		var tools []object
		for i, v := range declarations {
			p := index("/tools", i)
			t := obj(v)
			if r.Source != messages && t["type"] != "function" {
				return unsupported(p + "/type")
			}
			if r.Source == chat {
				if err := fields(t, p, "type", "function"); err != nil {
					return err
				}
				t = obj(t["function"])
				p += "/function"
			}
			if r.Source == messages {
				if err := fields(t, p, "name", "description", "input_schema", "strict"); err != nil {
					return err
				}
				t["parameters"] = t["input_schema"]
				delete(t, "input_schema")
			} else if err := fields(t, p, "type", "name", "description", "parameters", "strict"); err != nil {
				return err
			}
			if str(t["name"]) == "" {
				return unsupported(p + "/name")
			}
			delete(t, "type")
			switch r.Target {
			case gemini:
				if t["strict"] != nil && t["strict"] != false {
					return unsupported(p + "/strict")
				}
				delete(t, "strict")
				if t["parameters"] != nil {
					if obj(t["parameters"]) == nil {
						return unsupported(p + "/parameters")
					}
					t["parametersJsonSchema"] = t["parameters"]
				}
				delete(t, "parameters")
			case chat:
				t = object{"type": "function", "function": t}
			case responses:
				t["type"] = "function"
				if t["strict"] == nil {
					t["strict"] = false
				}
			case messages:
				if t["parameters"] == nil {
					t["parameters"] = object{"type": "object", "properties": object{}}
				}
				t["input_schema"] = t["parameters"]
				delete(t, "parameters")
			}
			tools = append(tools, t)
		}
		if len(tools) > 0 {
			if r.Target == gemini {
				tools = []object{{"functionDeclarations": tools}}
			}
			r.out["tools"] = tools
		}
	}
	choice := m["tool_choice"]
	if r.Source == gemini {
		var err error
		choice, err = geminiChoice(m)
		if err != nil {
			return err
		}
	}
	parallel := m["parallel_tool_calls"]
	if choice == nil && parallel == nil {
		return nil
	}
	mode, name := str(choice), ""
	if c := obj(choice); c != nil {
		switch r.Source {
		case messages:
			if err := fields(c, "/tool_choice", "type", "name", "disable_parallel_tool_use"); err != nil {
				return err
			}
			mode = str(c["type"])
			if mode == "any" {
				mode = "required"
			}
			if mode == "tool" {
				mode = "function"
				name = str(c["name"])
			} else if c["name"] != nil {
				return unsupported("/tool_choice/name")
			}
			if v, ok := c["disable_parallel_tool_use"].(bool); ok {
				parallel = !v
			} else if r.Target == gemini && c["disable_parallel_tool_use"] != nil {
				return unsupported("/tool_choice/disable_parallel_tool_use")
			}
		case chat:
			if err := fields(c, "/tool_choice", "type", "function"); err != nil {
				return err
			}
			f := obj(c["function"])
			if err := fields(f, "/tool_choice/function", "name"); err != nil {
				return err
			}
			mode = str(c["type"])
			name = str(f["name"])
		case responses, gemini:
			if err := fields(c, "/tool_choice", "type", "name"); err != nil {
				return err
			}
			mode = str(c["type"])
			name = str(c["name"])
		}
	}
	if mode == "function" && name == "" || mode != "function" && name != "" {
		return unsupported("/tool_choice/name")
	}
	if choice != nil && mode != "function" && mode != "auto" && mode != "none" && mode != "required" {
		return unsupported("/tool_choice")
	}
	if r.Target == gemini {
		if parallel != nil && parallel != true {
			if r.Source == messages {
				return unsupported("/tool_choice/disable_parallel_tool_use")
			}
			return unsupported("/parallel_tool_calls")
		}
		if mode != "" {
			cfg := object{"mode": map[string]string{"auto": "AUTO", "none": "NONE", "function": "ANY", "required": "ANY"}[mode]}
			if name != "" {
				cfg["allowedFunctionNames"] = []string{name}
			}
			r.out["toolConfig"] = object{"functionCallingConfig": cfg}
		}
		return nil
	}
	if r.Target == messages {
		if mode == "" {
			mode = "auto"
		}
		if mode == "required" {
			mode = "any"
		}
		v := object{"type": mode}
		if name != "" {
			v["type"] = "tool"
			v["name"] = name
		}
		if b, ok := parallel.(bool); ok {
			v["disable_parallel_tool_use"] = !b
		}
		r.out["tool_choice"] = v
		return nil
	}
	if parallel != nil {
		r.out["parallel_tool_calls"] = parallel
	}
	if name != "" {
		c := object{"type": "function"}
		if r.Target == chat {
			c["function"] = object{"name": name}
		} else {
			c["name"] = name
		}
		r.out["tool_choice"] = c
	} else if mode != "" {
		r.out["tool_choice"] = mode
	}
	return nil
}

func (r *request) checkCalls() error {
	calls := map[string]bool{}
	for _, m := range r.transcript {
		for _, n := range m.nodes {
			switch n.kind {
			case "call":
				if n.callID == "" || n.name == "" {
					return unsupported(n.path)
				}
				if _, exists := calls[n.callID]; exists {
					return &Unsupported{n.path, "duplicate call ID"}
				}
				calls[n.callID] = true
			case "result":
				if !calls[n.callID] {
					return &Unsupported{n.path, fmt.Sprintf("unmatched tool result %q", n.callID)}
				}
				calls[n.callID] = false
			}
		}
	}
	return nil
}

func toolHistory(op string, items []any) []any {
	var calls []any
	for i, item := range items {
		m := obj(item)
		switch op {
		case gemini:
			for j, part := range list(m["parts"]) {
				p := obj(part)
				if p["functionCall"] != nil || p["functionResponse"] != nil || p["function_call"] != nil || p["function_response"] != nil {
					calls = append(calls, i, j, m["role"], part)
				}
			}
		case responses:
			if m["type"] == "function_call" || m["type"] == "function_call_output" {
				calls = append(calls, item)
			}
		case chat:
			if m["role"] == "tool" {
				calls = append(calls, item)
			} else if m["role"] == "assistant" {
				calls = append(calls, list(m["tool_calls"])...)
			}
		case messages:
			for _, part := range list(m["content"]) {
				if kind := obj(part)["type"]; kind == "tool_use" || kind == "tool_result" {
					calls = append(calls, m["role"], part)
				}
			}
		}
	}
	return calls
}
