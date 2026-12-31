package relay

import (
	"cmp"
	"fmt"
)

var gatewayErrors = map[string]string{
	"unsupported_conversion":               "The selected target cannot preserve the request.",
	"script_apply_failed":                  "The configured request script failed.",
	"script_busy":                          "Script capacity is unavailable.",
	"session_id_required":                  problem("session_id_required").Message,
	"session_route_busy":                   problem("session_route_busy").Message,
	"session_channel_unavailable":          problem("session_channel_unavailable").Message,
	"session_routing_unavailable":          problem("session_routing_unavailable").Message,
	"session_identity_mapping_unavailable": problem("session_identity_mapping_unavailable").Message,

	"server_shutting_down":                  "The gateway is shutting down.",
	"configuration_unavailable":             problem("configuration_unavailable").Message,
	"accounting_unavailable":                problem("accounting_unavailable").Message,
	"image_body_spool_unavailable":          problem("image_body_spool_unavailable").Message,
	"invalid_api_key":                       problem("invalid_api_key").Message,
	"permission_denied":                     problem("permission_denied").Message,
	"model_not_found":                       problem("model_not_found").Message,
	"insufficient_quota":                    problem("insufficient_quota").Message,
	"no_healthy_channel":                    problem("no_healthy_channel").Message,
	"upstream_unavailable":                  "The selected upstream channel could not be reached.",
	"connect_timeout":                       problem("connect_timeout").Message,
	"transport_timeout":                     problem("transport_timeout").Message,
	"upstream_upload_timeout":               problem("upstream_upload_timeout").Message,
	"response_header_timeout":               problem("response_header_timeout").Message,
	"upstream_content_encoding_unsupported": "The upstream response used an unsupported content encoding.",
	"upstream_body_error":                   "The upstream response body ended with a transport or protocol error.",
	"downstream_write_timeout":              "The downstream write timed out.",
	"downstream_write_failed":               "The downstream write failed.",
	"upstream_incomplete":                   "The upstream stream ended without a terminal event.",
	"upstream_idle_timeout":                 "The upstream response stream was idle for too long.",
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

func (q *attempt) logError() (string, string) {
	e := &q.ev
	if e.Outcome == "succeeded" {
		return "", ""
	}
	code, summary := q.fallbackError()
	return cmp.Or(q.facts.ErrorCode, code), cmp.Or(q.facts.ErrorSummary, summary)
}

func (q *attempt) fallbackError() (string, string) {
	e := &q.ev
	if e.ErrorCode == "server_shutting_down" {
		return e.ErrorCode, gatewayErrors[e.ErrorCode]
	}
	if e.Outcome == "cancelled" {
		return "client_disconnected", "The downstream client disconnected before the request completed."
	}
	if summary, ok := gatewayErrors[e.ErrorCode]; ok {
		return e.ErrorCode, summary
	}
	if q.facts.Malformed && e.UpstreamOutcome == "incomplete" {
		return "upstream_body_error", gatewayErrors["upstream_body_error"]
	}
	if q.facts.MissingTerminal {
		return "upstream_incomplete", gatewayErrors["upstream_incomplete"]
	}
	switch {
	case e.Protocol == "websocket":
		return "upstream_error", "The upstream WebSocket reported an error."
	case e.StatusCode >= 300:
		return "upstream_http_error", fmt.Sprintf("The upstream returned HTTP %d.", e.StatusCode)
	case e.Protocol == "sse":
		return "upstream_sse_error", "The upstream stream reported an application-level error."
	default:
		return "upstream_error", "The upstream request failed."
	}
}
