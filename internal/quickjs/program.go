package quickjs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/parser"
	"github.com/dop251/goja/token"
)

const SDKVersion = 1

type Meta struct {
	Client, Source, Target, Provider, Model, UpstreamModel string
	Stream, Preview                                        bool
	Log                                                    func(string)
	Budget                                                 *Budget
}

type Binding struct {
	ScriptID            string
	Version, SDKVersion int
	Source              string
	Config              json.RawMessage
	Program             *Program
}

type Program struct {
	Hooks        []string
	ConfigSchema json.RawMessage
	Digest       string
	source       string
	schema       schema
	replace      *dictionary
	metrics      map[string]*Metrics
}

type Metrics struct{ Calls, Errors, Timeouts, Fallbacks, Nanoseconds atomic.Uint64 }

func (p *Program) Metrics(hook string) *Metrics { return p.metrics[hook] }
func (p *Program) record(stage string, d time.Duration, err error) {
	m := p.metrics[stage]
	m.Calls.Add(1)
	m.Nanoseconds.Add(uint64(d))
	if err != nil {
		m.Errors.Add(1)
		if errors.Is(err, context.DeadlineExceeded) {
			m.Timeouts.Add(1)
		}
		if stage == "text" || stage == "replace" {
			m.Fallbacks.Add(1)
		}
	}
}

func Has(bindings []Binding, hook string) bool {
	return slices.ContainsFunc(bindings, func(b Binding) bool { return b.Program != nil && slices.Contains(b.Program.Hooks, hook) })
}

func Prepare(ctx context.Context, bindings []Binding) error {
	for i := range bindings {
		b := &bindings[i]
		var err error
		if b.Program == nil {
			b.Program, err = Compile(ctx, b.SDKVersion, b.Source)
		} else if b.SDKVersion != SDKVersion || b.Source != b.Program.source {
			err = errors.New("script version mismatch")
		}
		if err == nil {
			err = b.Program.ValidateConfig(b.Config)
		}
		if err != nil {
			return fmt.Errorf("script %s v%d: %w", b.ScriptID, b.Version, err)
		}
	}
	return nil
}

func Compile(ctx context.Context, sdkVersion int, source string) (p *Program, err error) {
	defer func() {
		var detail *Error
		if err != nil && !errors.As(err, &detail) {
			err = &Error{Stage: "compile", cause: err}
		}
	}()
	if sdkVersion != SDKVersion {
		return nil, errors.New("unsupported SDK version")
	}
	if len(source) > 128<<10 || !utf8.ValidString(source) || strings.ContainsRune(source, 0) {
		return nil, errors.New("expected UTF-8 script up to 128 KiB without NUL")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	hooks, err := declaration(source)
	if err != nil {
		return nil, err
	}
	v := vm{stage: "compile", binding: Binding{Source: source}, meta: Meta{Preview: true}, budget: &Budget{}}
	defer v.close()
	data, err := v.run(ctx, "", Node{})
	if err != nil {
		return nil, err
	}
	var spec struct {
		ConfigSchema json.RawMessage
		Replace      map[string]string
	}
	if err = json.Unmarshal([]byte(data), &spec); err != nil {
		return nil, err
	}
	p = &Program{Hooks: hooks, source: source, Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(source))), ConfigSchema: spec.ConfigSchema, metrics: map[string]*Metrics{}}
	for _, hook := range hooks {
		p.metrics[hook] = &Metrics{}
	}
	if err = jsonv2.Unmarshal(spec.ConfigSchema, &p.schema, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("configSchema: %w", err)
	}
	if err = p.schema.check(); err != nil {
		return nil, err
	}
	if slices.Contains(hooks, "replace") {
		p.replace, err = newDictionary(spec.Replace)
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

// Parse only to enforce a declarative top level. QuickJS, not the parser, executes hooks.
func declaration(source string) ([]string, error) {
	tree, err := parser.ParseFile(nil, "script.js", source, 0, parser.WithDisableSourceMaps)
	if list, ok := err.(parser.ErrorList); ok && len(list) > 0 {
		e := list[0]
		pos := e.File.Position(e.Offset)
		return nil, &Error{Stage: "compile", Line: pos.Line, Column: pos.Column, cause: e}
	}
	invalid := errors.New("expected one transform({...}) declaration")
	if err != nil || len(tree.Body) != 1 {
		return nil, invalid
	}
	stmt, ok := tree.Body[0].(*ast.ExpressionStatement)
	if !ok {
		return nil, invalid
	}
	call, ok := stmt.Expression.(*ast.CallExpression)
	if !ok || len(call.ArgumentList) != 1 {
		return nil, invalid
	}
	name, ok := call.Callee.(*ast.Identifier)
	if !ok || name.Name.String() != "transform" {
		return nil, invalid
	}
	obj, ok := call.ArgumentList[0].(*ast.ObjectLiteral)
	if !ok {
		return nil, invalid
	}
	fields, err := properties(obj)
	if err != nil {
		return nil, err
	}
	for key, value := range fields {
		switch key {
		case "configSchema", "replace":
			literal, ok := value.(*ast.ObjectLiteral)
			if !ok || !constant(literal) {
				return nil, fmt.Errorf("%s must be a static object", key)
			}
			if key == "replace" {
				pairs, _ := properties(literal)
				for _, item := range pairs {
					if _, ok := item.(*ast.StringLiteral); !ok {
						return nil, errors.New("replace values must be strings")
					}
				}
			}
		case "request", "wire", "text":
			limit := 2
			if key == "text" {
				limit = 3
			}
			switch fn := value.(type) {
			case *ast.FunctionLiteral:
				ok = !fn.Async && !fn.Generator && len(fn.ParameterList.List) <= limit
			case *ast.ArrowFunctionLiteral:
				ok = !fn.Async && len(fn.ParameterList.List) <= limit
			default:
				ok = false
			}
			if !ok {
				return nil, fmt.Errorf("%s must be a synchronous function with at most %d arguments", key, limit)
			}
		default:
			return nil, fmt.Errorf("unknown hook: %s", key)
		}
	}
	var hooks []string
	for _, h := range []string{"request", "wire", "replace", "text"} {
		if fields[h] != nil {
			hooks = append(hooks, h)
		}
	}
	if len(hooks) == 0 {
		return nil, errors.New("missing transform hook")
	}
	return hooks, nil
}

func properties(obj *ast.ObjectLiteral) (map[string]ast.Expression, error) {
	result := map[string]ast.Expression{}
	for _, item := range obj.Value {
		prop, ok := item.(*ast.PropertyKeyed)
		if !ok || prop.Computed || prop.Kind != ast.PropertyKindValue && prop.Kind != ast.PropertyKindMethod {
			return nil, errors.New("expected literal properties")
		}
		key, ok := prop.Key.(*ast.StringLiteral)
		if !ok || key.Value.String() == "__proto__" || result[key.Value.String()] != nil {
			return nil, errors.New("invalid or duplicate property")
		}
		result[key.Value.String()] = prop.Value
	}
	return result, nil
}

func constant(value ast.Expression) bool {
	switch v := value.(type) {
	case *ast.StringLiteral, *ast.NumberLiteral, *ast.BooleanLiteral, *ast.NullLiteral:
		return true
	case *ast.UnaryExpression:
		_, num := v.Operand.(*ast.NumberLiteral)
		return num && v.Operator == token.MINUS
	case *ast.ArrayLiteral:
		for _, x := range v.Value {
			if !constant(x) {
				return false
			}
		}
		return true
	case *ast.ObjectLiteral:
		props, err := properties(v)
		if err != nil {
			return false
		}
		for _, x := range props {
			if !constant(x) {
				return false
			}
		}
		return true
	}
	return false
}

type schema struct {
	Type       string              `json:"type"`
	Properties map[string]property `json:"properties"`
	Required   []string            `json:"required"`
	Additional *bool               `json:"additionalProperties"`
}

type property struct {
	Type        string          `json:"type"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Enum        []any           `json:"enum"`
	Default     json.RawMessage `json:"default"`
	Minimum     *float64        `json:"minimum"`
	Maximum     *float64        `json:"maximum"`
}

func (s schema) check() error {
	if s.Type != "object" || s.Additional != nil && *s.Additional {
		return errors.New("configSchema must declare an object with named fields")
	}
	for name, p := range s.Properties {
		if !slices.Contains([]string{"boolean", "string", "number", "integer"}, p.Type) || p.Enum != nil && len(p.Enum) == 0 || p.Minimum != nil && p.Maximum != nil && *p.Minimum > *p.Maximum {
			return fmt.Errorf("invalid configSchema.properties.%s", name)
		}
		for _, x := range p.Enum {
			if !p.accepts(x) {
				return fmt.Errorf("invalid enum for %s", name)
			}
		}
		if p.Default != nil {
			var x any
			if json.Unmarshal(p.Default, &x) != nil || !p.accepts(x) {
				return fmt.Errorf("invalid default for %s", name)
			}
		}
	}
	for _, k := range s.Required {
		if _, ok := s.Properties[k]; !ok {
			return fmt.Errorf("unknown required property %s", k)
		}
	}
	return nil
}

func (p property) accepts(value any) bool {
	switch x := value.(type) {
	case string:
		if p.Type != "string" {
			return false
		}
	case bool:
		if p.Type != "boolean" {
			return false
		}
	case float64:
		if p.Type != "number" && (p.Type != "integer" || math.Trunc(x) != x) || p.Minimum != nil && x < *p.Minimum || p.Maximum != nil && x > *p.Maximum {
			return false
		}
	default:
		return false
	}
	return p.Enum == nil || slices.Contains(p.Enum, value)
}

func (p *Program) ValidateConfig(raw json.RawMessage) error { _, err := p.config(raw); return err }
func (p *Program) config(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var fields map[string]any
	if len(raw) > 128<<10 || !jsontext.Value(raw).IsValid() || !safeNumbers(raw) || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, &Error{Stage: "config", cause: errors.New("expected config object with safe JSON values")}
	}
	for name, x := range fields {
		if !p.schema.Properties[name].accepts(x) {
			return nil, &Error{Stage: "config", Path: name, cause: fmt.Errorf("invalid parameter %s", name)}
		}
	}
	for name, prop := range p.schema.Properties {
		if _, ok := fields[name]; !ok && prop.Default != nil {
			fields[name] = prop.Default
		}
	}
	for _, name := range p.schema.Required {
		if _, ok := fields[name]; !ok {
			return nil, &Error{Stage: "config", Path: name, cause: fmt.Errorf("missing parameter %s", name)}
		}
	}
	return json.Marshal(fields)
}
