package billing

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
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
		if f.greater(a.maxTier) {
			a.maxTier = f
		}
		if _, ok := a.services[t.ID]; ok {
			return Advanced{}, errPolicy
		}
		a.services[t.ID] = t
		if string(t.Enabled) != "false" {
			a.supported = append(a.supported, t.ID)
		}
	}
	if _, ok := a.services["default"]; !ok {
		a.supported = append([]string{"default"}, a.supported...)
	}

	for _, rule := range cfg.Requests {
		var value any
		if rule.Pointer == nil || *rule.Pointer == "/service_tier" || len(*rule.Pointer) > 512 || !pointer.MatchString(*rule.Pointer) || decode(rule.Value, &value) != nil {
			return Advanced{}, errPolicy
		}
		var compact bytes.Buffer
		if json.Compact(&compact, rule.Value) != nil || compact.Len() > 4096 {
			return Advanced{}, errPolicy
		}
		path := strings.Split(*rule.Pointer, "/")[1:]
		for i, key := range path {
			path[i] = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
		}
		for _, r := range a.requests {
			if reflect.DeepEqual(path, r.path) && reflect.DeepEqual(value, r.value) {
				return Advanced{}, errPolicy
			}
		}
		factor, err := parse(rule.Factor.String())
		if err != nil {
			return Advanced{}, errPolicy
		}
		if factor.aboveOne() {
			a.maxRequest, err = a.maxRequest.mul(factor)
			if err != nil {
				return Advanced{}, errPolicy
			}
		}
		a.requests = append(a.requests, requestRule{path, value, factor})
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
	for _, key := range r.path {
		switch v := body.(type) {
		case map[string]any:
			var ok bool
			body, ok = v[key]
			if !ok {
				return false
			}
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != key {
				return false
			}
			body = v[i]
		default:
			return false
		}
	}
	return reflect.DeepEqual(body, r.value)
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
			factor, err = factor.mul(m)
			if err != nil {
				return err
			}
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
	for i := len(a.tiers) - 1; i >= 0; i-- {
		t := a.tiers[i]
		if t.Threshold > input {
			continue
		}
		p = t.apply(p)
		break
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
				request, err = request.mul(r.factor)
				if err != nil {
					return Price{}, false, err
				}
			}
		}
	}
	factor, err := channel.mul(request)
	if err != nil {
		return Price{}, false, err
	}
	id := normalize(executedTier)
	if id == "" || id == "auto" {
		id = "default"
	}
	if t, ok := a.service(id); ok {
		f, _ := parse(t.Factor.String())
		factor, err = factor.mul(f)
		if err != nil {
			return Price{}, false, err
		}
	}
	utc := at.UTC()
	minute := int(utc.Weekday())*1440 + utc.Hour()*60 + utc.Minute()
	peak := false
	for _, w := range a.windows {
		if (minute-w.start+week)%week < w.duration {
			factor, err = factor.mul(w.factor)
			if err != nil {
				return Price{}, false, err
			}
			peak = w.factor.aboveOne()
			break
		}
	}
	scaled, err := p.scaled(factor)
	return scaled, peak, err
}
