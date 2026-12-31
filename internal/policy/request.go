package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/docs/reference"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
)

var contract struct {
	Headers struct {
		Allow    []string
		Prefixes []string `json:"allow_prefixes"`
	} `json:"client_headers"`
	Interfaces map[string]struct {
		Body struct {
			Allow  []string
			Ignore map[string]struct {
				Accepted []string `json:"accepted_values"`
			}
			Reject []string
		} `json:"client_body"`
	}
}
var names = map[string]string{"chat_completion": "chat_completions", "responses": "responses_http", "responses-ws": "responses_websocket", "web_search": "standalone_web_search", "images_edit": "images_edit", "images_generation": "images_generation", "anthropic_messages": "anthropic_messages", "gemini_generate_content": "gemini_generate_content"}

func init() {
	if e := json.Unmarshal(reference.RequestAllowlists, &contract); e != nil {
		panic(e)
	}
	for _, n := range names {
		if len(contract.Interfaces[n].Body.Allow) == 0 {
			panic("missing request allowlist")
		}
	}
}
func Header(h http.Header) http.Header {
	out := make(http.Header)
	for k, values := range h {
		n := strings.ToLower(k)
		if ClientHeaderAllowed(n) {
			for _, v := range values {
				out.Add(k, v)
			}
		}
	}
	for _, line := range h.Values("Connection") {
		for _, name := range strings.Split(line, ",") {
			out.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{"Connection", "Authorization", "X-Api-Key", "X-Goog-Api-Key", "Content-Length", "Content-Encoding", "Accept-Encoding", "Content-Digest", "Content-Md5", "Digest", "ETag", "Repr-Digest", "Last-Modified"} {
		out.Del(name)
	}
	return out
}

var (
	ErrBody        = errors.New("invalid request body")
	ErrModel       = errors.New("invalid model")
	ErrEmptyModel  = errors.New("empty model")
	ErrLongModel   = errors.New("model too long")
	ErrImageStream = errors.New("image streaming unsupported")
	ErrTier        = errors.New("invalid service tier")
)

type Request struct {
	Model, Tier, ReasoningEffort, Previous string
	TierFromHeader                         string
	Stream                                 bool
	Body                                   []byte
}

func Allowed(op, field string) bool {
	return slices.Contains(contract.Interfaces[names[op]].Body.Allow, field)
}
func Parse(op string, b []byte, h http.Header) (Request, error) {
	return ParseInbound(op, b, h, nil)
}

func ParseInbound(op string, b []byte, h http.Header, client *clientinfo.Info) (Request, error) {
	var r Request
	if !utf8.Valid(b) {
		return r, ErrBody
	}
	d := json.NewDecoder(bytes.NewReader(b))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return r, ErrBody
	}
	fields := make(map[string]json.RawMessage)
	changed := false
	rules := contract.Interfaces[names[op]].Body
	for d.More() {
		t, e = d.Token()
		if e != nil {
			return r, ErrBody
		}
		name, ok := t.(string)
		if !ok {
			return r, ErrBody
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return r, ErrBody
		}
		if !Allowed(op, name) {
			changed = true
			if slices.Contains(rules.Reject, name) {
				return r, ErrBody
			}
			if accepted := rules.Ignore[name].Accepted; accepted != nil {
				var x string
				if json.Unmarshal(v, &x) != nil || !slices.Contains(accepted, x) {
					return r, ErrBody
				}
			}
			continue
		}
		if _, duplicate := fields[name]; duplicate {
			if name == "model" {
				return r, ErrModel
			}
			return r, ErrBody
		}
		fields[name] = v
	}
	if t, e = d.Token(); e != nil || t != json.Delim('}') {
		return r, ErrBody
	}
	if _, err := d.Token(); err != io.EOF {
		return r, ErrBody
	}
	if op == "gemini_generate_content" {
		if raw, ok := fields["model"]; ok && string(raw) != "null" {
			if json.Unmarshal(raw, &r.Model) != nil || strings.ContainsRune(r.Model, 0) {
				return r, ErrModel
			}
			if utf8.RuneCountInString(r.Model) > 300 {
				return r, ErrLongModel
			}
		}
	} else {
		if json.Unmarshal(fields["model"], &r.Model) != nil || string(fields["model"]) == "null" || strings.ContainsRune(r.Model, 0) {
			return r, ErrModel
		}
		if strings.TrimSpace(r.Model) == "" {
			return r, ErrEmptyModel
		}
		if utf8.RuneCountInString(r.Model) > 300 {
			return r, ErrLongModel
		}
	}
	if op == "responses-ws" {
		r.Model = strings.TrimSpace(r.Model)
	}
	if op == "responses" || op == "responses-ws" {
		if v := fields["previous_response_id"]; v != nil && json.Unmarshal(v, &r.Previous) != nil {
			return r, ErrBody
		}
	}
	if v := fields["stream"]; v != nil {
		nullable := op == "chat_completion" || op == "responses" || op == "anthropic_messages"
		if json.Unmarshal(v, &r.Stream) != nil || (string(v) == "null" && !nullable) {
			return r, ErrBody
		}
		if r.Stream && strings.HasPrefix(op, "images_") {
			return r, ErrImageStream
		}
	}
	if op == "responses" || op == "chat_completion" || op == "responses-ws" || op == "anthropic_messages" || op == "gemini_generate_content" {
		v := fields["service_tier"]
		if (v == nil || string(v) == "null") && op == "gemini_generate_content" {
			v = fields["serviceTier"]
		}
		if v != nil && string(v) != "null" {
			if json.Unmarshal(v, &r.Tier) != nil || strings.TrimSpace(r.Tier) == "" {
				return r, ErrTier
			}
		} else if op != "anthropic_messages" && op != "gemini_generate_content" {
			if values := h.Values("OpenAI-Service-Tier"); len(values) > 0 {
				if len(values) != 1 || strings.TrimSpace(values[0]) == "" {
					return r, ErrTier
				}
				r.TierFromHeader = strings.TrimSpace(values[0])
				r.Tier = r.TierFromHeader
			}
		}
		r.Tier = strings.TrimSpace(r.Tier)
	}
	r.ReasoningEffort = reasoningEffort(op, fields)
	if client != nil {
		*client = client.WithMetadata(fields["client_metadata"])
	}
	r.Body = b
	if changed {
		r.Body, e = json.Marshal(fields)
	}
	return r, e
}
func (r Request) ForModel(model string) ([]byte, error) {
	if r.Model == model || r.Model == "" {
		return r.Body, nil
	}
	var fields map[string]json.RawMessage
	if e := json.Unmarshal(r.Body, &fields); e != nil {
		return nil, e
	}
	if _, ok := fields["model"]; !ok {
		return r.Body, nil
	}
	fields["model"], _ = json.Marshal(model)
	return json.Marshal(fields)
}
func ClientHeaderAllowed(name string) bool {
	n := strings.ToLower(name)
	return slices.Contains(contract.Headers.Allow, n) || slices.ContainsFunc(contract.Headers.Prefixes, func(p string) bool { return strings.HasPrefix(n, p) })
}

func reasoningEffort(op string, fields map[string]json.RawMessage) string {
	if strings.HasPrefix(op, "images_") {
		return ""
	}
	var candidates []json.RawMessage
	switch op {
	case "anthropic_messages":
		var cfg map[string]json.RawMessage
		_ = json.Unmarshal(fields["output_config"], &cfg)
		candidates = []json.RawMessage{cfg["effort"]}
	case "gemini_generate_content":
		var gen map[string]json.RawMessage
		if json.Unmarshal(fields["generationConfig"], &gen) != nil {
			_ = json.Unmarshal(fields["generation_config"], &gen)
		}
		var think map[string]json.RawMessage
		if json.Unmarshal(gen["thinkingConfig"], &think) != nil {
			_ = json.Unmarshal(gen["thinking_config"], &think)
		}
		candidates = []json.RawMessage{think["thinkingLevel"], think["thinking_level"]}
	default:
		var nested map[string]json.RawMessage
		_ = json.Unmarshal(fields["reasoning"], &nested)
		first, second := nested["effort"], fields["reasoning_effort"]
		if op == "chat_completion" {
			first, second = second, first
		}
		candidates = []json.RawMessage{first, second}
	}
	for _, raw := range candidates {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) > 0 && len(value) <= 32 && strings.IndexFunc(value, func(c rune) bool {
			return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_')
		}) < 0 {
			return strings.ToLower(value)
		}
	}
	return ""
}
