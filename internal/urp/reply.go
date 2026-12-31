package urp

import (
	"cmp"
	"encoding/json"
	"net/http"
)

// Presentation counts only. Billing observes the original protocol separately.
type usage struct {
	raw                                  object
	input, out, cached, reasoning, total int
}

func (s *Stream) readUsage(a object) {
	if a == nil {
		return
	}
	if s.usage == nil {
		s.usage = &usage{}
	}
	u := s.usage
	if s.Source == chat || s.Target == chat {
		if s.Target == messages && u.raw != nil {
			// Messages reports cumulative counters, sometimes only output_tokens.
			for key, value := range a {
				if value != nil {
					u.raw[key] = value
				}
			}
		} else {
			u.raw = a
		}
		return
	}
	switch s.Target {
	case responses:
		u.input = number(a["input_tokens"])
		u.out = number(a["output_tokens"])
		u.total = number(a["total_tokens"])
		u.cached = number(obj(a["input_tokens_details"])["cached_tokens"])
		u.reasoning = number(obj(a["output_tokens_details"])["reasoning_tokens"])
	case messages:
		if a["input_tokens"] != nil {
			u.cached = number(a["cache_read_input_tokens"])
			u.input = number(a["input_tokens"]) + number(a["cache_creation_input_tokens"]) + u.cached
		}
		if a["output_tokens"] != nil {
			u.out = number(a["output_tokens"])
		}
	case gemini:
		u.input = cmp.Or(number(a["promptTokenCount"]), number(a["prompt_token_count"]))
		u.reasoning = cmp.Or(number(a["thoughtsTokenCount"]), number(a["thoughts_token_count"]))
		u.out = cmp.Or(number(a["candidatesTokenCount"]), number(a["candidates_token_count"])) + u.reasoning
		u.total = cmp.Or(number(a["totalTokenCount"]), number(a["total_token_count"]))
		u.cached = cmp.Or(number(a["cachedContentTokenCount"]), number(a["cached_content_token_count"]))
	}
}

func (s *Stream) usageOutput() object {
	if s.usage == nil && s.Target == chat {
		return object{}
	}
	u := cmp.Or(s.usage, &usage{})
	if u.raw != nil {
		return s.chatUsage(u.raw)
	}
	total := cmp.Or(u.total, u.input+u.out)
	switch s.Source {
	case responses:
		return object{"input_tokens": u.input, "output_tokens": u.out, "total_tokens": total, "input_tokens_details": object{"cached_tokens": u.cached}, "output_tokens_details": object{"reasoning_tokens": u.reasoning}}
	case messages:
		return object{"input_tokens": max(0, u.input-u.cached), "cache_read_input_tokens": u.cached, "output_tokens": u.out}
	default:
		return object{"promptTokenCount": u.input, "candidatesTokenCount": max(0, u.out-u.reasoning), "totalTokenCount": total, "cachedContentTokenCount": u.cached, "thoughtsTokenCount": u.reasoning}
	}
}

// An absent or malformed detail isn't evidence for a zero count.
type count int64

func counter(v any) count {
	n, ok := v.(json.Number)
	if !ok {
		return -1
	}
	i, err := n.Int64()
	if err != nil || i < 0 {
		return -1
	}
	return count(i)
}

func (n count) put(m object, key string) {
	if n >= 0 {
		m[key] = n
	}
}

func (s *Stream) chatUsage(a object) object {
	in, out, total := counter(a["input_tokens"]), counter(a["output_tokens"]), counter(a["total_tokens"])
	cached := counter(obj(a["input_tokens_details"])["cached_tokens"])
	details := obj(a["output_tokens_details"])
	reasoning := counter(details["reasoning_tokens"])
	switch s.Target {
	case chat:
		in, out = counter(a["prompt_tokens"]), counter(a["completion_tokens"])
		details = obj(a["completion_tokens_details"])
		reasoning = counter(details["reasoning_tokens"])
		cached = counter(obj(a["prompt_tokens_details"])["cached_tokens"])
		if a["prompt_cache_hit_tokens"] != nil {
			cached = counter(a["prompt_cache_hit_tokens"])
		}
		if miss := counter(a["prompt_cache_miss_tokens"]); miss >= 0 && in >= 0 {
			if miss > in || cached >= 0 && cached != in-miss {
				cached = -1
				if s.Source == messages {
					// Messages input_tokens excludes hits, so neither split is known.
					in = -1
				}
			} else if cached < 0 {
				cached = in - miss
			}
		}
	case messages:
		cached = counter(a["cache_read_input_tokens"])
		if in >= 0 {
			in += max(0, cached) + max(0, counter(a["cache_creation_input_tokens"]))
		}
	case gemini:
		value := func(camel, snake string) count {
			return counter(a[geminiKey(a, camel, snake)])
		}
		in = value("promptTokenCount", "prompt_token_count")
		cached = value("cachedContentTokenCount", "cached_content_token_count")
		if cached > in {
			cached = -1
		}
		if in >= 0 {
			in += max(0, value("toolUsePromptTokenCount", "tool_use_prompt_token_count"))
		}
		reasoning = value("thoughtsTokenCount", "thoughts_token_count")
		out = value("candidatesTokenCount", "candidates_token_count")
		if out >= 0 || reasoning >= 0 {
			out = max(0, out) + max(0, reasoning)
		}
		total = value("totalTokenCount", "total_token_count")
	}
	if cached > in {
		cached = -1
	}
	if total < 0 && in >= 0 && out >= 0 {
		total = in + out
	}
	m := object{}
	if s.Source == gemini {
		in.put(m, "promptTokenCount")
		(out - max(0, reasoning)).put(m, "candidatesTokenCount")
		total.put(m, "totalTokenCount")
		cached.put(m, "cachedContentTokenCount")
		reasoning.put(m, "thoughtsTokenCount")
		return m
	}
	input, output := "input_tokens", "output_tokens"
	if s.Source == chat {
		input, output = "prompt_tokens", "completion_tokens"
		cached.put(m, "prompt_cache_hit_tokens")
		if cached >= 0 {
			(in - cached).put(m, "prompt_cache_miss_tokens")
		}
	}
	if s.Source == messages {
		in -= max(0, cached)
		cached.put(m, "cache_read_input_tokens")
	} else {
		total.put(m, "total_tokens")
		if cached >= 0 {
			m[input+"_details"] = object{"cached_tokens": cached}
		}
	}
	in.put(m, input)
	out.put(m, output)
	d := object{}
	reasoning.put(d, "reasoning_tokens")
	if s.Target != gemini {
		counter(details["safety_tokens"]).put(d, "safety_tokens")
		if use := obj(a["server_tool_use"]); use != nil {
			tools := object{}
			for _, key := range []string{"tool_search", "tool_fetch", "tool_image_search"} {
				counter(use[key]).put(tools, key)
			}
			if len(tools) > 0 {
				m["server_tool_use"] = tools
			}
		}
	}
	if len(d) > 0 {
		m[output+"_details"] = d
	}
	return m
}

func ConvertError(o Options, status int, body []byte) []byte {
	if o.Source == o.Target {
		return body
	}
	a, err := parse(body)
	if err != nil {
		a = object{"message": string(body)}
	}
	b, _ := json.Marshal(errorBody(o.Source, status, a))
	return b
}

func errorBody(source string, status int, a object) object {
	if e := obj(a["error"]); e != nil {
		a = e
	}
	message := cmp.Or(str(a["message"]), str(a["error"]), http.StatusText(status), "Upstream error")
	kind, google := "api_error", "INTERNAL"
	switch status {
	case 400, 422:
		kind, google = "invalid_request_error", "INVALID_ARGUMENT"
	case 401:
		kind, google = "authentication_error", "UNAUTHENTICATED"
	case 403:
		kind, google = "permission_error", "PERMISSION_DENIED"
	case 404:
		kind, google = "not_found_error", "NOT_FOUND"
	case 429:
		kind, google = "rate_limit_error", "RESOURCE_EXHAUSTED"
	case 503, 529:
		kind, google = "overloaded_error", "UNAVAILABLE"
	}
	switch source {
	case messages:
		return object{"type": "error", "error": object{"type": kind, "message": message}}
	case gemini:
		return object{"error": object{"code": status, "message": message, "status": google}}
	default:
		code := cmp.Or(str(a["code"]), str(a["status"]), str(a["type"]), kind)
		return object{"error": object{"type": cmp.Or(str(a["type"]), kind), "message": message, "code": code, "param": a["param"]}}
	}
}
