package quickjs

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type view struct {
	root          *value
	stage, source string
	refs          []*value
}

func Request(ctx context.Context, bindings []Binding, meta Meta, body []byte) ([]byte, error) {
	return apply(ctx, bindings, meta, body, "request")
}

func Wire(ctx context.Context, bindings []Binding, meta Meta, body []byte) ([]byte, error) {
	return apply(ctx, bindings, meta, body, "wire")
}

func apply(ctx context.Context, bindings []Binding, meta Meta, body []byte, stage string) ([]byte, error) {
	if !Has(bindings, stage) {
		return body, nil
	}
	v := view{root: rawValue(body), stage: stage, source: meta.Source}
	if v.root.kind() != '{' || !v.root.raw.IsValid() {
		return nil, &Error{Stage: stage, cause: errors.New("expected JSON object without duplicate names")}
	}
	total := meta.Budget
	if total == nil {
		total = new(Budget)
	}
	for _, b := range bindings {
		if b.Program == nil || b.Source != b.Program.source || b.SDKVersion != SDKVersion {
			return nil, errors.New("unprepared script")
		}
		if !slices.Contains(b.Program.Hooks, stage) {
			continue
		}
		v.refs = nil
		instance := vm{stage: stage, meta: meta, binding: b, budget: total, view: &v}
		_, err := instance.run(ctx, "", Node{})
		instance.close()
		if err != nil {
			return nil, fmt.Errorf("script %s v%d: %w", b.ScriptID, b.Version, err)
		}
	}
	if !v.root.dirty {
		return body, nil
	}
	result := v.root.appendTo(make([]byte, 0, len(body)))
	if stage == "wire" {
		if err := verifyWire(ctx, body, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (v *view) apply(ctx context.Context, cmd command) (string, error) {
	switch cmd.Op {
	case "nodes", "readText", "writeText", "insert":
		if v.stage != "request" {
			return "", errors.New("nodes are only available in request")
		}
		return v.nodeCommand(cmd)
	case "get", "getRaw", "set", "setRaw", "remove":
	default:
		return "", errors.New("unknown field operation")
	}
	var path []string
	semantic := v.stage == "request"
	invert := semantic && v.source == "anthropic_messages" && cmd.Path == "parallel_tool_calls"
	read := cmd.Op == "get" || cmd.Op == "getRaw"
	if semantic {
		path = v.field(cmd.Path)
		if len(path) == 0 {
			return "", errors.New("unsupported request field")
		}
	} else {
		p := jsontext.Pointer(cmd.Path)
		if p == "" || !p.IsValid() || strings.Count(cmd.Path, "/") > 128 {
			return "", errors.New("invalid JSON pointer")
		}
		path = slices.Collect(p.Tokens())
		for i, key := range path {
			if private(key) || !read && protected(key, i == 0) {
				return "", errors.New("protected field")
			}
		}
	}
	if read {
		x := v.root.get(path...)
		if invert && validField(cmd.Path, x) {
			return strconv.FormatBool(x.kind() == 'f'), nil
		}
		s, err := x.read(cmd.Op == "getRaw")
		if err == nil && (x.kind() == '{' || x.kind() == '[') {
			p, _, err := nextProtected(ctx, jsontext.NewDecoder(bytes.NewBufferString(s)), true)
			if err != nil {
				return "", err
			}
			if p != "" {
				return "", errors.New("protected field")
			}
		}
		return s, err
	}
	var x *value
	if cmd.Op != "remove" {
		x = rawValue([]byte(cmd.Value))
		if !x.raw.IsValid() || cmd.Op == "set" && !safeNumbers(x.raw) {
			return "", errors.New("invalid JSON value, duplicate key, or unsafe number")
		}
		if semantic && !validField(cmd.Path, x) || !semantic && !validWireField(cmd.Path, x) {
			return "", errors.New("invalid request field type")
		}
		if invert {
			x = rawValue(strconv.AppendBool(nil, x.kind() == 'f'))
		}
	}
	parent := v.root
	for _, key := range path[:len(path)-1] {
		next := parent.get(key)
		if next == nil && semantic && x != nil {
			next = rawValue([]byte(`{}`))
			if invert {
				next = rawValue([]byte(`{"type":"auto"}`))
			}
			if err := parent.put(key, next); err != nil {
				return "", err
			}
		}
		if next == nil && semantic && x == nil {
			return "", nil
		}
		if next.kind() != '{' && next.kind() != '[' {
			return "", errors.New("parent path must exist")
		}
		parent = next
	}
	key := path[len(path)-1]
	old := parent.get(key)
	if x == nil && old == nil {
		if parent.kind() == '[' {
			return "", errors.New("invalid array index")
		}
		return "", nil
	}
	return "", parent.put(key, x)
}

func validWireField(path string, x *value) bool {
	if x.kind() == 'n' {
		return true
	}
	if strings.HasPrefix(path, "/generation_config/") || strings.HasPrefix(path, "/generationConfig/") {
		path = geminiAliases.Replace(path)
	}
	switch path {
	case "/reasoning_effort", "/reasoning/effort", "/output_config/effort", "/generationConfig/thinkingConfig/thinkingLevel":
		return validField("reasoning.effort", x)
	case "/temperature", "/top_p", "/generationConfig/temperature", "/generationConfig/topP":
		return x.kind() == '0'
	case "/parallel_tool_calls", "/tool_choice/disable_parallel_tool_use":
		return validField("parallel_tool_calls", x)
	case "/max_tokens", "/max_output_tokens", "/max_completion_tokens", "/generationConfig/maxOutputTokens":
		return validField("max_output_tokens", x)
	case "/messages", "/contents", "/tools":
		return x.kind() == '['
	case "/input":
		return x.kind() == '[' || x.kind() == '"'
	case "/reasoning", "/output_config", "/generationConfig", "/generation_config", "/generationConfig/thinkingConfig":
		if x.kind() != '{' {
			return false
		}
		x.open()
		for i, name := range x.keys {
			if !validWireField(path+"/"+name, x.children[i]) {
				return false
			}
		}
	}
	return true
}

var geminiAliases = strings.NewReplacer("/generation_config", "/generationConfig", "/top_p", "/topP", "/max_output_tokens", "/maxOutputTokens", "/thinking_config", "/thinkingConfig", "/thinking_level", "/thinkingLevel")

func (v *view) field(name string) []string {
	switch name {
	case "temperature", "top_p", "max_output_tokens", "parallel_tool_calls", "reasoning.effort":
	default:
		return nil
	}
	switch v.source {
	case "chat_completion":
		if name == "reasoning.effort" {
			return []string{"reasoning_effort"}
		}
		if name == "max_output_tokens" {
			limit, alias := v.root.get("max_tokens"), v.root.get("max_completion_tokens")
			if (limit == nil || limit.kind() == 'n') && alias != nil && alias.kind() != 'n' {
				return []string{"max_completion_tokens"}
			}
			return []string{"max_tokens"}
		}
	case "anthropic_messages":
		switch name {
		case "reasoning.effort":
			return []string{"output_config", "effort"}
		case "max_output_tokens":
			return []string{"max_tokens"}
		case "parallel_tool_calls":
			return []string{"tool_choice", "disable_parallel_tool_use"}
		}
	case "gemini_generate_content":
		gen := v.root.alias("generationConfig", "generation_config")
		cfg := v.root.get(gen)
		switch name {
		case "parallel_tool_calls":
			return nil
		case "reasoning.effort":
			think := cfg.alias("thinkingConfig", "thinking_config")
			return []string{gen, think, cfg.get(think).alias("thinkingLevel", "thinking_level")}
		case "max_output_tokens":
			name = cfg.alias("maxOutputTokens", name)
		case "top_p":
			name = cfg.alias("topP", name)
		}
		return []string{gen, name}
	}
	return strings.Split(name, ".")
}

func (v *value) alias(standard, alt string) string {
	if v.get(alt) != nil {
		return alt
	}
	return standard
}

func validField(name string, x *value) bool {
	switch name {
	case "reasoning.effort":
		return x.kind() == '"' && x.text() != ""
	case "parallel_tool_calls":
		return x.kind() == 't' || x.kind() == 'f'
	case "max_output_tokens":
		n, err := strconv.ParseUint(string(x.raw), 10, 64)
		return err == nil && n > 0
	default:
		return x.kind() == '0'
	}
}
