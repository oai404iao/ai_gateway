package urp

import (
	"cmp"
	"encoding/json"
	"net/http"
)

// Presentation counts only. Billing observes the original protocol separately.
type usage struct {
	seen                                 bool
	input, out, cached, reasoning, total int
}

func (u *usage) read(op string, a object) {
	if a == nil {
		return
	}
	u.seen = true
	switch op {
	case chat:
		u.input = number(a["prompt_tokens"])
		u.out = number(a["completion_tokens"])
		u.total = number(a["total_tokens"])
		u.cached = number(obj(a["prompt_tokens_details"])["cached_tokens"])
		u.reasoning = number(obj(a["completion_tokens_details"])["reasoning_tokens"])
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

func (u usage) output(op string) object {
	total := cmp.Or(u.total, u.input+u.out)
	switch op {
	case chat:
		return object{"prompt_tokens": u.input, "completion_tokens": u.out, "total_tokens": total, "prompt_tokens_details": object{"cached_tokens": u.cached}, "completion_tokens_details": object{"reasoning_tokens": u.reasoning}}
	case responses:
		return object{"input_tokens": u.input, "output_tokens": u.out, "total_tokens": total, "input_tokens_details": object{"cached_tokens": u.cached}, "output_tokens_details": object{"reasoning_tokens": u.reasoning}}
	case messages:
		return object{"input_tokens": max(0, u.input-u.cached), "cache_read_input_tokens": u.cached, "output_tokens": u.out}
	default:
		return object{"promptTokenCount": u.input, "candidatesTokenCount": max(0, u.out-u.reasoning), "totalTokenCount": total, "cachedContentTokenCount": u.cached, "thoughtsTokenCount": u.reasoning}
	}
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
