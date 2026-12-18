package transform

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

func (p *Plan) RequestJSON(b []byte) ([]byte, error) {
	if !p.HasRequestJSON() {
		return b, nil
	}
	v, err := decode(b)
	if err != nil {
		return nil, err
	}
	return apply(v, p.request)
}

func (p *Plan) EventJSON(b []byte) ([]byte, error) { return p.eventJSON(b, nil) }

func (p *Plan) eventJSON(b []byte, envelope *string) ([]byte, error) {
	if !p.HasEvents() {
		return b, nil
	}
	v, err := decode(b)
	o, ok := v.(object)
	if err != nil || !ok {
		return b, nil
	}
	selector, _ := o["type"].(string)
	if p.format == chat {
		selector, _ = o["object"].(string)
		if envelope != nil && *envelope != "" {
			return b, nil
		}
	} else if envelope != nil && *envelope != selector {
		return b, nil
	}
	ops := p.events[selector]
	if len(ops) == 0 {
		return b, nil
	}
	return apply(o, ops)
}

func compact(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if e.Encode(v) != nil {
		return nil, errPatch
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func apply(v any, ops []patch) ([]byte, error) {
	budget := 64 << 20
	for _, op := range ops {
		current, found := lookup(v, op.path)
		if !matches(op.when, current, found) {
			continue
		}
		val, err := resolve(op.value, current, found, op.v2, &budget)
		if err != nil {
			return nil, err
		}
		v, err = op.write(v, op.path, val)
		if err != nil {
			return nil, err
		}
	}
	return compact(v)
}

func matches(when object, cur any, found bool) bool {
	if when == nil {
		return true
	}
	if exists, ok := when["exists"]; ok {
		return found == exists
	}
	if !found {
		return false
	}
	if expected, ok := when["equals"]; ok {
		return reflect.DeepEqual(expected, cur)
	}
	kind := "null"
	switch cur.(type) {
	case object:
		kind = "object"
	case []any:
		kind = "array"
	case string:
		kind = "string"
	case bool:
		kind = "boolean"
	case json.Number:
		kind = "number"
	}
	return when["type"] == kind
}

// The budget applies to additional copies, not the original request body.
func resolve(v, current any, found, v2 bool, budget *int) (any, error) {
	switch x := v.(type) {
	case object:
		if v2 && len(x) == 1 {
			if literal, ok := x["$literal"]; ok {
				return resolve(literal, nil, false, false, budget)
			}
			if _, ok := x["$ref"]; ok {
				if !found {
					return nil, errPatch
				}
				b, err := compact(current)
				if err != nil || len(b) > *budget {
					return nil, errPatch
				}
				*budget -= len(b)
				return decode(b)
			}
			if tpl, ok := x["$template"].(string); ok {
				n := strings.Count(tpl, "{{value}}")
				if n == 0 {
					return tpl, nil
				}
				if !found {
					return nil, errPatch
				}
				text, ok := current.(string)
				if !ok {
					b, err := compact(current)
					if err != nil {
						return nil, errPatch
					}
					text = string(b)
				}
				if len(text) > *budget/n {
					return nil, errPatch
				}
				*budget -= n * len(text)
				return strings.ReplaceAll(tpl, "{{value}}", text), nil
			}
		}
		out := make(object, len(x))
		for k, child := range x {
			value, err := resolve(child, current, found, v2, budget)
			if err != nil {
				return nil, err
			}
			out[k] = value
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, child := range x {
			value, err := resolve(child, current, found, v2, budget)
			if err != nil {
				return nil, err
			}
			out[i] = value
		}
		return out, nil
	default:
		return v, nil
	}
}

func arrayIndex(token string, n int, add bool) (int, bool) {
	if token == "-" && add {
		return n, true
	}
	if token == "" || token[0] < '0' || token[0] > '9' || len(token) > 1 && token[0] == '0' {
		return 0, false
	}
	i, err := strconv.Atoi(token)
	return i, err == nil && (i < n || add && i == n)
}

func lookup(root any, path []string) (any, bool) {
	for _, token := range path {
		switch parent := root.(type) {
		case object:
			val, ok := parent[token]
			if !ok {
				return nil, false
			}
			root = val
		case []any:
			i, ok := arrayIndex(token, len(parent), false)
			if !ok {
				return nil, false
			}
			root = parent[i]
		default:
			return nil, false
		}
	}
	return root, true
}

func (op patch) write(root any, path []string, val any) (any, error) {
	if len(path) == 0 {
		switch op.op {
		case "add", "replace":
			return val, nil
		case "merge":
			target, ok := root.(object)
			incoming, valid := val.(object)
			if !ok || !valid {
				return nil, errPatch
			}
			maps.Copy(target, incoming)
			return target, nil
		default:
			a, ok := root.([]any)
			if !ok {
				return nil, errPatch
			}
			i := op.index
			if op.op == "array_append" {
				i = len(a)
			}
			if i > len(a) {
				return nil, errPatch
			}
			if op.op == "array_remove" {
				if i == len(a) {
					return nil, errPatch
				}
				return slices.Delete(a, i, i+1), nil
			}
			return slices.Insert(a, i, val), nil
		}
	}
	token := path[0]
	last := len(path) == 1
	switch parent := root.(type) {
	case object:
		child, ok := parent[token]
		if !ok && !(last && op.op == "add") {
			return nil, errPatch
		}
		if last && op.op == "remove" {
			delete(parent, token)
			return parent, nil
		}
		updated, err := op.write(child, path[1:], val)
		if err != nil {
			return nil, err
		}
		parent[token] = updated
		return parent, nil
	case []any:
		add := last && op.op == "add"
		i, ok := arrayIndex(token, len(parent), add)
		if !ok {
			return nil, errPatch
		}
		if add {
			return slices.Insert(parent, i, val), nil
		}
		if last && op.op == "remove" {
			return slices.Delete(parent, i, i+1), nil
		}
		updated, err := op.write(parent[i], path[1:], val)
		if err != nil {
			return nil, err
		}
		parent[i] = updated
		return parent, nil
	default:
		return nil, errPatch
	}
}
