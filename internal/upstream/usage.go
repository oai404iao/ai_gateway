package upstream

import (
	"encoding/json"
	"math"
	"strings"
)

type Usage struct {
	InputTokens       int64 `json:"input_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens"`
	CacheWriteTokens  int64 `json:"cache_write_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	ReasoningTokens   int64 `json:"reasoning_tokens"`
}

func (u Usage) sameBillableTokens(other Usage) bool {
	return u.InputTokens == other.InputTokens && u.OutputTokens == other.OutputTokens &&
		u.CachedInputTokens == other.CachedInputTokens && u.CacheWriteTokens == other.CacheWriteTokens
}

type object = map[string]any

func token(v any) int64 {
	n, ok := v.(json.Number)
	if !ok {
		return -1
	}
	x, err := n.Int64()
	if err != nil || x < 0 {
		return -1
	}
	return x
}

func details(v any) (object, bool) {
	if v == nil {
		return nil, true
	}
	m, ok := v.(object)
	return m, ok
}

func optional(m object, key string, fallback int64) int64 {
	v, ok := m[key]
	if !ok {
		return fallback
	}
	return token(v)
}

func (o *Observer) openAIUsage(m object) (Usage, bool) {
	chatCounters := o.format == chat || o.format == images && m["input_tokens"] == nil && m["prompt_tokens"] != nil
	in, out := "input_tokens", "output_tokens"
	if chatCounters {
		in, out = "prompt_tokens", "completion_tokens"
	}
	totalInput := token(m[in])
	input, inputOK := details(m[in+"_details"])
	output, outputOK := details(m[out+"_details"])
	cached := optional(input, "cached_tokens", 0)
	created := optional(input, "cache_creation_tokens", 0)
	valid := inputOK && outputOK && cached >= 0 && created >= 0 && optional(m, "total_tokens", 0) >= 0
	if chatCounters {
		cached = optional(m, "prompt_cache_hit_tokens", cached)
		miss := optional(m, "prompt_cache_miss_tokens", 0)
		valid = valid && miss >= 0
		if o.format == chat && m["prompt_cache_miss_tokens"] != nil {
			hasHit := m["prompt_cache_hit_tokens"] != nil || input["cached_tokens"] != nil
			valid = valid && miss <= totalInput && (!hasHit || cached == totalInput-miss)
		}
	}
	return Usage{
		InputTokens: totalInput, OutputTokens: token(m[out]),
		CachedInputTokens: cached, CacheWriteTokens: optional(input, "cache_write_tokens", created),
		ReasoningTokens: optional(output, "reasoning_tokens", 0),
	}, valid
}

func optionalOrNull(m object, key string, fallback int64) int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return fallback
	}
	return token(v)
}

// Anthropic sends cumulative snapshots. A malformed counter stays unknown until replaced.
func (o *Observer) anthropicUsage(m object) Usage {
	a := &o.cumulative
	if m == nil {
		*a = Usage{InputTokens: -1, OutputTokens: -1, CachedInputTokens: -1, CacheWriteTokens: -1}
		return *a
	}
	if v, ok := m["input_tokens"]; ok {
		a.InputTokens = token(v)
	}
	if v, ok := m["output_tokens"]; ok {
		a.OutputTokens = token(v)
	}
	output, _ := m["output_tokens_details"].(object)
	a.ReasoningTokens = optionalOrNull(output, "thinking_tokens", a.ReasoningTokens)
	a.CachedInputTokens = optionalOrNull(m, "cache_read_input_tokens", a.CachedInputTokens)
	a.CacheWriteTokens = optionalOrNull(m, "cache_creation_input_tokens", a.CacheWriteTokens)
	u := *a
	if u.InputTokens >= 0 && u.CachedInputTokens >= 0 && u.CacheWriteTokens >= 0 {
		if u.InputTokens > math.MaxInt64-u.CachedInputTokens-u.CacheWriteTokens {
			u.InputTokens = -1
		} else {
			u.InputTokens += u.CachedInputTokens + u.CacheWriteTokens
		}
	}
	return u
}

func geminiUsage(m object) (Usage, bool) {
	if m == nil {
		return Usage{InputTokens: -1, OutputTokens: -1}, false
	}
	pick := func(camel, snake string, fallback int64) int64 {
		if _, ok := m[camel]; ok {
			return optionalOrNull(m, camel, fallback)
		}
		return optionalOrNull(m, snake, fallback)
	}
	prompt := pick("promptTokenCount", "prompt_token_count", -1)
	cached := pick("cachedContentTokenCount", "cached_content_token_count", 0)
	candidates := pick("candidatesTokenCount", "candidates_token_count", 0)
	toolUse := pick("toolUsePromptTokenCount", "tool_use_prompt_token_count", 0)
	thoughts := pick("thoughtsTokenCount", "thoughts_token_count", 0)
	valid := prompt >= 0 && cached >= 0 && cached <= prompt && candidates >= 0 && toolUse >= 0 && thoughts >= 0
	input := prompt
	if input >= 0 && toolUse >= 0 {
		if input > math.MaxInt64-toolUse {
			input = -1
			valid = false
		} else {
			input += toolUse
		}
	}
	output := candidates
	if output >= 0 && thoughts >= 0 {
		if output > math.MaxInt64-thoughts {
			output = -1
			valid = false
		} else {
			output += thoughts
		}
	}
	// Gemini includes cached tokens in promptTokenCount. Total includes both
	// tool-use prompts and thoughts. ProtoJSON may omit zero-valued counters.
	if m["totalTokenCount"] != nil || m["total_token_count"] != nil {
		total := pick("totalTokenCount", "total_token_count", -1)
		valid = valid && total >= input && total-input == output
	}
	return Usage{
		InputTokens:       input,
		CachedInputTokens: cached,
		CacheWriteTokens:  0,
		OutputTokens:      output,
		ReasoningTokens:   thoughts,
	}, valid
}

func (o *Observer) recordUsage(value any, terminal bool) {
	m, _ := value.(object)
	var u Usage
	valid := true
	switch o.format {
	case anthropic:
		u = o.anthropicUsage(m)
	case gemini:
		u, valid = geminiUsage(m)
		// A cumulative snapshot must cover both the observed content and all
		// previously confirmed counts, including those in usage-only frames.
		valid = valid && (!o.facts.Output || u.OutputTokens > 0) &&
			u.InputTokens >= o.cumulative.InputTokens && u.OutputTokens >= o.cumulative.OutputTokens &&
			u.CachedInputTokens >= o.cumulative.CachedInputTokens
		if valid {
			o.cumulative = u
		}
	default:
		u, valid = o.openAIUsage(m)
	}
	valid = valid && u.InputTokens >= 0 && u.OutputTokens >= 0 && u.CachedInputTokens >= 0 && u.CacheWriteTokens >= 0 && u.ReasoningTokens >= 0
	cacheClamped := u.CachedInputTokens > max(0, u.InputTokens) || u.CacheWriteTokens > max(0, u.InputTokens)-max(0, u.CachedInputTokens)
	if o.summarySeen && !terminal && valid && !cacheClamped {
		return
	}
	o.summarySeen = o.summarySeen || terminal
	f := &o.facts
	o.usageReady = valid && !cacheClamped
	f.UsageClamped = false
	f.UsageInvalid = u.InputTokens < 0 && u.OutputTokens < 0
	if f.UsageInvalid {
		f.Usage = nil
		f.UsageState = "invalid"
		return
	}
	// Missing counters have display placeholders only; never price a repaired snapshot.
	u.InputTokens = max(0, u.InputTokens)
	u.OutputTokens = max(0, u.OutputTokens)
	f.UsageClamped = cacheClamped || u.ReasoningTokens > u.OutputTokens
	u.CachedInputTokens = min(max(0, u.CachedInputTokens), u.InputTokens)
	u.CacheWriteTokens = min(max(0, u.CacheWriteTokens), u.InputTokens-u.CachedInputTokens)
	u.ReasoningTokens = min(max(0, u.ReasoningTokens), u.OutputTokens)
	f.Usage = &u
	f.UsageState = "partial"
	if terminal && o.usageReady {
		f.UsageState = "final"
	}
}

func parseDurationSeconds(v any) string {
	n, ok := v.(json.Number)
	if !ok {
		return ""
	}
	s := n.String()
	if s == "" || s[0] == '-' {
		return ""
	}
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		s = s[:i]
	}
	if strings.Trim(s, "0.") == "" {
		return ""
	}
	return n.String()
}
