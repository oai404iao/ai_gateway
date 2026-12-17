//! Safe, terminal request-log data emitted by the data plane.

use chrono::{DateTime, Utc};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::{ApiFormat, ApiOperation};

/// A single idempotent request-log row. It deliberately excludes request
/// bodies, successful response bodies, headers, and credentials. Failed
/// requests may retain a bounded, cleaned upstream response detail or
/// gateway/transport diagnostic for operator troubleshooting.
#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct RequestLogEvent {
    pub id: Uuid,
    pub started_at: DateTime<Utc>,
    pub completed_at: DateTime<Utc>,
    pub user_id: Uuid,
    pub api_key_id: Uuid,
    pub request_source: RequestLogSource,
    pub api_format: ApiFormat,
    pub api_operation: ApiOperation,
    pub request_protocol: RequestProtocol,
    pub client_model: String,
    /// Explicit reasoning effort sent to upstream (or client-requested when
    /// unrouted/rejected). Missing and unrecognized request shapes remain `None`.
    pub reasoning_effort: Option<String>,
    /// Normalized `service_tier` sent to upstream (or client-requested when
    /// unrouted/rejected). `None` for operations without service tier support.
    #[serde(default)]
    pub requested_service_tier: Option<String>,
    /// Effective `service_tier` used for billing after upstream response
    /// observation. `None` when not applicable.
    #[serde(default)]
    pub service_tier: Option<String>,
    pub upstream_model: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub response_model: Option<String>,
    pub model_rule_id: Option<Uuid>,
    pub channel_group_id: Option<Uuid>,
    pub channel_id: Option<Uuid>,
    /// Credential selected at dispatch; null for unauthenticated routes.
    #[serde(deserialize_with = "Option::deserialize")]
    pub upstream_credential_id: Option<Uuid>,
    pub model_id: Option<Uuid>,
    pub outcome: RequestLogOutcome,
    pub response_status_code: Option<u16>,
    pub ttft_ms: Option<i32>,
    pub total_duration_ms: i32,
    pub billing: Option<RequestBilling>,
    pub error_code: Option<String>,
    #[serde(deserialize_with = "Option::deserialize")]
    pub error_summary: Option<String>,
}

/// Identifies client requests and the system's periodic direct upstream tests.
#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum RequestLogSource {
    Client,
    ScheduledTest,
}

impl RequestLogSource {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Client => "client",
            Self::ScheduledTest => "scheduled_test",
        }
    }
}

/// Client-visible transport used for one logical request.
#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum RequestProtocol {
    NonStream,
    Sse,
    #[serde(rename = "websocket")]
    WebSocket,
}

impl RequestProtocol {
    #[must_use]
    pub const fn from_http_streamed(streamed: bool) -> Self {
        if streamed { Self::Sse } else { Self::NonStream }
    }

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::NonStream => "non_stream",
            Self::Sse => "sse",
            Self::WebSocket => "websocket",
        }
    }
}

/// Tokens and price facts recorded with one terminal selected-route request.
/// Price fields are copied from the immutable route snapshot rather than read
/// from the mutable `models` table after the response has completed.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
pub struct RequestBilling {
    pub usage: Option<RequestUsage>,
    pub price: RequestPriceSnapshot,
    pub cost_amount: Option<Decimal>,
    pub output_tokens_per_second: Option<Decimal>,
    /// True when a recurring time window selected a multiplier above one at
    /// the logical request start time.
    pub peak_pricing: bool,
}

/// Canonical input/output totals include their cache/reasoning subsets.
#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
pub struct RequestUsage {
    pub input_tokens: i64,
    pub cached_input_tokens: i64,
    pub cache_write_tokens: i64,
    pub output_tokens: i64,
    /// Subset of `output_tokens` spent on model reasoning.
    pub reasoning_tokens: i64,
}

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
pub struct RequestPriceSnapshot {
    pub currency: String,
    pub price_unit_tokens: i64,
    pub price_effective_at: DateTime<Utc>,
    pub input_unit_price: Decimal,
    pub cached_input_unit_price: Decimal,
    pub cache_write_unit_price: Decimal,
    pub output_unit_price: Decimal,
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum RequestLogOutcome {
    Succeeded,
    Failed,
    Rejected,
    Cancelled,
}

impl RequestLogOutcome {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Succeeded => "succeeded",
            Self::Failed => "failed",
            Self::Rejected => "rejected",
            Self::Cancelled => "cancelled",
        }
    }

    #[must_use]
    pub const fn forces_zero_cost(self) -> bool {
        matches!(self, Self::Failed | Self::Cancelled)
    }
}

impl RequestLogEvent {
    #[must_use]
    pub fn effective_cost_amount(&self) -> Option<Decimal> {
        if self.outcome.forces_zero_cost() {
            Some(Decimal::ZERO)
        } else {
            self.billing
                .as_ref()
                .and_then(|billing| billing.cost_amount)
        }
    }
}
