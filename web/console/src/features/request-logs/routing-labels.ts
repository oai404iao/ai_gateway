import type { KnownI18nKey } from "@/app/i18n";

export const pick = {
  weighted_random: "Weighted random",
  weighted_round_robin: "Weighted round-robin",
  strict: "Strict session binding",
  affinity: "Session affinity",
  resume: "Original WebSocket connection",
} as const;

export const halfOpen = {
  path: "Network path",
  execution: "Model execution",
  both: "Network path and model execution",
} as const;

export const failureKind = {
  connection_failure: "Connection failed",
  execution_failure: "Model execution failed",
  resource_rejection: "Resource rejected",
  upstream_rejection: "Upstream rejected the request",
  prepare_failed: "Request preparation failed",
  candidate_unavailable: "Candidate unavailable",
  transport_error: "Transport error",
  delivery_failure: "Client delivery failed",
  cancelled: "Request cancelled or timed out",
} as const;

const resource = {
  auth: "Upstream authentication",
  model: "Upstream model",
  rate_limit: "Operation rate limit",
  upstream_quota: "Upstream quota",
  subscription: "Subscription quota",
  credits: "Extra credits",
  spend_cap: "Spending cap",
} as const;

export const failureScope = {
  ...resource,
  path: "Network path",
  execution: "Model execution",
  candidate: "Current candidate",
  request: "Current request",
} as const;

export const retry = {
  reselect: "Reselect before sending",
  other_path: "Retry on another path",
  other_candidate: "Retry with another candidate",
  stop: "Stop retrying",
} as const;

const sessionStops = {
  previous_response_not_found: "Previous response not found",
  session_id_required: "Session ID required",
  session_channel_unavailable: "Locked channel unavailable",
  session_route_busy: "Session route busy",
  session_routing_unavailable: "Session routing unavailable",
} as const;

export const stopReason = {
  ...sessionStops,
  configuration_unavailable: "Configuration unavailable",
  invalid_api_key: "Invalid API key",
  insufficient_quota: "Insufficient quota",
  model_not_found: "Model not found or unavailable",
  permission_denied: "Not authorized",
  no_healthy_channel: "No healthy channel",
  accounting_unavailable: "Accounting unavailable",
  success: "Request succeeded",
  cancelled: "Request cancelled or timed out",
  shutdown: "Gateway shutting down",
  committed: "Client response committed",
  draining: "Draining upstream response",
  continuation: "Continuation cannot switch routes",
  strict_binding: "Strict session binding",
  ws_handshake: "WebSocket handshake rejected",
  ws_sent: "WebSocket create already sent",
  status_not_configured: "Status not on retry list",
  provider_policy: "Provider disallows replay",
  body_not_replayable: "Request body cannot be replayed",
  disabled: "Automatic retry disabled",
  budget_exhausted: "Retry limit reached",
  unknown_dispatch: "Upstream execution uncertain",
  no_alternative: "No eligible alternative",
  prepare_failed: "Request preparation failed",
  delivery_failure: "Client delivery failed",
  response_started: "Response already started",
} as const;

const access = {
  unauthorized: "Not authorized",
  client_not_allowed: "Client not allowed",
} as const;

export const routingStop = {
  ...access,
  ...sessionStops,
  no_route: "No matching route",
  websocket_unavailable: "WebSocket unavailable",
  no_candidate: "No eligible candidate",
} as const;

export const exclusion = {
  ...access,
  ...resource,
  binding: "Session binding mismatch",
  session_required: "Session ID required",
  session_locked: "This request requires another channel",
  tried: "Already attempted",
  same_path: "Same failed network path",
  same_resource: "Same restricted resource",
  protocol: "Protocol mismatch",
  fresh_connection_required: "New connection required",
  path_cooling: "Network path cooling down",
  execution_cooling: "Model execution cooling down",
  path_half_open: "Network path trial in progress",
  execution_half_open: "Model execution trial in progress",
  credits_path_rejected: "Credits path rejected",
  quota_unknown: "Quota unknown",
  no_permitted_source: "No permitted funding source",
  funding: "Funding source unavailable",
  threshold: "Quota threshold reached",
  limit: "Quota limit",
  balance: "Balance unavailable",
  balance_expired: "Balance expired",
} as const;

export function routingLabel(labels: Record<string, KnownI18nKey>, code: string): KnownI18nKey {
  return Object.hasOwn(labels, code) ? labels[code] : "Unknown";
}
