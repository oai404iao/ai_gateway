package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

var errImageBody = errors.New("invalid_request_body")

func validFrame(name string, n uint64) bool {
	switch name {
	case "frame_count":
		return n >= 2 && n <= 16
	case "frame_duration_ms":
		return n >= 20 && n <= 2000
	}
	return false
}

func imageGeneration(body []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if !utf8.Valid(body) || json.Unmarshal(body, &fields) != nil || fields == nil || string(fields["stream"]) == "true" {
		return nil, errImageBody
	}
	var format string
	if raw := fields["output_format"]; raw != nil {
		_ = json.Unmarshal(raw, &format)
	}
	for _, name := range []string{"frame_count", "frame_duration_ms"} {
		if raw := fields[name]; raw != nil {
			var n uint64
			if format != "gif" || json.Unmarshal(raw, &n) != nil || !validFrame(name, n) {
				return nil, errImageBody
			}
		}
	}
	// Only equivalent defaults are removed. Other values pass through the Codex unknown-field policy.
	before := len(fields)
	delete(fields, "user")
	for name, def := range map[string]any{
		"moderation": "auto", "output_compression": nil, "output_format": "png",
		"partial_images": json.Number("0"), "response_format": "b64_json", "stream": false, "style": nil,
	} {
		raw, ok := fields[name]
		if !ok {
			continue
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var value any
		if d.Decode(&value) != nil {
			return nil, errImageBody
		}
		if value == nil || value == def {
			delete(fields, name)
		}
	}
	if len(fields) == before {
		return body, nil
	}
	return json.Marshal(fields)
}
