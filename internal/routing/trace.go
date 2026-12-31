package routing

import "time"

type SelectionTrace struct {
	Excluded        map[string]int `json:"excluded,omitempty"`
	EarliestRetryAt *time.Time     `json:"earliest_retry_at,omitempty"`
}

func (t *SelectionTrace) Exclude(reason string, until *time.Time) {
	if t == nil {
		return
	}
	switch reason {
	case "binding", "unauthorized", "client_not_allowed", "session_required", "session_locked", "tried", "same_path", "same_resource", "protocol", "fresh_connection_required",
		"script_load", "path_cooling", "execution_cooling", "path_half_open", "execution_half_open",
		"auth", "model", "rate_limit", "upstream_quota", "subscription", "credits", "spend_cap", "credits_path_rejected",
		"quota_unknown", "no_permitted_source", "funding", "threshold", "limit", "balance", "balance_expired":
	default:
		return
	}
	if t.Excluded == nil {
		t.Excluded = make(map[string]int)
	}
	t.Excluded[reason]++
	if until != nil && (t.EarliestRetryAt == nil || until.Before(*t.EarliestRetryAt)) {
		t.EarliestRetryAt = until
	}
}
