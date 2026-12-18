package affinity

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/policy"
)

const (
	chat      = "open_ai_chat_completions"
	responses = "open_ai_responses"
	maxTTL    = 7 * 24 * 60 * 60
)

type Policy struct {
	maxEntries int
	rules      []rule
}

func (p Policy) MaxEntries() int { return p.maxEntries }

type keySource struct {
	Type    string `json:"type"`
	Name    string `json:"name,omitempty"`
	Pointer string `json:"pointer,omitempty"`
}

type spec struct {
	Name    string      `json:"name"`
	Enabled *bool       `json:"enabled"`
	Formats []string    `json:"api_formats"`
	Models  []string    `json:"model_regex"`
	Sources []keySource `json:"key_sources"`
	Value   *string     `json:"value_regex"`
	TTL     *int        `json:"ttl_seconds"`
}

type source struct {
	header string
	path   []string
}
type rule struct {
	name        string
	formats     []string
	models      []*regexp.Regexp
	sources     []source
	value       *regexp.Regexp
	ttl         time.Duration
	fingerprint [32]byte
}

var errPolicy = errors.New("invalid session affinity settings")
var validPointer = regexp.MustCompile(`^(/([^~/]|~[01])*)+$`)
var validHeader = regexp.MustCompile("^[!#$%&'*+.^_`|~a-z0-9-]+$")

func Parse(raw []byte) (Policy, error) {
	cfg := &struct {
		Enabled    bool   `json:"enabled"`
		MaxEntries int    `json:"max_entries"`
		TTL        int    `json:"default_ttl_seconds"`
		Rules      []spec `json:"rules"`
	}{MaxEntries: 100000, TTL: 3600}
	if !utf8.Valid(raw) || json.Unmarshal(raw, &cfg) != nil || cfg == nil || cfg.MaxEntries < 1 || cfg.MaxEntries > 1000000 || cfg.TTL < 1 || cfg.TTL > maxTTL || len(cfg.Rules) > 64 {
		return Policy{}, errPolicy
	}
	p := Policy{maxEntries: cfg.MaxEntries}
	names := map[string]bool{}
	for _, s := range cfg.Rules {
		s.Name = strings.TrimSpace(s.Name)
		name := strings.ToLower(s.Name)
		if name == "" || utf8.RuneCountInString(s.Name) > 64 || names[name] || s.Enabled == nil {
			return Policy{}, errPolicy
		}
		names[name] = true
		r, err := s.compile(cfg.TTL)
		if err != nil {
			return Policy{}, err
		}
		if cfg.Enabled && *s.Enabled {
			p.rules = append(p.rules, r)
		}
	}
	return p, nil
}

func compileRegex(pattern string) (*regexp.Regexp, error) {
	if pattern == "" || utf8.RuneCountInString(pattern) > 256 {
		return nil, errPolicy
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, errPolicy
	}
	return re, nil
}

func (s spec) compile(ttl int) (rule, error) {
	if s.TTL != nil {
		ttl = *s.TTL
	}
	if ttl < 1 || ttl > maxTTL || len(s.Formats) == 0 || s.Models == nil || len(s.Models) > 8 || len(s.Sources) == 0 || len(s.Sources) > 8 {
		return rule{}, errPolicy
	}
	r := rule{name: s.Name, formats: s.Formats, ttl: time.Duration(ttl) * time.Second, fingerprint: s.fingerprint(ttl)}
	for i, f := range s.Formats {
		if f != chat && f != responses || slices.Contains(s.Formats[:i], f) {
			return rule{}, errPolicy
		}
	}
	for i, pattern := range s.Models {
		re, err := compileRegex(pattern)
		if err != nil || slices.Contains(s.Models[:i], pattern) {
			return rule{}, errPolicy
		}
		r.models = append(r.models, re)
	}
	if s.Value != nil {
		v, err := compileRegex(*s.Value)
		if err != nil {
			return rule{}, err
		}
		r.value = v
	}
	for _, k := range s.Sources {
		switch k.Type {
		case "request_header":
			name := strings.ToLower(strings.TrimSpace(k.Name))
			if !validHeader.MatchString(name) || !allowed(name) {
				return rule{}, errPolicy
			}
			r.sources = append(r.sources, source{header: http.CanonicalHeaderKey(name)})
		case "json_pointer":
			pointer := strings.TrimSpace(k.Pointer)
			if utf8.RuneCountInString(pointer) > 256 || !validPointer.MatchString(pointer) {
				return rule{}, errPolicy
			}
			path := strings.Split(pointer[1:], "/")
			for i, key := range path {
				path[i] = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
			}
			r.sources = append(r.sources, source{path: path})
		default:
			return rule{}, errPolicy
		}
	}
	return r, nil
}

func (s spec) fingerprint(ttl int) [32]byte {
	var b bytes.Buffer
	b.WriteString("ai-gateway:session-affinity:v1\x00")
	b.WriteString(s.Name)
	b.WriteByte(0)
	for _, list := range [][]string{s.Formats, s.Models} {
		for _, v := range list {
			b.WriteString(v)
			b.WriteByte(0)
		}
	}
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s.Sources)
	b.Truncate(b.Len() - 1)
	b.WriteByte(0)
	if s.Value != nil {
		b.WriteString(*s.Value)
	}
	b.WriteByte(0)
	return sha256.Sum256(binary.LittleEndian.AppendUint64(b.Bytes(), uint64(ttl)))
}

func (r rule) matches(format, model string) bool {
	if !slices.Contains(r.formats, format) {
		return false
	}
	for _, m := range r.models {
		if m.MatchString(model) {
			return true
		}
	}
	return len(r.models) == 0
}

func scalar(body any, path []string) string {
	for _, key := range path {
		switch v := body.(type) {
		case map[string]any:
			body = v[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != key {
				return ""
			}
			body = v[i]
		default:
			return ""
		}
	}
	switch v := body.(type) {
	case string:
		return strings.TrimSpace(v)
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		return number(v)
	}
	return ""
}

func number(n json.Number) string {
	s := n.String()
	if s != "-0" {
		if _, err := strconv.ParseUint(s, 10, 64); err == nil {
			return s
		}
		if _, err := n.Int64(); err == nil {
			return s
		}
	}
	v, err := n.Float64()
	if err != nil {
		return ""
	}
	if v != 0 && (v >= 1e16 || v <= -1e16 || v < 1e-5 && v > -1e-5) {
		s = strconv.FormatFloat(v, 'e', -1, 64)
		return strings.Replace(s, "e-0", "e-", 1)
	}
	s = strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

type Match struct {
	Name                     string
	Digest, CacheKey, RuleID [32]byte
	TTL                      time.Duration
}

func (p Policy) RuleIDs() map[[32]byte]bool {
	ids := make(map[[32]byte]bool, len(p.rules))
	for _, r := range p.rules {
		ids[r.fingerprint] = true
	}
	return ids
}
func (p Policy) Names() []string {
	names := make([]string, 0, len(p.rules))
	for _, r := range p.rules {
		names = append(names, r.name)
	}
	return names
}
func (p Policy) Match(op, model string, h http.Header, body []byte) ([32]byte, time.Duration, bool) {
	m, ok := p.Resolve(op, model, h, body)
	return m.Digest, m.TTL, ok
}
func (p Policy) MatchKey(op, model string, h http.Header, body []byte) ([32]byte, time.Duration, bool) {
	m, ok := p.Resolve(op, model, h, body)
	return m.CacheKey, m.TTL, ok
}
func (p Policy) Resolve(op, model string, h http.Header, body []byte) (Match, bool) {
	var format string
	switch op {
	case "chat_completion", chat:
		format = chat
	case "responses", "responses-ws", "web_search", responses:
		format = responses
	default:
		return Match{}, false
	}
	var parsed bool
	var tree any
	for _, r := range p.rules {
		if !r.matches(format, model) {
			continue
		}
		for _, s := range r.sources {
			var value string
			if s.header != "" {
				value = h.Get(s.header)
				if strings.IndexFunc(value, func(c rune) bool { return c != '\t' && (c < 32 || c > 126) }) >= 0 {
					continue
				}
				value = strings.TrimSpace(value)
			} else {
				if !parsed {
					parsed = true
					if utf8.Valid(body) && json.Valid(body) {
						d := json.NewDecoder(bytes.NewReader(body))
						d.UseNumber()
						if d.Decode(&tree) != nil {
							tree = nil
						}
					}
				}
				value = scalar(tree, s.path)
			}
			if value == "" || len(value) > 8192 || r.value != nil && !r.value.MatchString(value) {
				continue
			}
			key := sha256.Sum256([]byte(value))
			return Match{Name: r.name, RuleID: r.fingerprint, TTL: r.ttl, Digest: key, CacheKey: sha256.Sum256(append(r.fingerprint[:], key[:]...))}, true
		}
	}
	return Match{}, false
}

func allowed(name string) bool {
	switch name {
	case "authorization", "proxy-authorization", "proxy-authenticate", "cookie", "set-cookie", "host", "content-length", "connection", "transfer-encoding", "keep-alive", "te", "trailer", "upgrade", "proxy-connection":
		return false
	}
	return policy.ClientHeaderAllowed(name)
}
