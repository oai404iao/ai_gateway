// Package transform compiles channel defaults and overrides into immutable rewrite plans.
package transform

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	chat      = "open_ai_chat_completions"
	responses = "open_ai_responses"
	images    = "open_ai_images"
	anthropic = "anthropic_messages"
	gemini    = "gemini_generate_content"
)

var (
	errConfig = errors.New("invalid transform document")
	errHeader = errors.New("invalid or protected transform header")
	errPatch  = errors.New("JSON transform failed")
)

type object = map[string]any

type Plan struct {
	format                          string
	requestHeaders, responseHeaders []headerOp
	request                         []patch
	events                          map[string][]patch
}

func (Plan) String() string { return "TransformPlan(redacted)" }

func (Plan) GoString() string { return "TransformPlan(redacted)" }

func (p *Plan) HasEvents() bool { return len(p.events) != 0 }

func (p *Plan) HasRequestJSON() bool { return len(p.request) != 0 }

func (p *Plan) Empty() bool {
	return len(p.requestHeaders) == 0 && len(p.responseHeaders) == 0 && !p.HasRequestJSON() && !p.HasEvents()
}

func decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if !utf8.Valid(b) || d.Decode(&v) != nil || d.Decode(new(any)) != io.EOF {
		return nil, errPatch
	}
	return v, nil
}

func fields(o object, allowed ...string) bool {
	for k := range o {
		if !slices.Contains(allowed, k) {
			return false
		}
	}
	return true
}

func operationFormat(operation string) string {
	switch operation {
	case "chat_completion":
		return chat
	case "images_generation", "images_edit":
		return images
	case "responses", "responses-ws", "web_search":
		return responses
	case "anthropic_messages":
		return anthropic
	case "gemini_generate_content":
		return gemini
	}
	return ""
}

func CompileOperation(operation string, template, override []byte) (*Plan, error) {
	return Compile(operationFormat(operation), operation, template, override)
}

// Compile applies the template before the override. Empty operation denotes an unbound template.
func Compile(format, operation string, template, override []byte) (*Plan, error) {
	if format != chat && format != responses && format != images && format != anthropic && format != gemini || operation != "" && operationFormat(operation) != format {
		return nil, errConfig
	}
	p := &Plan{format: format, events: make(map[string][]patch)}
	for _, b := range [][]byte{template, override} {
		if len(b) == 0 {
			continue
		}
		v, err := decode(b)
		o, ok := v.(object)
		if err != nil || !ok {
			return nil, errConfig
		}
		if len(o) == 0 {
			continue
		}
		if !fields(o, "version", "api_format", "request_headers", "response_headers", "request_json", "sse") || o["api_format"] != format {
			return nil, errConfig
		}
		version, _ := o["version"].(json.Number)
		if version != "1" && version != "2" {
			return nil, errConfig
		}
		if err := p.layer(o, version == "2"); err != nil {
			return nil, err
		}
	}
	if (operation == "web_search" || operation == "images_edit") && p.HasRequestJSON() {
		return nil, errConfig
	}
	if operation == "web_search" && p.HasEvents() {
		return nil, errConfig
	}
	return p, nil
}

func (p *Plan) layer(doc object, v2 bool) error {
	if raw, ok := doc["request_headers"]; ok {
		ops, err := compileHeaders(raw, false)
		if err != nil {
			return err
		}
		p.requestHeaders = append(p.requestHeaders, ops...)
	}
	if raw, ok := doc["response_headers"]; ok {
		ops, err := compileHeaders(raw, true)
		if err != nil {
			return err
		}
		p.responseHeaders = append(p.responseHeaders, ops...)
	}
	if raw, ok := doc["request_json"]; ok {
		ops, err := compilePatch(raw, v2, "", p.request)
		if err != nil {
			return err
		}
		p.request = ops
	}
	raw, ok := doc["sse"]
	if !ok {
		return nil
	}
	entries, ok := raw.([]any)
	if !ok {
		return errConfig
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		o, ok := entry.(object)
		if !ok || !fields(o, "json", "event") {
			return errConfig
		}
		name, _ := o["event"].(string)
		if seen[name] || !validEvent(p.format, name) {
			return errConfig
		}
		seen[name] = true
		ops, err := compilePatch(o["json"], v2, p.format, p.events[name])
		if err != nil {
			return err
		}
		if len(ops) > 0 {
			p.events[name] = ops
		}
	}
	return nil
}

func validEvent(format, name string) bool {
	switch format {
	case chat:
		return name == "chat.completion.chunk"
	case responses:
		return slices.Contains([]string{"response.output_text.delta", "response.refusal.delta", "response.function_call_arguments.delta", "response.output_text.done", "response.completed"}, name)
	case anthropic:
		return slices.Contains([]string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}, name)
	case gemini:
		return name == "generateContent.chunk"
	}
	return false
}

type patch struct {
	op    string
	path  []string
	value any
	when  object
	index int
	v2    bool
}

func compilePatch(raw any, v2 bool, eventFormat string, prior []patch) ([]patch, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, errConfig
	}
	start := len(prior)
	for _, item := range list {
		o, ok := item.(object)
		if !ok || !fields(o, "op", "path", "value", "index", "when") {
			return nil, errConfig
		}
		op, _ := o["op"].(string)
		path, _ := o["path"].(string)
		tokens := parsePath(path)
		if !allowed(tokens, eventFormat) {
			return nil, errConfig
		}
		a := patch{op: op, path: tokens, value: o["value"], v2: v2}
		array := strings.HasPrefix(op, "array_")
		switch op {
		case "add", "replace", "remove":
		case "array_append", "array_prepend", "array_insert", "array_remove", "merge":
			if !v2 {
				return nil, errConfig
			}
		default:
			return nil, errConfig
		}
		_, hasValue := o["value"]
		if hasValue == (op == "remove" || op == "array_remove") || v2 && !validExpr(a.value, 0) {
			return nil, errConfig
		}
		rawIndex, hasIndex := o["index"]
		if hasIndex != (op == "array_insert" || op == "array_remove") {
			return nil, errConfig
		}
		if hasIndex {
			n, _ := rawIndex.(json.Number)
			index, err := strconv.Atoi(string(n))
			if err != nil || index < 0 || strings.HasPrefix(string(n), "-") {
				return nil, errConfig
			}
			a.index = index
		}
		if when, present := o["when"]; present {
			a.when, ok = when.(object)
			if !v2 || !ok || !validWhen(a.when, op) {
				return nil, errConfig
			}
		}
		for i, old := range prior {
			overlap := min(len(tokens), len(old.path))
			if !slices.Equal(tokens[:overlap], old.path[:overlap]) {
				continue
			}
			same := len(tokens) == len(old.path)
			if i < start {
				if old.op == "remove" && (len(old.path) < len(tokens) || same && op != "add") {
					return nil, errConfig
				}
			} else if !same || !array || !strings.HasPrefix(old.op, "array_") {
				return nil, errConfig
			}
		}
		prior = append(prior, a)
	}
	return prior, nil
}

func parsePath(s string) []string {
	if !strings.HasPrefix(s, "/") {
		return nil
	}
	path := strings.Split(s[1:], "/")
	for i, token := range path {
		for j := 0; j < len(token); j++ {
			if token[j] == '~' {
				j++
				if j >= len(token) || (token[j] != '0' && token[j] != '1') {
					return nil
				}
			}
		}
		path[i] = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
	}
	return path
}

func allowed(path []string, format string) bool {
	if len(path) == 0 {
		return false
	}
	if format == "" {
		if strings.EqualFold(path[0], "type") {
			return false
		}
		for _, token := range path {
			for _, field := range []string{"model", "stream", "service_tier", "serviceTier", "previous_response_id"} {
				if strings.EqualFold(token, field) {
					return false
				}
			}
		}
		return true
	}
	if path[0] == "usage" || path[0] == "service_tier" || path[0] == "serviceTier" || path[0] == "usageMetadata" || path[0] == "usage_metadata" {
		return false
	}
	blocked := []string{"id", "index", "item_id"}
	array := "choices"
	switch format {
	case chat:
		if slices.Contains([]string{"object", "created", "model"}, path[0]) {
			return false
		}
	case anthropic:
		if path[0] == "message" && (len(path) == 1 || slices.Contains([]string{"id", "type", "role", "model", "usage", "stop_reason"}, path[1])) {
			return false
		}
		blocked = append(blocked, "type", "model", "role", "stop_reason", "stop_sequence")
		array = "content"
	case gemini:
		if slices.Contains([]string{"modelVersion", "model_version", "responseId", "response_id", "promptFeedback", "prompt_feedback"}, path[0]) {
			return false
		}
		blocked = append(blocked, "finishReason", "finish_reason")
		array = "candidates"
	default:
		if path[0] == "response" && (len(path) == 1 || slices.Contains([]string{"status", "usage", "service_tier"}, path[1])) {
			return false
		}
		blocked = append(blocked, "type", "sequence_number", "response_id", "call_id", "output_index", "content_index")
		array = "output"
	}
	for _, token := range path {
		if slices.Contains(blocked, token) {
			return false
		}
	}
	idx := slices.Index(path, array)
	return idx < 0 || len(path) > idx+2
}

func validWhen(w object, op string) bool {
	if len(w) != 1 {
		return false
	}
	if x, ok := w["exists"]; ok {
		b, ok := x.(bool)
		return ok && (b || op == "add")
	}
	if _, ok := w["equals"]; ok {
		return true
	}
	kind, _ := w["type"].(string)
	return slices.Contains([]string{"object", "array", "string", "number", "boolean", "null"}, kind)
}

func validExpr(v any, depth int) bool {
	if depth > 32 {
		return false
	}
	switch x := v.(type) {
	case object:
		if len(x) == 1 {
			if ref, ok := x["$ref"]; ok {
				return ref == "current"
			}
			if _, ok := x["$literal"]; ok {
				return true
			}
			if tpl, ok := x["$template"]; ok {
				s, ok := tpl.(string)
				return ok && len(s) <= 4096
			}
		}
		for _, v := range x {
			if !validExpr(v, depth+1) {
				return false
			}
		}
	case []any:
		for _, v := range x {
			if !validExpr(v, depth+1) {
				return false
			}
		}
	}
	return true
}
