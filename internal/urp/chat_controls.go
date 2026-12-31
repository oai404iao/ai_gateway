package urp

import (
	"encoding/json"
	"strings"
)

func omitChatDefaults(m object) {
	dropNull(m, "audio", "enable_thinking", "functions", "function_call", "logit_bias", "logprobs", "modalities",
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

func (r *request) thinkingControls(m, dest object) error {
	value, path := m["reasoning_effort"], "/reasoning_effort"
	switch r.Source {
	case gemini:
		return r.geminiThinking(m, dest)
	case responses:
		if m["reasoning"] == nil {
			return nil
		}
		cfg := obj(m["reasoning"])
		dropNull(cfg, "mode", "context", "experimental")
		if cfg["context"] == "auto" {
			delete(cfg, "context")
		}
		if err := fields(cfg, "/reasoning", "effort", "summary", "generate_summary"); err != nil {
			return err
		}
		for _, key := range []string{"summary", "generate_summary"} {
			switch cfg[key] {
			case nil:
			case "auto", "concise", "detailed":
				r.lose("/reasoning/"+key, "reasoning summary not supported")
			default:
				return unsupported("/reasoning/" + key)
			}
		}
		value, path = cfg["effort"], "/reasoning/effort"
	case messages:
		cfg := obj(m["output_config"])
		if m["output_config"] != nil {
			dropNull(cfg, "format")
			if err := fields(cfg, "/output_config", "effort"); err != nil {
				return err
			}
		}
		value, path = cfg["effort"], "/output_config/effort"
		if value == "ultra" {
			value = "max"
		}
	}
	effort := str(value)
	if value != nil && effort == "" {
		return unsupported(path)
	}
	if m["thinking"] == nil {
		return r.putEffort(dest, effort, path)
	}
	t := obj(m["thinking"])
	mode := str(t["type"])
	if r.Source == messages {
		dropNull(t, "display")
		if err := fields(t, "/thinking", "type", "budget_tokens"); err != nil {
			return err
		}
		if mode == "adaptive" {
			mode = "enabled"
		}
		if v := t["budget_tokens"]; v != nil {
			budget := counter(v)
			if budget < 0 {
				return unsupported("/thinking/budget_tokens")
			}
			if r.Target == gemini && mode == "enabled" && budget > 0 && effort == "" {
				dest["thinkingConfig"] = object{"thinkingBudget": v}
				return nil
			}
			r.lose("/thinking/budget_tokens", "thinking budget not represented by target effort")
		}
	} else if err := fields(t, "/thinking", "type"); err != nil {
		return err
	}
	if mode != "enabled" && mode != "disabled" {
		return unsupported("/thinking/type")
	}
	if r.Target == chat {
		dest["thinking"] = object{"type": mode}
	} else if mode == "disabled" {
		if effort != "" && effort != "none" {
			r.lose(path, "thinking.type disabled overrides effort")
		}
		effort = "none"
	} else if effort == "none" || effort == "" {
		effort = "high"
		r.lose(path, "using DeepSeek default high for explicitly enabled thinking")
	}
	return r.putEffort(dest, effort, path)
}

func (r *request) putEffort(dest object, effort, path string) error {
	if effort == "" {
		return nil
	}
	switch r.Target {
	case chat:
		dest["reasoning_effort"] = effort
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
			return unsupported(path)
		}
		dest["thinking"] = object{"type": "adaptive"}
		dest["output_config"] = object{"effort": effort}
	case gemini:
		if effort == "none" {
			dest["thinkingConfig"] = object{"thinkingBudget": 0}
			return nil
		}
		if !geminiLevel(effort) {
			return unsupported(path)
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

func (r *request) geminiThinking(cfg, dest object) error {
	key := geminiKey(cfg, "thinkingConfig", "thinking_config")
	if cfg[key] == nil {
		return nil
	}
	t := obj(cfg[key])
	dropNull(t, "includeThoughts", "include_thoughts")
	level, budget := geminiKey(t, "thinkingLevel", "thinking_level"), geminiKey(t, "thinkingBudget", "thinking_budget")
	path := "/generationConfig/" + key
	if err := fields(t, path, level, budget); err != nil {
		return err
	}
	if t[budget] != nil {
		if t[level] != nil {
			return unsupported(path + "/" + budget)
		}
		if r.Target == messages && counter(t[budget]) > 0 {
			dest["thinking"] = object{"type": "enabled", "budget_tokens": t[budget]}
			return nil
		}
		if t[budget] != json.Number("0") {
			return unsupported(path + "/" + budget)
		}
		if r.Target == chat {
			dest["thinking"] = object{"type": "disabled"}
			return nil
		}
		return r.putEffort(dest, "none", path+"/"+budget)
	}
	if t[level] != nil && t[level] != "THINKING_LEVEL_UNSPECIFIED" {
		effort := strings.ToLower(str(t[level]))
		if !geminiLevel(effort) {
			return unsupported(path + "/" + level)
		}
		return r.putEffort(dest, effort, path+"/"+level)
	}
	return nil
}

func validateGenerationControls(target string, a, b object) error {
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
