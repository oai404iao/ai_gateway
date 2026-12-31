package urp

import (
	"encoding/json"
	"maps"
	"strconv"
	"strings"
)

func geminiDeclarations(tools []any) ([]any, error) {
	var declarations []any
	for i, raw := range tools {
		t, p := obj(raw), index("/tools", i)
		k := geminiKey(t, "functionDeclarations", "function_declarations")
		if err := fields(t, p, k); err != nil {
			return nil, err
		}
		if list(t[k]) == nil {
			return nil, unsupported(p + "/" + k)
		}
		for j, raw := range list(t[k]) {
			f, q := obj(raw), index(p+"/"+k, j)
			dropNull(f, "parameters", "parametersJsonSchema", "parameters_json_schema", "response", "responseJsonSchema", "response_json_schema")
			schema := geminiKey(f, "parametersJsonSchema", "parameters_json_schema")
			if err := fields(f, q, "name", "description", "parameters", schema); err != nil {
				return nil, err
			}
			if str(f["name"]) == "" {
				return nil, unsupported(q + "/name")
			}
			if v, ok := f[schema]; ok {
				if _, both := f["parameters"]; both || obj(v) == nil {
					return nil, unsupported(q + "/" + schema)
				}
				f["parameters"] = v
				delete(f, schema)
			} else if v, ok := f["parameters"]; ok {
				if err := geminiSchema(obj(v), q+"/parameters"); err != nil {
					return nil, err
				}
			}
			f["type"] = "function"
			declarations = append(declarations, f)
		}
	}
	return declarations, nil
}

// Only the protobuf Schema dialect uses enum type names and int64 strings.
// Do not rewrite user keys, defaults or literal values in parametersJsonSchema.
func geminiSchema(s object, path string) error {
	if s == nil {
		return unsupported(path)
	}
	if key := geminiKey(s, "propertyOrdering", "property_ordering"); s[key] != nil {
		return unsupported(path + "/" + key)
	}
	for _, pair := range [][2]string{
		{"any_of", "anyOf"}, {"max_items", "maxItems"}, {"min_items", "minItems"},
		{"max_properties", "maxProperties"}, {"min_properties", "minProperties"},
		{"max_length", "maxLength"}, {"min_length", "minLength"},
	} {
		snake, key := pair[0], pair[1]
		if v, ok := s[snake]; ok {
			if _, both := s[key]; both {
				return unsupported(path + "/" + snake)
			}
			delete(s, snake)
			s[key] = v
		}
		if v, ok := s[key].(string); ok && key != "anyOf" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return unsupported(path + "/" + key)
			}
			s[key] = n
		}
	}
	if s["type"] != nil {
		typ := strings.ToLower(str(s["type"]))
		switch typ {
		case "object", "array", "string", "integer", "number", "boolean", "null":
			s["type"] = typ
		default:
			return unsupported(path + "/type")
		}
	}
	// Gemini's typed Schema carries even INTEGER enum values as strings.
	if s["type"] == "integer" && s["enum"] != nil {
		values := list(s["enum"])
		if values == nil {
			return unsupported(path + "/enum")
		}
		for i, v := range values {
			raw := str(v)
			if n, ok := v.(json.Number); ok {
				raw = n.String()
			}
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return unsupported(index(path+"/enum", i))
			}
			values[i] = n
		}
	}
	for k, v := range obj(s["properties"]) {
		if err := geminiSchema(obj(v), path+"/properties/"+k); err != nil {
			return err
		}
	}
	if s["items"] != nil {
		if err := geminiSchema(obj(s["items"]), path+"/items"); err != nil {
			return err
		}
	}
	for i, v := range list(s["anyOf"]) {
		if err := geminiSchema(obj(v), index(path+"/anyOf", i)); err != nil {
			return err
		}
	}
	if s["nullable"] == true {
		delete(s, "nullable")
		original := maps.Clone(s)
		clear(s)
		s["anyOf"] = []object{original, {"type": "null"}}
	} else if s["nullable"] == false {
		delete(s, "nullable")
	}
	return nil
}

func geminiChoice(m object) (any, error) {
	k := geminiKey(m, "toolConfig", "tool_config")
	if m[k] == nil {
		return nil, nil
	}
	cfg, path := obj(m[k]), "/"+k
	key := geminiKey(cfg, "functionCallingConfig", "function_calling_config")
	if err := fields(cfg, path, key); err != nil {
		return nil, err
	}
	if cfg[key] == nil {
		return nil, nil
	}
	c, p := obj(cfg[key]), path+"/"+key
	names := geminiKey(c, "allowedFunctionNames", "allowed_function_names")
	if err := fields(c, p, "mode", names); err != nil {
		return nil, err
	}
	if v := c[names]; v != nil {
		if list(v) == nil || len(list(v)) > 1 {
			return nil, unsupported(p + "/" + names)
		}
		if len(list(v)) == 1 {
			name := str(list(v)[0])
			if c["mode"] != "ANY" || name == "" {
				return nil, unsupported(p + "/" + names)
			}
			return object{"type": "function", "name": name}, nil
		}
	}
	switch c["mode"] {
	case nil, "AUTO":
		return "auto", nil
	case "ANY":
		return "required", nil
	case "NONE":
		return "none", nil
	default:
		return nil, unsupported(p + "/mode")
	}
}
