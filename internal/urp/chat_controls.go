package urp

import (
	"encoding/json"
	"strings"
)

// Only known nullable options can be treated as absent.
func omitNullControls(m object, keys ...string) {
	for _, k := range keys {
		if m[k] == nil {
			delete(m, k)
		}
	}
}

func omitChatDefaults(m object) {
	omitNullControls(m, "audio", "enable_thinking", "functions", "function_call", "logit_bias", "logprobs", "modalities",
		"moderation", "prediction", "seed", "top_logprobs", "user_id", "web_search_options",
		"frequency_penalty", "presence_penalty")
	if m["logprobs"] == false {
		delete(m, "logprobs")
	}
	if modes := list(m["modalities"]); len(modes) == 1 && modes[0] == "text" {
		delete(m, "modalities")
	}
	for _, k := range []string{"frequency_penalty", "presence_penalty"} {
		if n, ok := m[k].(json.Number); ok {
			if v, err := n.Float64(); err == nil && v == 0 {
				delete(m, k)
			}
		}
	}
}

func (r *request) chatControls(cfg, dest object) error {
	switch r.Source {
	case chat:
		if err := r.fromChatThinking(cfg, dest); err != nil {
			return err
		}
		return r.textControls(cfg, dest)
	case responses:
		if err := toChatEffort(cfg["reasoning"], "/reasoning", dest, "summary", "generate_summary"); err != nil {
			return err
		}
		return r.textControls(cfg, dest)
	case messages:
		if err := toChatEffort(cfg["output_config"], "/output_config", dest, "format"); err != nil {
			return err
		}
		if cfg["thinking"] != nil {
			t := obj(cfg["thinking"])
			omitNullControls(t, "display", "budget_tokens")
			if err := fields(t, "/thinking", "type"); err != nil {
				return err
			}
			switch t["type"] {
			case "enabled", "adaptive":
				dest["thinking"] = object{"type": "enabled"}
			case "disabled":
				dest["thinking"] = object{"type": "disabled"}
			default:
				return unsupported("/thinking/type")
			}
		}
	case gemini:
		return geminiToChatControls(cfg, dest)
	}
	return nil
}

func toChatEffort(value any, path string, dest object, nullable ...string) error {
	if value == nil {
		return nil
	}
	cfg := obj(value)
	omitNullControls(cfg, nullable...)
	if err := fields(cfg, path, "effort"); err != nil {
		return err
	}
	if cfg["effort"] != nil {
		if str(cfg["effort"]) == "" {
			return unsupported(path + "/effort")
		}
		dest["reasoning_effort"] = cfg["effort"]
	}
	return nil
}

func (r *request) fromChatThinking(m, dest object) error {
	effort := str(m["reasoning_effort"])
	if m["reasoning_effort"] != nil && effort == "" {
		return unsupported("/reasoning_effort")
	}
	if m["thinking"] != nil {
		t := obj(m["thinking"])
		if err := fields(t, "/thinking", "type"); err != nil {
			return err
		}
		switch t["type"] {
		case "disabled":
			if effort != "" && effort != "none" {
				r.lose("/reasoning_effort", "thinking.type disabled overrides effort")
			}
			effort = "none"
		case "enabled":
			if effort == "none" || effort == "" {
				effort = "high"
				r.lose("/reasoning_effort", "using DeepSeek default high for explicitly enabled thinking")
			}
		default:
			return unsupported("/thinking/type")
		}
	}
	if effort == "" {
		return nil
	}
	switch r.Target {
	case responses:
		dest["reasoning"] = object{"effort": effort}
	case messages:
		if effort == "none" {
			dest["thinking"] = object{"type": "disabled"}
			return nil
		}
		switch effort {
		case "low", "medium", "high", "xhigh", "max":
		case "minimal":
			effort = "low"
		case "ultra":
			effort = "max"
		default:
			return unsupported("/reasoning_effort")
		}
		dest["thinking"] = object{"type": "adaptive"}
		dest["output_config"] = object{"effort": effort}
	case gemini:
		if effort == "none" {
			dest["thinkingConfig"] = object{"thinkingBudget": 0}
			return nil
		}
		if !geminiLevel(effort) {
			return unsupported("/reasoning_effort")
		}
		dest["thinkingConfig"] = object{"thinkingLevel": strings.ToUpper(effort)}
	}
	return nil
}

func geminiLevel(effort string) bool {
	switch effort {
	case "minimal", "low", "medium", "high", "xhigh":
		return true
	}
	return false
}

func geminiToChatControls(cfg, dest object) error {
	mime := geminiKey(cfg, "responseMimeType", "response_mime_type")
	switch cfg[mime] {
	case nil:
	case "text/plain":
		dest["response_format"] = object{"type": "text"}
	case "application/json":
		dest["response_format"] = object{"type": "json_object"}
	default:
		return unsupported("/generationConfig/" + mime)
	}
	key := geminiKey(cfg, "thinkingConfig", "thinking_config")
	if cfg[key] == nil {
		return nil
	}
	t := obj(cfg[key])
	omitNullControls(t, "includeThoughts", "include_thoughts")
	level, budget := geminiKey(t, "thinkingLevel", "thinking_level"), geminiKey(t, "thinkingBudget", "thinking_budget")
	path := "/generationConfig/" + key
	if err := fields(t, path, level, budget); err != nil {
		return err
	}
	if t[budget] != nil {
		if t[budget] != json.Number("0") || t[level] != nil {
			return unsupported(path + "/" + budget)
		}
		dest["thinking"] = object{"type": "disabled"}
	} else if t[level] != nil && t[level] != "THINKING_LEVEL_UNSPECIFIED" {
		effort := strings.ToLower(str(t[level]))
		if !geminiLevel(effort) {
			return unsupported(path + "/" + level)
		}
		dest["reasoning_effort"] = effort
	}
	return nil
}

func validateChatControls(target string, a, b object) error {
	var before, after any
	var path string
	switch target {
	case chat:
		if b["n"] != nil && b["n"] != json.Number("1") {
			return unsupported("/n")
		}
		for _, m := range []object{a, b} {
			if m["max_completion_tokens"] != nil {
				if m["max_tokens"] != nil {
					return unsupported("/max_tokens")
				}
				m["max_tokens"] = m["max_completion_tokens"]
				delete(m, "max_completion_tokens")
			}
		}
		path, before, after = "/reasoning_effort", a["reasoning_effort"], b["reasoning_effort"]
		if before != nil && b["thinking"] != nil && a["thinking"] == nil {
			mode := obj(b["thinking"])["type"]
			want := "enabled"
			if before == "none" {
				want = "disabled"
			}
			if mode != want {
				return unsupported("/thinking/type")
			}
		}
	case responses:
		path, before, after = "/reasoning/effort", obj(a["reasoning"])["effort"], obj(b["reasoning"])["effort"]
	case messages:
		path, before, after = "/output_config/effort", obj(a["output_config"])["effort"], obj(b["output_config"])["effort"]
	case gemini:
		x := obj(obj(a["generationConfig"])["thinkingConfig"])
		y := obj(obj(b["generationConfig"])["thinkingConfig"])
		if x == nil {
			return nil
		}
		if x["thinkingBudget"] != y["thinkingBudget"] {
			return unsupported("/generationConfig/thinkingConfig/thinkingBudget")
		}
		if y["thinkingLevel"] != x["thinkingLevel"] && (x["thinkingLevel"] == nil || !geminiLevel(strings.ToLower(str(y["thinkingLevel"])))) {
			return unsupported("/generationConfig/thinkingConfig/thinkingLevel")
		}
		return nil
	}
	if mode := obj(a["thinking"])["type"]; mode != nil && mode != obj(b["thinking"])["type"] {
		return unsupported("/thinking/type")
	}
	// Scripts may tune effort, but not drop it or reverse an explicit switch.
	if before != nil && (str(after) == "" || (before == "none") != (after == "none")) {
		return unsupported(path)
	}
	return nil
}
