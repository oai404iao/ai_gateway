package relay

import (
	"cmp"
	"fmt"
)

var gatewayErrors = map[string]string{
	"upstream_unavailable":                  "The selected upstream channel could not be reached.",
	"connect_timeout":                       problem("connect_timeout").Message,
	"response_header_timeout":               problem("response_header_timeout").Message,
	"upstream_content_encoding_unsupported": "The upstream response used an unsupported content encoding.",
	"upstream_body_error":                   "The upstream response body ended with a transport or protocol error.",
	"stream_idle_timeout":                   "The upstream response stream was idle for too long.",
	"response_transform_failed":             "The upstream response transform could not be applied.",
	"websocket_unavailable":                 "No upstream WebSocket route is currently available.",
	"upstream_websocket_handshake_failed":   "The upstream rejected the WebSocket handshake.",
	"previous_response_not_found":           "The previous response state is unavailable on the upstream WebSocket.",
	"connection_limit_reached":              "The upstream WebSocket connection limit was reached.",
	"invalid_request":                       "The upstream request was invalid.",
	"websocket_message_too_large":           "The WebSocket message exceeded the size limit.",
	"invalid_upstream_websocket_message":    "The upstream sent an invalid WebSocket message.",
	"invalid_interrupt_event":               "The WebSocket interruption event was invalid.",
	"response_interrupt_send_failed":        "The WebSocket interruption could not be delivered.",
	"ambiguous_response_id":                 "The WebSocket response ID was ambiguous.",
}

func (q *request) logError() (string, string) {
	e := &q.ev
	if e.Outcome == "succeeded" {
		return "", ""
	}
	code, summary := q.fallbackError()
	return cmp.Or(q.facts.ErrorCode, code), cmp.Or(q.facts.ErrorSummary, summary)
}

func (q *request) fallbackError() (string, string) {
	e := &q.ev
	if e.Outcome == "cancelled" {
		return "client_cancelled", "The downstream client disconnected before the request completed."
	}
	if summary, ok := gatewayErrors[e.ErrorCode]; ok {
		return e.ErrorCode, summary
	}
	if q.facts.MissingTerminal {
		return "upstream_body_error", "The upstream stream ended without a terminal event."
	}
	switch {
	case e.Protocol == "websocket":
		return "upstream_error", "The upstream WebSocket reported an error."
	case e.StatusCode >= 300:
		return "upstream_http_error", fmt.Sprintf("The upstream returned HTTP %d.", e.StatusCode)
	case e.Protocol == "sse" || q.facts.Terminal == "failed":
		return "upstream_sse_error", "The upstream stream reported an application-level error."
	default:
		return "upstream_error", "The upstream request failed."
	}
}
