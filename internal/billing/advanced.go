package billing

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type contextTier struct {
	Threshold  int64        `json:"input_tokens_threshold"`
	Input      json.Number  `json:"input_unit_price"`
	Cached     json.Number  `json:"cached_input_unit_price"`
	CacheWrite json.Number  `json:"cache_write_unit_price"`
	Output     *json.Number `json:"output_unit_price"`
}

type serviceTier struct {
	ID          string          `json:"id"`
	Enabled     json.RawMessage `json:"enabled"`
	Factor      json.Number     `json:"multiplier"`
	Description *string         `json:"description"`
}

type requestRule struct {
	path   []string
	value  any
	factor decimal
}
type window struct {
	start, duration int
	factor          decimal
}

type Advanced struct {
	tiers      []contextTier
	services   map[string]serviceTier
	supported  []string
	requests   []requestRule
	windows    []window
	maxRequest decimal
	maxTier    decimal
	maxTime    decimal
}

var errPolicy = errors.New("invalid advanced billing policy")
var tierID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
var pointer = regexp.MustCompile(`^(/([^~/]|~[01])*)*$`)

const week = 7 * 24 * 60
const maxRuleValueBytes = 4096

func decode(raw []byte, out any) error {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return errPolicy
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return errPolicy
	}
	return nil
}

type policyDocument struct {
	Tiers    []contextTier `json:"long_context_tiers"`
	Services []serviceTier `json:"service_tiers"`
	Requests []struct {
		Pointer *string         `json:"json_pointer"`
		Value   json.RawMessage `json:"value"`
		Factor  json.Number     `json:"multiplier"`
	} `json:"request_multipliers"`
	Times []struct {
		Label    string          `json:"label"`
		Weekdays json.RawMessage `json:"weekdays"`
		Start    string          `json:"start_time"`
		End      string          `json:"end_time"`
		Factor   json.Number     `json:"multiplier"`
	} `json:"time_multipliers"`
	Capabilities json.RawMessage `json:"client_capabilities"`
}

func ParseAdvancedInput(raw []byte) (Advanced, error) {
	a, err := ParseAdvanced(raw)
	if _, reserved := a.services["auto"]; reserved {
		return Advanced{}, errPolicy
	}
	return a, err
}

func ParseAdvanced(raw []byte) (Advanced, error) {
	var cfg *policyDocument
	if decode(raw, &cfg) != nil || cfg == nil || len(cfg.Services) > 32 || len(cfg.Times) > 32 {
		return Advanced{}, errPolicy
	}
	one := decimal{big.NewInt(1), 0}
	a := Advanced{tiers: cfg.Tiers, services: make(map[string]serviceTier, len(cfg.Services)), maxRequest: one, maxTime: one, maxTier: one}
	var previous int64
	for _, t := range a.tiers {
		if t.Threshold <= previous {
			return Advanced{}, errPolicy
		}
		previous = t.Threshold
		for _, s := range []json.Number{t.Input, t.Cached, t.CacheWrite} {
			if _, err := parse(s.String()); err != nil {
				return Advanced{}, errPolicy
			}
		}
		if t.Output != nil {
			if _, err := parse(t.Output.String()); err != nil {
				return Advanced{}, errPolicy
			}
		}
	}
	for _, t := range cfg.Services {
		f, err := parse(t.Factor.String())
		if err != nil || f.n.Sign() == 0 || !tierID.MatchString(t.ID) || t.Description != nil && utf8.RuneCountInString(*t.Description) > 256 {
			return Advanced{}, errPolicy
		}
		if t.Enabled != nil && string(t.Enabled) != "true" && string(t.Enabled) != "false" {
			return Advanced{}, errPolicy
		}
		if _, ok := a.services[t.ID]; ok {
			return Advanced{}, errPolicy
		}
		a.services[t.ID] = t
		if t.ID == "auto" {
			continue
		}
		if f.greater(a.maxTier) {
			a.maxTier = f
		}
		if string(t.Enabled) != "false" {
			a.supported = append(a.supported, t.ID)
		}
	}
	if _, ok := a.services["default"]; !ok {
		a.supported = append([]string{"default"}, a.supported...)
	}

	maxByPointer := make(map[string]decimal)
	for _, rule := range cfg.Requests {
		var value any
		if rule.Pointer == nil || *rule.Pointer == "/service_tier" || len(*rule.Pointer) > 512 || !pointer.MatchString(*rule.Pointer) || decode(rule.Value, &value) != nil {
			return Advanced{}, errPolicy
		}
		var compact bytes.Buffer
		if json.Compact(&compact, rule.Value) != nil || compact.Len() > maxRuleValueBytes {
			return Advanced{}, errPolicy
		}
		path := strings.Split(*rule.Pointer, "/")[1:]
		for i, key := range path {
			path[i] = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
		}
		for _, r := range a.requests {
			if slices.Equal(path, r.path) && equalRequestValue(value, r.value) {
				return Advanced{}, errPolicy
			}
		}
		factor, err := parse(rule.Factor.String())
		if err != nil {
			return Advanced{}, errPolicy
		}
		if best, ok := maxByPointer[*rule.Pointer]; factor.aboveOne() && (!ok || factor.greater(best)) {
			maxByPointer[*rule.Pointer] = factor
		}
		a.requests = append(a.requests, requestRule{path, value, factor})
	}
	for _, factor := range maxByPointer {
		a.maxRequest = a.maxRequest.mul(factor)
	}
	var covered [week]bool
	labels := map[string]bool{}
	days := []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}
	for _, r := range cfg.Times {
		factor, err := parse(r.Factor.String())
		start, end := clock(r.Start), clock(r.End)
		if err != nil || r.Label == "" || strings.TrimSpace(r.Label) != r.Label || utf8.RuneCountInString(r.Label) > 80 || labels[r.Label] || start < 0 || end < 0 || start == end {
			return Advanced{}, errPolicy
		}
		labels[r.Label] = true
		if factor.greater(a.maxTime) {
			a.maxTime = factor
		}
		var weekdays []string
		if r.Weekdays == nil {
			weekdays = days
		} else if decode(r.Weekdays, &weekdays) != nil {
			return Advanced{}, errPolicy
		}
		if len(weekdays) == 0 {
			return Advanced{}, errPolicy
		}
		for _, s := range weekdays {
			day := slices.Index(days, s)
			if day < 0 {
				return Advanced{}, errPolicy
			}
			w := window{day*1440 + start, (end - start + 1440) % 1440, factor}
			for i := range w.duration {
				idx := (w.start + i) % week
				if covered[idx] {
					return Advanced{}, errPolicy
				}
				covered[idx] = true
			}
			a.windows = append(a.windows, w)
		}
	}
	return a, nil
}

func clock(s string) int {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != 5 {
		return -1
	}
	return t.Hour()*60 + t.Minute()
}

func (x decimal) greater(y decimal) bool {
	scale := max(x.scale, y.scale)
	return x.rescale(scale).Cmp(y.rescale(scale)) > 0
}

func (x decimal) aboveOne() bool { return x.n.Cmp(pow10(x.scale)) > 0 }

func (a Advanced) service(id string) (serviceTier, bool) {
	t, ok := a.services[id]
	if ok {
		return t, true
	}
	switch id {
	case "fast":
		t, ok = a.services["priority"]
	case "priority":
		t, ok = a.services["fast"]
	}
	return t, ok
}

func normalize(raw string) string {
	s := strings.TrimSpace(raw)
	for i := range len(s) {
		if s[i] >= 128 {
			return ""
		}
	}
	s = strings.ToLower(s)
	if !tierID.MatchString(s) {
		return ""
	}
	return s
}

func EffectiveTier(observed, requested string) string {
	if id := normalize(observed); id != "" && id != "auto" {
		return id
	}
	id := normalize(requested)
	if id == "auto" {
		return "default"
	}
	return id
}

func (a Advanced) SupportedServiceTiers() []string { return append([]string(nil), a.supported...) }

func (a Advanced) ValidateTier(raw string) (string, error) {
	id := normalize(raw)
	if raw == "" || id == "auto" {
		id = "default"
	}
	t, ok := a.service(id)
	if !ok && id == "default" {
		return id, nil
	}
	if !ok || string(t.Enabled) == "false" {
		return "", errors.New("unsupported service tier")
	}
	return t.ID, nil
}

func (r requestRule) matches(body any) bool {
	value, ok := r.lookup(body)
	return ok && equalRequestValue(value, r.value)
}

func (r requestRule) lookup(body any) (any, bool) {
	for _, key := range r.path {
		switch v := body.(type) {
		case map[string]any:
			var ok bool
			body, ok = v[key]
			if !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != key {
				return nil, false
			}
			body = v[i]
		default:
			return nil, false
		}
	}
	return body, true
}

func equalRequestValue(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		return ok && maps.EqualFunc(x, y, equalRequestValue)
	case []any:
		y, ok := b.([]any)
		return ok && slices.EqualFunc(x, y, equalRequestValue)
	case json.Number:
		y, ok := b.(json.Number)
		return ok && (x == y || requestNumberKey(x) == requestNumberKey(y))
	default:
		return a == b
	}
}

// Compare signed significant digits and a decimal exponent without expanding powers of ten.
func requestNumberKey(n json.Number) string {
	s, negative := strings.CutPrefix(n.String(), "-")
	var exponent string
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		s, exponent = s[:i], s[i+1:]
	}
	whole, fraction, _ := strings.Cut(s, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0"
	}
	significant := strings.TrimRight(digits, "0")
	power := big.NewInt(int64(len(digits) - len(significant) - len(fraction)))
	if exponent != "" {
		// An exponent with more significant digits than an entire rule cannot match one.
		if len(strings.TrimLeft(exponent, "+-0")) > maxRuleValueBytes {
			return ""
		}
		e, _ := new(big.Int).SetString(exponent, 10)
		power.Add(power, e)
	}
	if negative {
		significant = "-" + significant
	}
	return significant + "e" + power.String()
}

func (t contextTier) apply(p Price) Price {
	p.Input, p.Cached, p.CacheWrite = t.Input.String(), t.Cached.String(), t.CacheWrite.String()
	if t.Output != nil {
		p.Output = t.Output.String()
	}
	return p
}

func (a Advanced) ValidatePrice(p Price, channelMultiplier string) error {
	factor, err := parse(channelMultiplier)
	if err != nil {
		return err
	}
	for _, m := range []decimal{a.maxRequest, a.maxTier, a.maxTime} {
		if m.n != nil {
			factor = factor.mul(m)
		}
	}
	if _, err := p.scaled(factor); err != nil {
		return err
	}
	for _, t := range a.tiers {
		if _, err := t.apply(p).scaled(factor); err != nil {
			return err
		}
	}
	return nil
}

// Effective uses the final outbound body, the executed tier and the logical request's start time.
func (a Advanced) Effective(p Price, input int64, at time.Time, body []byte, executedTier string, channelMultiplier string) (Price, bool, error) {
	if input < 0 {
		return Price{}, false, errPolicy
	}
	if NormalizeMode(p.Mode) == ModeToken {
		for i := len(a.tiers) - 1; i >= 0; i-- {
			t := a.tiers[i]
			if t.Threshold > input {
				continue
			}
			p = t.apply(p)
			break
		}
	}
	channel, err := parse(channelMultiplier)
	if err != nil {
		return Price{}, false, err
	}
	request := decimal{big.NewInt(1), 0}
	if len(a.requests) > 0 {
		var value any
		if err := decode(body, &value); err != nil {
			return Price{}, false, err
		}
		for _, r := range a.requests {
			if r.matches(value) {
				request = request.mul(r.factor)
			}
		}
	}
	factor := channel.mul(request)
	id := normalize(executedTier)
	if id == "" || id == "auto" {
		id = "default"
	}
	if t, ok := a.service(id); ok {
		f, _ := parse(t.Factor.String())
		factor = factor.mul(f)
	}
	utc := at.UTC()
	minute := int(utc.Weekday())*1440 + utc.Hour()*60 + utc.Minute()
	peak := false
	for _, w := range a.windows {
		if (minute-w.start+week)%week < w.duration {
			factor = factor.mul(w.factor)
			peak = w.factor.aboveOne()
			break
		}
	}
	scaled, err := p.scaled(factor)
	return scaled, peak, err
}

// An explicit disabled tier can shadow an otherwise enabled alias.
func (a Advanced) SameTierAccess(b Advanced) bool {
	for _, ids := range [][]string{a.supported, b.supported, {"fast", "priority"}} {
		for _, id := range ids {
			left, _ := a.ValidateTier(id)
			right, _ := b.ValidateTier(id)
			if left != right {
				return false
			}
		}
	}
	return true
}
