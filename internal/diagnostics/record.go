package diagnostics

import (
	"net/http"
	"slices"
	"time"

	"github.com/oai404iao/ai_gateway/internal/ledger"
)

type record struct {
	ID        string    `json:"request_id"`
	At        time.Time `json:"captured_at"`
	Trigger   string    `json:"trigger_kind"`
	Operation string    `json:"api_operation"`
	Protocol  string    `json:"request_protocol"`
	Outcome   string    `json:"outcome"`
	Status    int       `json:"status_code"`
	Code      string    `json:"error_code,omitempty"`
}

var operations = []string{"responses", "responses-ws", "chat_completion", "web_search", "images_generation", "images_edit", "unknown"}
var protocols = []string{"sse", "websocket", "non_stream", "unknown"}
var triggers = []string{"succeeded_without_usage", "upstream_http_error", "stream_terminal_error", "plugin_or_policy_error", "usage_clamped", "oversized_sse_frame"}
var codes = []string{"upstream_http_error", "upstream_error", "upstream_unavailable", "upstream_body_error", "upstream_sse_error", "invalid_interrupt_event", "stream_idle_timeout", "response_transform_failed", "unsupported_upstream_content_encoding", "invalid_upstream_websocket_message", "websocket_message_too_large", "oversized_sse_frame", "usage_clamped", "previous_response_not_found"}

func (v record) valid() bool {
	return !v.At.IsZero() && slices.Contains(triggers, v.Trigger) && slices.Contains(operations, v.Operation) && slices.Contains(protocols, v.Protocol) && slices.Contains([]string{"failed", "rejected", "succeeded"}, v.Outcome) && (v.Code == "" || slices.Contains(codes, v.Code))
}

func project(e ledger.Event) (record, bool) {
	v := record{ID: e.ID, Operation: e.Operation, Protocol: e.Protocol, Outcome: e.Outcome, Status: e.StatusCode}
	if !slices.Contains(operations, v.Operation) {
		v.Operation = "unknown"
	}
	if !slices.Contains(protocols, v.Protocol) {
		v.Protocol = "unknown"
	}
	if slices.Contains(codes, e.ErrorCode) {
		v.Code = e.ErrorCode
	}
	switch v.Outcome {
	case "failed", "rejected":
		switch v.Code {
		case "upstream_body_error", "upstream_sse_error", "stream_idle_timeout", "invalid_upstream_websocket_message", "invalid_interrupt_event":
			v.Trigger = "stream_terminal_error"
		case "oversized_sse_frame":
			v.Trigger = "oversized_sse_frame"
		case "upstream_http_error", "upstream_error":
			v.Trigger = "upstream_http_error"
		default:
			v.Trigger = "plugin_or_policy_error"
			if v.Code == "" && v.Status >= 400 {
				v.Trigger = "upstream_http_error"
			}
		}
	case "succeeded":
		switch {
		case v.Code == "oversized_sse_frame":
			v.Trigger = v.Code
		case e.Usage == nil && v.Operation != "web_search":
			v.Trigger = "succeeded_without_usage"
		case v.Code == "usage_clamped":
			v.Trigger = v.Code
		default:
			return record{}, false
		}
	default:
		return record{}, false
	}
	return v, true
}

func (v record) view() map[string]any {
	// Use status text rather than provider-controlled summaries, which may echo credentials or prompts.
	details := map[string]any{"redacted": true}
	if v.Code != "" {
		details["error_code"] = v.Code
	}
	if v.Status >= 400 && v.Status <= 599 {
		details["error_summary"] = http.StatusText(v.Status)
	}
	return map[string]any{"request_id": v.ID, "captured_at": v.At, "trigger_kind": v.Trigger, "api_operation": v.Operation, "request_protocol": v.Protocol, "outcome": v.Outcome, "usage_diagnostic": details}
}
