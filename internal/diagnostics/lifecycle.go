package diagnostics

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/routing"
)

const maxAttempts = 16

type AttemptSummary struct {
	CheckedGeneration uint64     `json:"checked_generation,omitempty"`
	Priority          int        `json:"priority"`
	Pick              string     `json:"pick,omitempty"`
	HalfOpen          string     `json:"half_open,omitempty"`
	FailureKind       string     `json:"failure_kind,omitempty"`
	FailureScope      string     `json:"failure_scope,omitempty"`
	CooldownUntil     *time.Time `json:"cooldown_until,omitempty"`
	Retry             string     `json:"retry,omitempty"`
	StopReason        string     `json:"stop_reason,omitempty"`
	Number            int        `json:"number"`
	ChannelID         string     `json:"channel_id"`
	Provider          string     `json:"provider"`
	UpstreamModel     string     `json:"upstream_model"`
	Transport         string     `json:"transport"`
	StartedAt         time.Time  `json:"started_at"`
	DurationMS        int        `json:"duration_ms"`
	DispatchState     string     `json:"dispatch_state"`
	StatusCode        int        `json:"status_code,omitempty"`
	ErrorCode         string     `json:"error_code,omitempty"`
	RetryReason       string     `json:"retry_reason,omitempty"`
}

type Lifecycle struct {
	ClientKind          string `json:"client_kind,omitempty"`
	SessionSource       string `json:"session_source,omitempty"`
	BindingDecision     string `json:"binding_decision,omitempty"`
	UpstreamSessionMode string `json:"upstream_session_mode,omitempty"`
	PlanGeneration      uint64 `json:"plan_generation,omitempty"`
	routing.SelectionTrace
	RoutingStop string `json:"routing_stop,omitempty"`
	attempts    []AttemptSummary
	truncated   bool
	DrainReason string `json:"drain_reason,omitempty"`
	UsageSource string `json:"usage_source,omitempty"`

	// Offsets from request start. A measured zero is distinct from an unobserved event.
	AdmittedMS         *int `json:"admitted_ms,omitempty"`
	RoutedMS           *int `json:"routed_ms,omitempty"`
	DispatchedMS       *int `json:"dispatched_ms,omitempty"`
	UpstreamHeadersMS  *int `json:"upstream_headers_ms,omitempty"`
	TTFEMS             *int `json:"ttfe_ms,omitempty"`
	TTFTMS             *int `json:"ttft_ms,omitempty"`
	FirstWriteMS       *int `json:"first_write_ms,omitempty"`
	UpstreamTerminalMS *int `json:"upstream_terminal_ms,omitempty"`
	DeliveryEndMS      *int `json:"delivery_end_ms,omitempty"`

	PrepareMS    *int `json:"prepare_ms,omitempty"`
	TTFBMS       *int `json:"ttfb_ms,omitempty"`
	GenerationMS *int `json:"generation_ms,omitempty"`
	DeliveryMS   *int `json:"delivery_ms,omitempty"`
	DrainMS      *int `json:"drain_ms,omitempty"`
}

func (l *Lifecycle) BindingFailure(code string) {
	switch code {
	case "session_id_required", "session_channel_unavailable", "session_route_busy", "session_routing_unavailable":
		l.BindingDecision = code
	}
}

func label(s string) string {
	if len(s) > 128 || strings.ContainsAny(s, " \t\r\n") {
		return ""
	}
	return s
}

func (l *Lifecycle) AddAttempt(a AttemptSummary) {
	a.Pick = label(a.Pick)
	a.HalfOpen = label(a.HalfOpen)
	a.FailureKind = label(a.FailureKind)
	a.FailureScope = label(a.FailureScope)
	a.Retry = label(a.Retry)
	a.StopReason = label(a.StopReason)
	a.ChannelID = label(a.ChannelID)
	a.Provider = label(a.Provider)
	a.Transport = label(a.Transport)
	a.DispatchState = label(a.DispatchState)
	a.ErrorCode = label(a.ErrorCode)
	a.RetryReason = label(a.RetryReason)
	if len(a.UpstreamModel) > 1200 {
		a.UpstreamModel = ""
	}
	if len(l.attempts) == maxAttempts {
		l.truncated = true
		l.attempts[maxAttempts-1] = a
		return
	}
	l.attempts = append(l.attempts, a)
}

func (l Lifecycle) snapshot() (json.RawMessage, error) {
	if l.attempts == nil {
		l.attempts = []AttemptSummary{}
	}
	l.RoutingStop = label(l.RoutingStop)
	l.DrainReason = label(l.DrainReason)
	l.UsageSource = label(l.UsageSource)
	return json.Marshal(struct {
		Lifecycle
		Attempts  []AttemptSummary `json:"attempts"`
		Truncated bool             `json:"attempts_truncated"`
	}{l, l.attempts, l.truncated})
}
