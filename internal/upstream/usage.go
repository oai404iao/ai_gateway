package upstream

import (
	"encoding/json"
	"math"
)

type Usage struct {
	InputTokens       int64 `json:"input_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens"`
	CacheWriteTokens  int64 `json:"cache_write_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	ReasoningTokens   int64 `json:"reasoning_tokens"`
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
	if m[key] == nil {
		return fallback
	}
	return token(m[key])
}

func openAIUsage(m object, chat bool) (*Usage, bool) {
	in, out := "input_tokens", "output_tokens"
	if chat {
		in, out = "prompt_tokens", "completion_tokens"
	}
	input, ok := details(m[in+"_details"])
	if !ok {
		return nil, false
	}
	output, ok := details(m[out+"_details"])
	if !ok {
		return nil, false
	}
	cached := optional(input, "cached_tokens", 0)
	created := optional(input, "cache_creation_tokens", 0)
	if cached < 0 || created < 0 {
		return nil, false
	}
	if chat {
		if optional(m, "prompt_cache_miss_tokens", 0) < 0 {
			return nil, false
		}
		cached = optional(m, "prompt_cache_hit_tokens", cached)
	}
	u := Usage{InputTokens: token(m[in]), OutputTokens: token(m[out]), CachedInputTokens: cached, CacheWriteTokens: optional(input, "cache_write_tokens", created), ReasoningTokens: optional(output, "reasoning_tokens", 0)}
	if u.InputTokens < 0 || u.OutputTokens < 0 || u.CachedInputTokens < 0 || u.CacheWriteTokens < 0 || u.ReasoningTokens < 0 {
		return nil, false
	}
	before := u
	u.CachedInputTokens = min(u.CachedInputTokens, u.InputTokens)
	u.CacheWriteTokens = min(u.CacheWriteTokens, u.InputTokens)
	u.ReasoningTokens = min(u.ReasoningTokens, u.OutputTokens)
	return &u, u != before
}

// Anthropic sends cumulative snapshots. A malformed counter stays unknown until replaced.
func (o *Observer) anthropicUsage(m object) *Usage {
	a := &o.cumulative
	if m == nil {
		*a = Usage{InputTokens: -1, OutputTokens: -1, CachedInputTokens: -1, CacheWriteTokens: -1}
		return nil
	}
	if v, ok := m["input_tokens"]; ok {
		a.InputTokens = token(v)
	}
	if v, ok := m["output_tokens"]; ok {
		a.OutputTokens = token(v)
	}
	a.CachedInputTokens = optional(m, "cache_read_input_tokens", a.CachedInputTokens)
	a.CacheWriteTokens = optional(m, "cache_creation_input_tokens", a.CacheWriteTokens)
	if a.InputTokens < 0 || a.OutputTokens < 0 || a.CachedInputTokens < 0 || a.CacheWriteTokens < 0 || a.InputTokens > math.MaxInt64-a.CachedInputTokens-a.CacheWriteTokens {
		return nil
	}
	u := *a
	u.InputTokens += u.CachedInputTokens + u.CacheWriteTokens
	return &u
}

func (o *Observer) recordUsage(value any, terminal bool) {
	m, _ := value.(object)
	var u *Usage
	var clamped bool
	if o.format == anthropic {
		u = o.anthropicUsage(m)
	} else {
		u, clamped = openAIUsage(m, o.format == chat)
	}
	if terminal || !o.summarySeen || u == nil {
		o.facts.Usage = u
		o.facts.UsageInvalid = u == nil
	}
	if terminal {
		o.summarySeen = true
		o.facts.UsageClamped = false
	}
	o.facts.UsageClamped = o.facts.UsageClamped || clamped
}
