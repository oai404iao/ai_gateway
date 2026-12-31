package billing

import (
	"encoding/json/jsontext"
	"strings"
)

type RequestMatch struct {
	Path       jsontext.Pointer `json:"path"`
	Expected   any              `json:"expected"`
	Present    bool             `json:"present"`
	Value      any              `json:"value"`
	Matched    bool             `json:"matched"`
	Multiplier string           `json:"multiplier"`
}

// PreviewRequest evaluates request rules without estimating usage or a charge.
func (a Advanced) PreviewRequest(body []byte) ([]RequestMatch, error) {
	var root any
	if len(a.requests) > 0 && decode(body, &root) != nil {
		return nil, errPolicy
	}
	matches := make([]RequestMatch, 0, len(a.requests))
	for _, rule := range a.requests {
		var path jsontext.Pointer
		for _, key := range rule.path {
			path = path.AppendToken(key)
		}
		factor, err := rule.factor.fixed(rule.factor.scale, 64)
		if err != nil {
			return nil, err
		}
		v, ok := rule.lookup(root)
		matches = append(matches, RequestMatch{path, rule.value, ok, v, ok && equalRequestValue(v, rule.value), strings.TrimSuffix(factor, ".")})
	}
	return matches, nil
}
