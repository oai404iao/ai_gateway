package urp

import (
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

type object = map[string]any

func obj(v any) object { m, _ := v.(object); return m }

func list(v any) []any { a, _ := v.([]any); return a }

func str(v any) string { s, _ := v.(string); return s }

func parse(b []byte) (object, error) {
	return Options{}.parseWire(b)
}

func (o Options) parseWire(b []byte) (object, error) {
	valid := json.Valid
	if o.Source == gemini || o.Target == gemini {
		valid = func(b []byte) bool { return jsontext.Value(b).IsValid() }
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var m object
	if !valid(b) || d.Decode(&m) != nil || m == nil {
		return nil, &Unsupported{"/", "expected JSON object"}
	}
	return m, nil
}

func unsupported(path string) error {
	return &Unsupported{path, "no equivalent representation in target protocol"}
}

func fields(m object, path string, keys ...string) error {
	if m == nil {
		return unsupported(path)
	}
	unknown := ""
	for k := range m {
		if !slices.Contains(keys, k) {
			p := path + "/" + strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
			if unknown == "" || p < unknown {
				unknown = p
			}
		}
	}
	if unknown != "" {
		return unsupported(unknown)
	}
	return nil
}

func openAI(op string) bool { return op == chat || op == responses }

// Only explicit semantic fields cross the protocol boundary. Native data never
// gets merged back after a request script has edited or removed a field.
type request struct {
	Options
	transcript   []message
	instructions []node
	losses       []Loss
	out          object
}

func (r *request) lose(path, reason string) { r.losses = append(r.losses, Loss{path, reason}) }

func ConvertRequest(o Options, body []byte) ([]byte, []Loss, error) {
	if o.Source == o.Target {
		return body, nil, nil
	}
	if !Supported(o.Source, o.Target) {
		return nil, nil, unsupported("/operation")
	}
	m, err := o.parseWire(body)
	if err != nil {
		return nil, nil, err
	}
	r := request{Options: o, out: object{}}
	if o.Target != gemini {
		r.out["model"] = cmp.Or(o.UpstreamModel, str(m["model"]), o.Model)
		r.out["stream"] = o.Stream
	}
	if o.Provider == "codex" && (!o.Stream || o.Target != responses) {
		return nil, nil, &Unsupported{"/stream", "Codex requires streaming Responses"}
	}
	if err = r.controls(m); err != nil {
		return nil, r.losses, err
	}
	if err = r.tools(m); err != nil {
		return nil, r.losses, err
	}
	if err = r.decodeTranscript(m); err != nil {
		return nil, r.losses, err
	}
	if err = r.encodeTranscript(); err != nil {
		return nil, r.losses, err
	}
	b, err := json.Marshal(r.out)
	return b, r.losses, err
}

func (o Options) supportsConversationControls() bool {
	return o.Target != gemini && o.Provider != "codex"
}

func (o Options) checkConversationControls(m object) error {
	if o.supportsConversationControls() {
		return nil
	}
	if v := m["safety_check"]; v != nil && !reflect.DeepEqual(v, object{"level": "low"}) {
		return unsupported("/safety_check")
	}
	if v := m["title"]; v != nil && !reflect.DeepEqual(v, object{"enabled": false}) {
		return unsupported("/title")
	}
	return nil
}

func (r *request) controls(m object) error {
	allowed := []string{"model", "tools", "service_tier"}
	switch r.Source {
	case chat:
		omitChatDefaults(m)
		allowed = append(allowed, "messages", "max_tokens", "max_completion_tokens", "n", "response_format", "thinking", "reasoning_effort", "stop", "verbosity")
	case responses:
		dropNull(m, "client_metadata", "context_management", "conversation", "max_tool_calls", "moderation", "prompt", "top_logprobs")
		if a := list(m["context_management"]); a != nil && len(a) == 0 {
			delete(m, "context_management")
		}
		allowed = append(allowed, "input", "instructions", "max_output_tokens", "reasoning", "text", "background", "include", "truncation", "previous_response_id")
		if m["previous_response_id"] != nil && m["previous_response_id"] != "" {
			return unsupported("/previous_response_id")
		}
	case messages:
		dropNull(m, "container", "context_management", "diagnostics", "inference_geo", "mcp_servers", "speed")
		if a := list(m["mcp_servers"]); a != nil && len(a) == 0 {
			delete(m, "mcp_servers")
		}
		if err := r.omitCacheControl(m, ""); err != nil {
			return err
		}
		allowed = append(allowed, "messages", "system", "max_tokens", "stop_sequences", "top_k", "thinking", "output_config")
	case gemini:
		allowed = append(allowed, "contents", "generationConfig", "generation_config", "systemInstruction", "system_instruction", "serviceTier", geminiKey(m, "toolConfig", "tool_config"))
	}
	if r.Source != gemini {
		allowed = append(allowed, "stream", "tool_choice", "metadata", "temperature", "top_p", "safety_check", "title")
	}
	if openAI(r.Source) {
		allowed = append(allowed, "parallel_tool_calls", "stream_options", "store", "user", "safety_identifier", "prompt_cache_key", "prompt_cache_retention", "prompt_cache_options")
	}
	if err := fields(m, "", allowed...); err != nil {
		return err
	}
	if err := r.checkConversationControls(m); err != nil {
		return err
	}
	for _, key := range []string{"safety_check", "title"} {
		if m[key] == nil {
			continue
		}
		if obj(m[key]) == nil {
			return unsupported("/" + key)
		}
		if r.supportsConversationControls() {
			r.out[key] = m[key]
		} else {
			r.lose("/"+key, "target does not support this default setting")
		}
	}
	for _, k := range []string{"metadata", "user", "safety_identifier"} {
		if m[k] != nil {
			r.lose("/"+k, "source attribution not forwarded")
		}
	}
	for _, k := range []string{"prompt_cache_key", "prompt_cache_options", "prompt_cache_retention"} {
		if m[k] != nil {
			if openAI(r.Target) && !(r.Provider == "codex" && k == "prompt_cache_retention") {
				r.out[k] = m[k]
			} else {
				r.lose("/"+k, "cache hint not supported")
			}
		}
	}
	if m["stream_options"] != nil {
		s := obj(m["stream_options"])
		dropNull(s, "include_obfuscation")
		if err := fields(s, "/stream_options", "include_usage"); err != nil {
			return err
		}
	}
	if r.Target == chat && r.Stream {
		r.out["stream_options"] = object{"include_usage": true}
	}
	if m["store"] == true && (r.Provider == "codex" || !openAI(r.Target)) {
		return unsupported("/store")
	}
	if openAI(r.Target) {
		r.out["store"] = m["store"] == true
	}
	if m["service_tier"] != nil || m["serviceTier"] != nil {
		if !(openAI(r.Source) && openAI(r.Target)) {
			return unsupported("/service_tier")
		}
		r.out["service_tier"] = m["service_tier"]
	}
	if m["n"] != nil && m["n"] != json.Number("1") {
		return unsupported("/n")
	}
	if m["background"] == true {
		return unsupported("/background")
	}
	if m["truncation"] != nil && m["truncation"] != "disabled" {
		return unsupported("/truncation")
	}
	if m["include"] != nil && list(m["include"]) == nil {
		return unsupported("/include")
	}
	for i, value := range list(m["include"]) {
		path := index("/include", i)
		switch value {
		case "reasoning.encrypted_content", "message.output_text.logprobs", "message.input_image.image_url",
			"web_search_call.results", "web_search_call.action.sources", "file_search_call.results",
			"computer_call_output.output.image_url", "code_interpreter_call.outputs":
			r.lose(path, "additional response data not available")
		default:
			return unsupported(path)
		}
	}
	if m["max_completion_tokens"] != nil && m["max_tokens"] != nil {
		return unsupported("/max_tokens")
	}
	cfg := m
	if r.Source == gemini {
		cfg = obj(m["generationConfig"])
		if m["generation_config"] != nil {
			if m["generationConfig"] != nil {
				return unsupported("/generation_config")
			}
			cfg = obj(m["generation_config"])
		}
		count := geminiKey(cfg, "candidateCount", "candidate_count")
		if m["generationConfig"] != nil || m["generation_config"] != nil {
			if err := fields(cfg, "/generationConfig", "temperature", "topP", "top_p", "maxOutputTokens", "max_output_tokens", "topK", "top_k", "stopSequences", "stop_sequences", count,
				geminiKey(cfg, "thinkingConfig", "thinking_config"), geminiKey(cfg, "responseMimeType", "response_mime_type")); err != nil {
				return err
			}
		}
		if cfg[count] != nil && cfg[count] != json.Number("1") {
			return unsupported("/generationConfig/" + count)
		}
	}
	dest := r.out
	if r.Target == gemini {
		dest = object{}
	}
	maxKey := map[string]string{chat: "max_tokens", responses: "max_output_tokens", messages: "max_tokens", gemini: "maxOutputTokens"}[r.Target]
	omitMessagesLimit := r.Source == messages && r.Target == responses && r.Provider == "codex"
	for _, pair := range [][2]string{
		{"max_tokens", maxKey}, {"max_completion_tokens", maxKey}, {"max_output_tokens", maxKey}, {"maxOutputTokens", maxKey},
		{"temperature", "temperature"}, {"top_p", "top_p"}, {"topP", "top_p"}, {"top_k", "top_k"}, {"topK", "top_k"},
		{"stop", "stop"}, {"stop_sequences", "stop"}, {"stopSequences", "stop"},
	} {
		k, to := pair[0], pair[1]
		v := cfg[k]
		if v == nil {
			continue
		}
		if omitMessagesLimit && k == "max_tokens" {
			r.lose("/max_tokens", "Codex removes max_output_tokens")
			continue
		}
		if r.Provider == "codex" && (to == maxKey || to == "temperature" || to == "top_p") {
			return &Unsupported{"/" + k, "Codex removes " + to}
		}
		switch to {
		case "stop":
			if a := list(v); a != nil && len(a) == 0 {
				continue
			}
			if r.Target == responses {
				return unsupported("/" + k)
			}
			if r.Target != chat {
				if s, ok := v.(string); ok {
					v = []any{s}
				}
				to = "stop_sequences"
			}
		case "top_k":
			if openAI(r.Target) {
				return unsupported("/" + k)
			}
		}
		if r.Target == gemini {
			switch to {
			case "top_p":
				to = "topP"
			case "top_k":
				to = "topK"
			case "stop_sequences":
				to = "stopSequences"
			}
		}
		if dest[to] != nil {
			return unsupported("/" + k)
		}
		dest[to] = v
	}
	if err := r.thinkingControls(cfg, dest); err != nil {
		return err
	}
	if err := r.textControls(cfg, dest); err != nil {
		return err
	}
	if r.Target == gemini && len(dest) > 0 {
		r.out["generationConfig"] = dest
	}
	return nil
}

func (r *request) textControls(m, dest object) error {
	format, path := m["response_format"], "/response_format"
	verbosity, hint := m["verbosity"], "/verbosity"
	switch r.Source {
	case responses:
		if m["text"] == nil {
			return nil
		}
		t := obj(m["text"])
		if err := fields(t, "/text", "verbosity", "format"); err != nil {
			return err
		}
		format, path = t["format"], "/text/format"
		verbosity, hint = t["verbosity"], "/text/verbosity"
	case gemini:
		mime := geminiKey(m, "responseMimeType", "response_mime_type")
		path = "/generationConfig/" + mime
		switch m[mime] {
		case nil:
			return nil
		case "text/plain":
			format = object{"type": "text"}
		case "application/json":
			format = object{"type": "json_object"}
		default:
			return unsupported(path)
		}
	}
	text := object{}
	if verbosity != nil {
		if str(verbosity) == "" {
			return unsupported(hint)
		}
		switch r.Target {
		case chat:
			dest["verbosity"] = verbosity
		case responses:
			text["verbosity"] = verbosity
		default:
			r.lose(hint, "verbosity not supported")
		}
	}
	if format != nil {
		f := obj(format)
		if f == nil {
			return unsupported(path)
		}
		switch f["type"] {
		case "text", "json_object":
			if err := fields(f, path, "type"); err != nil {
				return err
			}
		case "json_schema":
			if !openAI(r.Target) {
				return unsupported(path)
			}
			if r.Source == chat {
				if err := fields(f, path, "type", "json_schema"); err != nil {
					return err
				}
				path += "/json_schema"
				f = obj(f["json_schema"])
				if f == nil {
					return unsupported(path)
				}
				f["type"] = "json_schema"
			}
			if err := fields(f, path, "name", "type", "description", "strict", "schema"); err != nil {
				return err
			}
			if r.Target == chat {
				delete(f, "type")
				f = object{"type": "json_schema", "json_schema": f}
			}
		default:
			return unsupported(path + "/type")
		}
		switch r.Target {
		case chat:
			dest["response_format"] = f
		case responses:
			text["format"] = f
		case messages:
			if f["type"] != "text" {
				return unsupported(path)
			}
		case gemini:
			dest["responseMimeType"] = map[string]string{"text": "text/plain", "json_object": "application/json"}[str(f["type"])]
		}
	}
	if len(text) > 0 {
		dest["text"] = text
	}
	return nil
}

// ValidateFinal checks constraints against the complete target body, never a WS suffix.
func ValidateFinal(o Options, encoded, final []byte) error {
	if o.Source == o.Target || bytes.Equal(encoded, final) && o.Provider != "codex" {
		return nil
	}
	a, err := o.parseWire(encoded)
	if err != nil {
		return err
	}
	b, err := o.parseWire(final)
	if err != nil {
		return err
	}
	if err := validateGenerationControls(o.Target, a, b); err != nil {
		return err
	}
	if err := o.checkConversationControls(b); err != nil {
		return err
	}
	for _, path := range []string{
		"max_output_tokens", "max_tokens", "max_completion_tokens", "generationConfig/maxOutputTokens",
		"response_format", "text/format", "generationConfig/responseMimeType", "tools", "tool_choice", "parallel_tool_calls", "toolConfig",
		"thinking/budget_tokens", "stop_sequences", "generationConfig/stopSequences", "stop", "store", "stream", "safety_check", "title",
	} {
		k, sub, nested := strings.Cut(path, "/")
		x, y := a[k], b[k]
		if nested {
			x = obj(x)[sub]
			y = obj(y)[sub]
		}
		if x != nil && !reflect.DeepEqual(x, y) {
			return &Unsupported{"/" + path, "target policy changed a required constraint"}
		}
	}
	if o.Provider == "codex" && b["max_output_tokens"] != nil {
		return &Unsupported{"/max_output_tokens", "Codex removes max_output_tokens"}
	}
	key := "messages"
	if o.Target == responses {
		key = "input"
	} else if o.Target == gemini {
		key = "contents"
	}
	if !reflect.DeepEqual(toolHistory(o.Target, list(a[key])), toolHistory(o.Target, list(b[key]))) {
		return &Unsupported{"/" + key, "target policy changed reasoning or tool history"}
	}
	return nil
}

func index(path string, i int) string { return fmt.Sprintf("%s/%d", path, i) }
