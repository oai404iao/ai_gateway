package catalog

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

type capabilities struct {
	Description string  `json:"description"`
	Priority    *int32  `json:"priority"`
	DefaultTier *string `json:"default_service_tier"`
	PreferWS    *bool   `json:"prefer_websockets"`
	Window      *int64  `json:"context_window"`
	Percent     *int    `json:"effective_context_window_percent"`
	Reasoning   *string `json:"default_reasoning_level"`
	Levels      []struct {
		Effort      string  `json:"effort"`
		Description *string `json:"description"`
	} `json:"supported_reasoning_levels"`
	SummaryParameter *bool   `json:"supports_reasoning_summary_parameter"`
	Summary          *string `json:"default_reasoning_summary"`
	EffortUpdates    *bool   `json:"supports_reasoning_effort_updates"`
	Truncation       *struct {
		Mode  string `json:"mode"`
		Limit int64  `json:"limit"`
	} `json:"truncation_policy"`
	Shell            *string  `json:"shell_type"`
	Patch            *string  `json:"apply_patch_tool_type"`
	Search           *string  `json:"web_search_tool_type"`
	SearchTool       *bool    `json:"supports_search_tool"`
	Parallel         *bool    `json:"supports_parallel_tool_calls"`
	Modalities       []string `json:"input_modalities"`
	OriginalImage    *bool    `json:"supports_image_detail_original"`
	Verbosity        *bool    `json:"support_verbosity"`
	DefaultVerbosity *string  `json:"default_verbosity"`
	Lite             *bool    `json:"use_responses_lite"`
}

var tierID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func label(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= 64
}
func validCapabilities(data []byte) bool {
	var c capabilities
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || utf8.RuneCountInString(c.Description) > 1024 || len(c.Levels) > 16 || len(c.Modalities) > 16 {
		return false
	}
	if c.DefaultTier != nil && !tierID.MatchString(*c.DefaultTier) || c.Window != nil && *c.Window < 1 || c.Percent != nil && (*c.Percent < 1 || *c.Percent > 100) {
		return false
	}
	if t := c.Truncation; t != nil && (t.Limit < 1 || t.Mode != "bytes" && t.Mode != "tokens") {
		return false
	}
	for _, l := range c.Levels {
		if !label(l.Effort) || l.Description == nil || utf8.RuneCountInString(*l.Description) > 1024 {
			return false
		}
	}
	for _, m := range c.Modalities {
		if !label(m) {
			return false
		}
	}
	for _, l := range []*string{c.Reasoning, c.Summary, c.Shell, c.Patch, c.Search, c.DefaultVerbosity} {
		if l != nil && !label(*l) {
			return false
		}
	}
	return true
}

func normalizeAdvanced(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, errInvalid
	}
	if data, ok := fields["client_capabilities"]; ok && !validCapabilities(data) {
		return nil, errInvalid
	}
	for _, key := range []string{"long_context_tiers", "request_multipliers", "time_multipliers", "service_tiers"} {
		value, ok := fields[key]
		if ok && (len(value) == 0 || value[0] != '[') {
			return nil, errInvalid
		}
		if !ok && (key == "long_context_tiers" || key == "request_multipliers") {
			fields[key] = json.RawMessage("[]")
		}
	}
	return json.Marshal(fields)
}
