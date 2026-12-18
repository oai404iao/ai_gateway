use std::{
    sync::Arc,
    time::{Duration, Instant},
};

use axum::{
    body::Bytes,
    http::{HeaderMap, StatusCode},
};
use rust_decimal::Decimal;
use uuid::Uuid;

use super::{
    ProxyError,
    request_parsing::{RequestLogMetadata, UpstreamRequestFacts},
    response_stream::{completed_transport_outcome, sse_terminal_request_outcome},
};
use crate::{
    admission::AdmissionLease,
    application::{
        AutomaticDisableService, DiagnosticRecord, DiagnosticTriggerKind, DiagnosticsRecorder,
        ErrorKeywordMatcher, RequestBillingFactors, RequestLogSink,
        diagnostics::{BoundedBodyCapture, StreamTailBuffer},
        request_billing,
        usage::{ObservationConfig, ResponseErrorDetails, ResponseObservation, SseTerminalOutcome},
    },
    domain::{
        ApiFormat, ApiOperation, AutomaticDisableSettings, AutomaticDisableTrigger,
        CompiledAdvancedBilling, CompiledApiKey, CompiledChannel, CompiledModelRule,
        DiagnosticsSettings, MAX_REQUEST_RETRIES, ModelPriceSnapshot, RequestLogEvent,
        RequestLogOutcome, RequestLogSource, RequestProtocol, effective_service_tier,
    },
    routing::{ChannelLease, SessionAffinitySelection},
};

#[derive(Clone, Copy)]
pub(super) enum PreHeaderFailure {
    ConnectionFailure,
    ConnectTimeout,
    ResponseHeaderTimeout,
}

const INLINE_ATTEMPTED_CANDIDATES: usize = MAX_REQUEST_RETRIES as usize + 1;

pub(super) struct AttemptedCandidateSlots {
    inline: [usize; INLINE_ATTEMPTED_CANDIDATES],
    len: usize,
    overflow: Option<Vec<usize>>,
}

impl AttemptedCandidateSlots {
    pub(super) const fn new() -> Self {
        Self {
            inline: [usize::MAX; INLINE_ATTEMPTED_CANDIDATES],
            len: 0,
            overflow: None,
        }
    }

    pub(super) fn push(&mut self, candidate_slot: usize) {
        if let Some(slots) = &mut self.overflow {
            slots.push(candidate_slot);
            return;
        }
        if self.len < self.inline.len() {
            self.inline[self.len] = candidate_slot;
            self.len += 1;
            return;
        }
        let mut slots = Vec::with_capacity(self.inline.len().saturating_mul(2));
        slots.extend_from_slice(&self.inline);
        slots.push(candidate_slot);
        self.overflow = Some(slots);
    }

    pub(super) fn as_slice(&self) -> &[usize] {
        self.overflow.as_deref().unwrap_or(&self.inline[..self.len])
    }
}

impl PreHeaderFailure {
    pub(super) const fn outcome(self) -> RequestOutcome {
        match self {
            Self::ConnectionFailure => RequestOutcome::UpstreamUnavailable,
            Self::ConnectTimeout => RequestOutcome::ConnectTimeout,
            Self::ResponseHeaderTimeout => RequestOutcome::ResponseHeaderTimeout,
        }
    }

    pub(super) fn proxy_error(self) -> ProxyError {
        match self {
            Self::ConnectionFailure => ProxyError::upstream_unavailable(),
            Self::ConnectTimeout => ProxyError::connect_timeout(),
            Self::ResponseHeaderTimeout => ProxyError::response_header_timeout(),
        }
    }

    pub(super) const fn error_code(self) -> &'static str {
        match self {
            Self::ConnectionFailure => "upstream_unavailable",
            Self::ConnectTimeout => "connect_timeout",
            Self::ResponseHeaderTimeout => "response_header_timeout",
        }
    }

    pub(super) fn record_health(self, completion: &mut CompletionGuard) {
        match self {
            Self::ConnectionFailure | Self::ConnectTimeout => completion.connection_failed(),
            Self::ResponseHeaderTimeout => completion.probe_failed(),
        }
    }
}

#[derive(Clone, Copy)]
pub(super) enum RequestOutcome {
    Succeeded,
    UpstreamHttpError,
    UpstreamSseError,
    WebSocketUnavailable,
    WebSocketStateLost,
    ConnectTimeout,
    ResponseHeaderTimeout,
    UpstreamUnavailable,
    UpstreamContentEncodingUnsupported,
    UpstreamBodyError,
    StreamIdleTimeout,
    ResponseTransformFailed,
    Cancelled,
    ClientRequestError,
}

impl RequestOutcome {
    const fn tracing_outcome(self) -> &'static str {
        match self {
            Self::Succeeded => "succeeded",
            Self::UpstreamHttpError => "upstream_http_error",
            Self::UpstreamSseError => "upstream_sse_error",
            Self::WebSocketUnavailable => "websocket_unavailable",
            Self::WebSocketStateLost => "websocket_state_lost",
            Self::ConnectTimeout => "connect_timeout",
            Self::ResponseHeaderTimeout => "response_header_timeout",
            Self::UpstreamUnavailable => "upstream_unavailable",
            Self::UpstreamContentEncodingUnsupported => "upstream_content_encoding_unsupported",
            Self::UpstreamBodyError => "upstream_body_error",
            Self::StreamIdleTimeout => "stream_idle_timeout",
            Self::ResponseTransformFailed => "response_transform_failed",
            Self::Cancelled => "cancelled",
            Self::ClientRequestError => "client_request_error",
        }
    }

    const fn log_outcome(self) -> RequestLogOutcome {
        match self {
            Self::Succeeded => RequestLogOutcome::Succeeded,
            Self::Cancelled => RequestLogOutcome::Cancelled,
            Self::UpstreamHttpError
            | Self::UpstreamSseError
            | Self::WebSocketUnavailable
            | Self::WebSocketStateLost
            | Self::ConnectTimeout
            | Self::ResponseHeaderTimeout
            | Self::UpstreamUnavailable
            | Self::UpstreamContentEncodingUnsupported
            | Self::UpstreamBodyError
            | Self::StreamIdleTimeout
            | Self::ResponseTransformFailed
            | Self::ClientRequestError => RequestLogOutcome::Failed,
        }
    }

    pub(super) const fn error_code(self) -> Option<&'static str> {
        match self {
            Self::Succeeded => None,
            Self::UpstreamHttpError => Some("upstream_http_error"),
            Self::UpstreamSseError => Some("upstream_sse_error"),
            Self::WebSocketUnavailable => Some("websocket_unavailable"),
            Self::WebSocketStateLost => Some("previous_response_not_found"),
            Self::ConnectTimeout => Some("connect_timeout"),
            Self::ResponseHeaderTimeout => Some("response_header_timeout"),
            Self::UpstreamUnavailable => Some("upstream_unavailable"),
            Self::UpstreamContentEncodingUnsupported => {
                Some("upstream_content_encoding_unsupported")
            }
            Self::UpstreamBodyError => Some("upstream_body_error"),
            Self::StreamIdleTimeout => Some("stream_idle_timeout"),
            Self::ResponseTransformFailed => Some("response_transform_failed"),
            Self::Cancelled => Some("client_cancelled"),
            Self::ClientRequestError => Some("invalid_request"),
        }
    }

    pub(super) fn default_error_summary(self, upstream_status: Option<u16>) -> Option<String> {
        let summary = match self {
            Self::Succeeded => return None,
            Self::UpstreamHttpError => {
                return Some(upstream_status.map_or_else(
                    || "The upstream returned an unsuccessful HTTP response.".to_owned(),
                    |status| format!("The upstream returned HTTP {status}."),
                ));
            }
            Self::UpstreamSseError => "The upstream stream reported an application-level error.",
            Self::WebSocketUnavailable => "No upstream WebSocket route is currently available.",
            Self::WebSocketStateLost => {
                "The previous response state is unavailable on the upstream WebSocket."
            }
            Self::ConnectTimeout => "Connecting to the selected upstream channel timed out.",
            Self::ResponseHeaderTimeout => {
                "The selected upstream channel did not return response headers in time."
            }
            Self::UpstreamUnavailable => "The selected upstream channel could not be reached.",
            Self::UpstreamContentEncodingUnsupported => {
                "The upstream response used an unsupported content encoding."
            }
            Self::UpstreamBodyError => {
                "The upstream response body ended with a transport or protocol error."
            }
            Self::StreamIdleTimeout => "The upstream response stream was idle for too long.",
            Self::ResponseTransformFailed => {
                "The upstream response transform could not be applied."
            }
            Self::Cancelled => "The downstream client disconnected before the request completed.",
            Self::ClientRequestError => {
                "The request could not be prepared for the selected upstream channel."
            }
        };
        Some(summary.to_owned())
    }

    const fn fallback_status(self) -> Option<u16> {
        match self {
            Self::ConnectTimeout | Self::ResponseHeaderTimeout => {
                Some(StatusCode::GATEWAY_TIMEOUT.as_u16())
            }
            Self::UpstreamUnavailable => Some(StatusCode::BAD_GATEWAY.as_u16()),
            Self::UpstreamContentEncodingUnsupported => Some(StatusCode::BAD_GATEWAY.as_u16()),
            Self::ResponseTransformFailed => Some(StatusCode::BAD_GATEWAY.as_u16()),
            Self::ClientRequestError => Some(StatusCode::BAD_REQUEST.as_u16()),
            Self::WebSocketUnavailable => Some(StatusCode::UPGRADE_REQUIRED.as_u16()),
            Self::WebSocketStateLost => Some(StatusCode::NOT_FOUND.as_u16()),
            Self::Succeeded
            | Self::UpstreamHttpError
            | Self::UpstreamSseError
            | Self::UpstreamBodyError
            | Self::StreamIdleTimeout
            | Self::Cancelled => None,
        }
    }

    const fn evicts_session_affinity(self) -> bool {
        matches!(
            self,
            Self::UpstreamHttpError
                | Self::UpstreamSseError
                | Self::ConnectTimeout
                | Self::ResponseHeaderTimeout
                | Self::UpstreamUnavailable
                | Self::UpstreamContentEncodingUnsupported
                | Self::UpstreamBodyError
                | Self::StreamIdleTimeout
        )
    }
}

pub(super) struct CompletionContext {
    event_id: Uuid,
    user_id: Uuid,
    api_key_id: Uuid,
    client_model: String,
    client_reasoning_effort: Option<String>,
    client_service_tier: Option<String>,
    client_request_body: Option<Bytes>,
    reasoning_effort: Option<String>,
    upstream_service_tier: Option<String>,
    upstream_model: String,
    model_rule_id: Uuid,
    channel_group_id: Uuid,
    channel_id: Uuid,
    credential_id: Option<Uuid>,
    model_id: Uuid,
    api_format: ApiFormat,
    api_operation: ApiOperation,
    request_source: RequestLogSource,
    request_protocol: RequestProtocol,
    started_wall_at: chrono::DateTime<chrono::Utc>,
    started_at: Instant,
    first_byte_at: Option<Duration>,
    upstream_status: Option<u16>,
    client_visible_status: Option<u16>,
    usage: ResponseObservation,
    price_snapshot: ModelPriceSnapshot,
    advanced_billing: CompiledAdvancedBilling,
    billing_multiplier: Decimal,
    request_billing_multiplier: Decimal,
    sink: Arc<dyn RequestLogSink>,
    session_affinity_rule: Option<Arc<str>>,
    session_affinity_hit: Option<bool>,
    preserve_affinity_on_failure: bool,
    candidate_attempt: u32,
    attempt_phase: &'static str,
    dispatch_attempts: u32,
    error_details: Option<ResponseErrorDetails>,
    diagnostics: DiagnosticsCaptureState,
}

impl CompletionContext {
    fn configure_response_capture(&mut self, streaming: bool, upstream_succeeded: bool) {
        let settings = self.diagnostics.settings;
        let full_body = self
            .diagnostics
            .should_capture_full_body(self.api_operation);
        if settings.capture_anomalies() || full_body {
            self.usage.capture_diagnostics();
        }
        if full_body || (settings.capture_anomalies() && !upstream_succeeded) {
            self.diagnostics.body_capture =
                Some(BoundedBodyCapture::new(settings.max_response_body_bytes()));
        }
        if streaming && settings.capture_anomalies() {
            self.diagnostics.stream_tail =
                Some(StreamTailBuffer::new(settings.stream_tail_bytes()));
        }
    }
}

struct DiagnosticsCaptureState {
    recorder: DiagnosticsRecorder,
    settings: DiagnosticsSettings,
    upstream_headers: Vec<(String, String)>,
    body_capture: Option<BoundedBodyCapture>,
    stream_tail: Option<StreamTailBuffer>,
    request_body: Option<Bytes>,
}

impl DiagnosticsCaptureState {
    fn new(
        recorder: DiagnosticsRecorder,
        settings: DiagnosticsSettings,
        request_body: Option<Bytes>,
    ) -> Self {
        let request_body = if recorder.is_enabled() && settings.capture_anomalies() {
            request_body
        } else {
            None
        };
        Self {
            recorder,
            settings,
            upstream_headers: Vec::new(),
            body_capture: None,
            stream_tail: None,
            request_body,
        }
    }

    fn set_request_body(&mut self, request_body: Option<Bytes>) {
        self.request_body = if self.recorder.is_enabled() && self.settings.capture_anomalies() {
            request_body
        } else {
            None
        };
    }

    fn reset_attempt(&mut self, fallback_request_body: Option<Bytes>) {
        self.upstream_headers.clear();
        self.body_capture = None;
        self.stream_tail = None;
        self.set_request_body(fallback_request_body);
    }

    fn should_capture_full_body(&self, api_operation: ApiOperation) -> bool {
        self.settings.capture_upstream_response()
            && !(self.settings.skip_image_operations() && api_operation.is_images())
    }
}

/// Emits exactly one event, including when Axum drops an in-flight response
/// body after a downstream client disconnects.
pub(super) struct CompletionGuard {
    pub(super) context: Option<CompletionContext>,
    pub(super) lease: Option<ChannelLease>,
    pub(super) _admission: Option<AdmissionLease>,
    pub(super) automatic_disable: Option<AutomaticDisableContext>,
}

pub(super) struct AutomaticDisableContext {
    channel_id: Uuid,
    settings: AutomaticDisableSettings,
    service: AutomaticDisableService,
    keyword_matcher: Option<ErrorKeywordMatcher>,
}

impl CompletionGuard {
    pub(super) fn request_id(&self) -> Uuid {
        self.context
            .as_ref()
            .expect("active request context")
            .event_id
    }

    pub(super) fn admit_request_log(&mut self) -> Result<(), ProxyError> {
        let Some(context) = &self.context else {
            return Ok(());
        };
        let intent = crate::application::request_log::RequestLogIntent {
            version: 1,
            id: context.event_id,
            user_id: context.user_id,
            api_key_id: context.api_key_id,
            model_id: context.model_id,
            started_at: context.started_wall_at,
            api_operation: context.api_operation,
            request_protocol: context.request_protocol,
        };
        if context.sink.admit(&intent).is_err() {
            // No dispatch occurred. Do not turn a failed admission into a
            // fabricated cancelled terminal event through Drop.
            self.context.take();
            return Err(ProxyError::request_log_unavailable());
        }
        Ok(())
    }

    #[allow(clippy::too_many_arguments)] // terminal event requires all selected-route context
    pub(super) fn new(
        sink: Arc<dyn RequestLogSink>,
        api_key: &CompiledApiKey,
        request_source: RequestLogSource,
        client_model: &str,
        log_metadata: &RequestLogMetadata,
        request_protocol: RequestProtocol,
        api_format: ApiFormat,
        api_operation: ApiOperation,
        rule: &CompiledModelRule,
        channel: &CompiledChannel,
        upstream_model: &str,
        lease: ChannelLease,
        admission: AdmissionLease,
        started_wall_at: chrono::DateTime<chrono::Utc>,
        started_at: Instant,
        automatic_disable_service: Option<AutomaticDisableService>,
        automatic_disable_settings: AutomaticDisableSettings,
        session_affinity: Option<&SessionAffinitySelection>,
        client_service_tier: Option<String>,
        diagnostics_recorder: DiagnosticsRecorder,
        diagnostics_settings: DiagnosticsSettings,
        request_body: Option<Bytes>,
    ) -> Self {
        let retain_request_body =
            diagnostics_recorder.is_enabled() && diagnostics_settings.capture_anomalies();
        let client_request_body = retain_request_body.then_some(request_body).flatten();
        Self {
            context: Some(CompletionContext {
                event_id: Uuid::new_v4(),
                user_id: api_key.user_id(),
                api_key_id: api_key.id(),
                client_model: client_model.to_owned(),
                client_reasoning_effort: log_metadata.reasoning_effort.clone(),
                client_service_tier: client_service_tier.clone(),
                client_request_body: client_request_body.clone(),
                reasoning_effort: log_metadata.reasoning_effort.clone(),
                upstream_service_tier: client_service_tier,
                upstream_model: upstream_model.to_owned(),
                model_rule_id: rule.id(),
                channel_group_id: channel.group_id(),
                channel_id: channel.id(),
                credential_id: channel.credential_id(),
                model_id: rule.model_id(),
                api_format,
                api_operation,
                request_source,
                request_protocol,
                started_wall_at,
                started_at,
                first_byte_at: None,
                upstream_status: None,
                client_visible_status: None,
                usage: ResponseObservation::new(ObservationConfig::for_operation(api_operation)),
                price_snapshot: rule.price_snapshot().clone(),
                advanced_billing: rule.advanced_billing().clone(),
                billing_multiplier: channel.billing_multiplier(),
                request_billing_multiplier: Decimal::ONE,
                sink,
                session_affinity_rule: session_affinity
                    .map(|selection| Arc::from(selection.rule_name())),
                session_affinity_hit: session_affinity.map(SessionAffinitySelection::cache_hit),
                preserve_affinity_on_failure: false,
                candidate_attempt: 1,
                attempt_phase: "preparation",
                dispatch_attempts: 0,
                error_details: None,
                diagnostics: DiagnosticsCaptureState::new(
                    diagnostics_recorder,
                    diagnostics_settings,
                    client_request_body,
                ),
            }),
            lease: Some(lease),
            _admission: Some(admission),
            automatic_disable: automatic_disable_context(
                channel,
                automatic_disable_service,
                automatic_disable_settings,
            ),
        }
    }

    pub(super) fn apply_upstream_facts(
        &mut self,
        facts: UpstreamRequestFacts,
        diagnostic_request_body: Option<Bytes>,
    ) {
        if let Some(context) = &mut self.context {
            context.upstream_service_tier = facts.service_tier;
            context.reasoning_effort = facts.reasoning_effort;
            context.request_billing_multiplier = facts.request_billing_multiplier;
            context
                .diagnostics
                .set_request_body(diagnostic_request_body);
        }
    }

    #[allow(clippy::too_many_arguments)]
    pub(super) fn retry_with_route(
        &mut self,
        reason: &'static str,
        rule: &CompiledModelRule,
        channel: &CompiledChannel,
        upstream_model: &str,
        lease: ChannelLease,
        automatic_disable_service: Option<AutomaticDisableService>,
        automatic_disable_settings: AutomaticDisableSettings,
        session_affinity: Option<&SessionAffinitySelection>,
    ) {
        if let Some(mut previous) = self.lease.take() {
            previous.request_failed();
        }
        if let Some(context) = &mut self.context {
            tracing::warn!(
                event = if context.request_protocol == RequestProtocol::WebSocket {
                    "proxy_websocket_retry"
                } else {
                    "proxy_request_retry"
                },
                request_id = %context.event_id,
                api_key_id = %context.api_key_id,
                api_operation = context.api_operation.as_str(),
                request_protocol = context.request_protocol.as_str(),
                client_model = %context.client_model,
                failed_channel_id = %context.channel_id,
                failed_upstream_model = %context.upstream_model,
                next_channel_id = %channel.id(),
                next_upstream_model = upstream_model,
                status = context.upstream_status,
                candidate_attempt = context.candidate_attempt,
                attempt_phase = context.attempt_phase,
                dispatch_attempts = context.dispatch_attempts,
                reason,
                "retrying proxy request on another route candidate"
            );
            context.candidate_attempt = context.candidate_attempt.saturating_add(1);
            context.attempt_phase = "preparation";
            context.upstream_model = upstream_model.to_owned();
            context.model_rule_id = rule.id();
            context.channel_group_id = channel.group_id();
            context.channel_id = channel.id();
            context.credential_id = channel.credential_id();
            context.model_id = rule.model_id();
            context.first_byte_at = None;
            context.upstream_status = None;
            context.client_visible_status = None;
            context.usage =
                ResponseObservation::new(ObservationConfig::for_operation(context.api_operation));
            context.price_snapshot = rule.price_snapshot().clone();
            context.advanced_billing = rule.advanced_billing().clone();
            context.billing_multiplier = channel.billing_multiplier();
            context.request_billing_multiplier = Decimal::ONE;
            context.reasoning_effort = context.client_reasoning_effort.clone();
            context.upstream_service_tier = context.client_service_tier.clone();
            context.session_affinity_rule =
                session_affinity.map(|selection| Arc::from(selection.rule_name()));
            context.session_affinity_hit =
                session_affinity.map(SessionAffinitySelection::cache_hit);
            context.preserve_affinity_on_failure = false;
            context.error_details = None;
            context
                .diagnostics
                .reset_attempt(context.client_request_body.clone());
        }
        self.lease = Some(lease);
        self.automatic_disable = automatic_disable_context(
            channel,
            automatic_disable_service,
            automatic_disable_settings,
        );
    }

    pub(super) fn begin_websocket_setup(&mut self) {
        if let Some(context) = &mut self.context {
            context.attempt_phase = "websocket_setup";
        }
    }

    pub(super) fn begin_dispatch(&mut self) {
        if let Some(context) = &mut self.context {
            context.attempt_phase = "dispatch";
            context.dispatch_attempts = context.dispatch_attempts.saturating_add(1);
            tracing::debug!(
                event = "proxy_upstream_dispatch",
                request_id = %context.event_id,
                api_operation = context.api_operation.as_str(),
                request_protocol = context.request_protocol.as_str(),
                channel_id = %context.channel_id,
                upstream_model = %context.upstream_model,
                candidate_attempt = context.candidate_attempt,
                dispatch_attempts = context.dispatch_attempts,
                "dispatching upstream request"
            );
        }
    }

    pub(super) fn set_upstream_status(&mut self, status: u16) {
        if let Some(context) = &mut self.context {
            context.upstream_status = Some(status);
        }
        if (StatusCode::OK.as_u16()..StatusCode::MULTIPLE_CHOICES.as_u16()).contains(&status) {
            return;
        }
        let Some(automatic_disable) = &mut self.automatic_disable else {
            return;
        };
        if automatic_disable.settings.matches_status(status) {
            automatic_disable.service.try_report(
                automatic_disable.channel_id,
                AutomaticDisableTrigger::HttpStatus(status),
            );
        }
        automatic_disable.keyword_matcher = ErrorKeywordMatcher::new(&automatic_disable.settings);
    }

    pub(super) fn set_client_visible_status(&mut self, status: u16) {
        if let Some(context) = &mut self.context {
            context.client_visible_status = Some(status);
        }
    }

    pub(super) fn set_preserve_affinity_on_failure(&mut self, preserve: bool) {
        if let Some(context) = &mut self.context {
            context.preserve_affinity_on_failure = preserve;
        }
    }

    pub(super) fn set_observation_config(&mut self, parser: ObservationConfig) {
        if let Some(context) = &mut self.context {
            context.usage = ResponseObservation::new(parser);
        }
    }

    pub(super) fn configure_usage_collector(&mut self, sse: bool, capture_error_body: bool) {
        if let Some(context) = &mut self.context {
            context.usage.configure_http(
                context.upstream_status.unwrap_or(200),
                sse,
                capture_error_body,
            );
        }
    }

    pub(super) fn capture_upstream_headers(
        &mut self,
        headers: &HeaderMap,
        is_sse: bool,
        upstream_succeeded: bool,
    ) {
        let Some(context) = &mut self.context else {
            return;
        };
        if !context.diagnostics.recorder.is_enabled() {
            return;
        }
        context.diagnostics.upstream_headers = headers
            .iter()
            .map(|(name, value)| {
                (
                    name.as_str().to_owned(),
                    String::from_utf8_lossy(value.as_bytes()).into_owned(),
                )
            })
            .collect();
        context.configure_response_capture(is_sse, upstream_succeeded);
    }

    pub(super) fn configure_websocket_diagnostics(&mut self) {
        let Some(context) = &mut self.context else {
            return;
        };
        if !context.diagnostics.recorder.is_enabled() {
            return;
        }
        context.configure_response_capture(true, true);
    }

    pub(super) fn observe_diagnostic_body_chunk(&mut self, bytes: &[u8]) {
        let Some(context) = &mut self.context else {
            return;
        };
        if let Some(capture) = &mut context.diagnostics.body_capture {
            capture.push(bytes);
        }
        if let Some(tail) = &mut context.diagnostics.stream_tail {
            tail.push(bytes);
        }
    }

    pub(super) fn set_error_details(&mut self, details: ResponseErrorDetails) {
        if let Some(context) = &mut self.context {
            context.error_details = Some(details);
        }
    }

    pub(super) fn finish_with_error_details(
        &mut self,
        outcome: RequestOutcome,
        details: ResponseErrorDetails,
    ) {
        self.set_error_details(details);
        self.finish(outcome);
    }

    pub(super) fn finish_with_proxy_error(&mut self, outcome: RequestOutcome, error: &ProxyError) {
        self.finish_with_error_details(outcome, error.request_log_details());
    }

    pub(super) fn finish_with_message(
        &mut self,
        outcome: RequestOutcome,
        code: Option<&str>,
        message: &str,
    ) {
        self.finish_with_error_details(outcome, ResponseErrorDetails::from_message(code, message));
    }

    pub(super) fn observe_usage(&mut self, bytes: &Bytes) -> Option<SseTerminalOutcome> {
        if let Some(context) = &mut self.context {
            context.usage.observe(bytes);
            context.usage.sse_terminal_outcome()
        } else {
            None
        }
    }

    pub(super) fn observe_websocket(
        &mut self,
        bytes: &Bytes,
    ) -> Result<
        (
            ai_gateway_connector_sdk::WebSocketEvent,
            Option<SseTerminalOutcome>,
        ),
        (),
    > {
        self.context.as_mut().ok_or(())?.usage.websocket(bytes)
    }
    pub(super) fn discard_observation(&mut self) {
        if let Some(context) = &mut self.context {
            context.usage =
                ResponseObservation::new(ObservationConfig::for_operation(context.api_operation));
        }
    }

    pub(super) fn observe_upstream_error_body(&mut self, bytes: &Bytes) {
        let Some(automatic_disable) = &mut self.automatic_disable else {
            return;
        };
        let Some(matcher) = &mut automatic_disable.keyword_matcher else {
            return;
        };
        if let Some(trigger) = matcher.observe(bytes) {
            automatic_disable
                .service
                .try_report(automatic_disable.channel_id, trigger);
            automatic_disable.keyword_matcher = None;
        }
    }

    pub(super) fn finalize_usage(&mut self) -> Option<SseTerminalOutcome> {
        if let Some(context) = &mut self.context {
            context.usage.finalize();
            context.usage.sse_terminal_outcome()
        } else {
            None
        }
    }

    pub(super) fn finish_transport(&mut self, upstream_succeeded: bool) {
        if let Some(terminal) = self.finalize_usage() {
            self.finish(sse_terminal_request_outcome(terminal, upstream_succeeded));
        } else if upstream_succeeded && self.missing_terminal() {
            self.finish_with_message(
                RequestOutcome::UpstreamBodyError,
                None,
                "The upstream stream ended before a terminal event.",
            );
        } else {
            self.finish(completed_transport_outcome(upstream_succeeded));
        }
    }

    pub(super) fn missing_terminal(&self) -> bool {
        self.context
            .as_ref()
            .is_some_and(|context| context.usage.missing_terminal())
    }

    pub(super) fn is_openai_responses(&self) -> bool {
        self.context
            .as_ref()
            .is_some_and(|context| context.api_format == ApiFormat::OpenAiResponses)
    }

    pub(super) fn record_first_byte(&mut self) {
        if let Some(context) = &mut self.context {
            context
                .first_byte_at
                .get_or_insert_with(|| context.started_at.elapsed());
        }
    }

    pub(super) fn response_headers_received(&mut self) {
        if let Some(lease) = &mut self.lease {
            lease.response_headers_received();
        }
    }

    pub(super) fn connection_failed(&mut self) {
        if let Some(lease) = &mut self.lease {
            lease.connection_failed();
        }
    }

    pub(super) fn probe_failed(&mut self) {
        if let Some(lease) = &mut self.lease {
            lease.probe_failed();
        }
    }

    pub(super) fn finish(&mut self, outcome: RequestOutcome) {
        let Some(mut context) = self.context.take() else {
            return;
        };
        let log_outcome = outcome.log_outcome();
        if let Some(lease) = &mut self.lease {
            if matches!(outcome, RequestOutcome::Succeeded) {
                lease.request_succeeded();
            } else if outcome.evicts_session_affinity() && !context.preserve_affinity_on_failure {
                lease.request_failed();
            }
        }
        let usage = context.usage.latest();
        let succeeded_without_usage = matches!(outcome, RequestOutcome::Succeeded)
            && usage.is_none()
            && context.api_operation != ApiOperation::StandaloneWebSearch;
        let usage_clamped = context.usage.usage_clamped();
        let oversized_sse = context.usage.oversized_sse_frame();
        if succeeded_without_usage {
            tracing::warn!(
                event = "proxy_usage_anomaly",
                request_id = %context.event_id,
                trigger_kind = DiagnosticTriggerKind::SucceededWithoutUsage.as_str(),
                client_model = %context.client_model,
                upstream_model = %context.upstream_model,
                api_operation = context.api_operation.as_str(),
                "succeeded request completed without parsed usage"
            );
        } else if usage_clamped {
            tracing::warn!(
                event = "proxy_usage_anomaly",
                request_id = %context.event_id,
                trigger_kind = DiagnosticTriggerKind::UsageClamped.as_str(),
                client_model = %context.client_model,
                upstream_model = %context.upstream_model,
                api_operation = context.api_operation.as_str(),
                "upstream usage subset counters exceeded totals and were clamped"
            );
        }

        if context.diagnostics.recorder.is_enabled() {
            let settings = context.diagnostics.settings;
            let trigger_kind = if settings.capture_anomalies() {
                match outcome {
                    RequestOutcome::UpstreamHttpError => {
                        Some(DiagnosticTriggerKind::UpstreamHttpError)
                    }
                    RequestOutcome::UpstreamSseError
                    | RequestOutcome::UpstreamBodyError
                    | RequestOutcome::StreamIdleTimeout => {
                        Some(DiagnosticTriggerKind::StreamTerminalError)
                    }
                    RequestOutcome::ResponseTransformFailed
                    | RequestOutcome::ClientRequestError
                    | RequestOutcome::UpstreamContentEncodingUnsupported => {
                        Some(DiagnosticTriggerKind::PluginOrPolicyError)
                    }
                    _ if oversized_sse => Some(DiagnosticTriggerKind::OversizedSseFrame),
                    _ if succeeded_without_usage => {
                        Some(DiagnosticTriggerKind::SucceededWithoutUsage)
                    }
                    _ if usage_clamped => Some(DiagnosticTriggerKind::UsageClamped),
                    _ => None,
                }
            } else {
                None
            }
            .or_else(|| {
                context
                    .diagnostics
                    .should_capture_full_body(context.api_operation)
                    .then_some(DiagnosticTriggerKind::CompletedUpstreamCapture)
            });

            if let Some(trigger_kind) = trigger_kind {
                let is_anomaly = trigger_kind != DiagnosticTriggerKind::CompletedUpstreamCapture;
                let (
                    upstream_body,
                    upstream_body_encoding,
                    upstream_body_bytes,
                    upstream_body_truncated,
                ) = context
                    .diagnostics
                    .body_capture
                    .map(BoundedBodyCapture::into_encoded)
                    .unwrap_or_else(|| (None, "utf8".to_owned(), 0, false));
                let stream_tail = is_anomaly
                    .then(|| {
                        context
                            .diagnostics
                            .stream_tail
                            .and_then(StreamTailBuffer::into_string)
                    })
                    .flatten();
                let usage_diagnostic = (usage_clamped
                    || succeeded_without_usage
                    || context.usage.last_raw_usage().is_some())
                .then(|| {
                    serde_json::json!({
                        "raw_usage": context.usage.last_raw_usage(),
                        "parsed_usage": usage.map(|u| serde_json::json!({
                            "input_tokens": u.input_tokens,
                            "cached_input_tokens": u.cached_input_tokens,
                            "cache_write_tokens": u.cache_write_tokens,
                            "output_tokens": u.output_tokens,
                            "reasoning_tokens": u.reasoning_tokens,
                        })),
                        "was_clamped": usage_clamped,
                        "oversized_sse_frame": oversized_sse,
                    })
                });
                let request_body = is_anomaly
                    .then(|| {
                        context.diagnostics.request_body.map(|bytes| {
                            let limit = settings.max_response_body_bytes();
                            let slice = &bytes[..bytes.len().min(limit)];
                            String::from_utf8_lossy(slice).into_owned()
                        })
                    })
                    .flatten();
                let record = DiagnosticRecord {
                    request_id: context.event_id,
                    captured_at: chrono::Utc::now(),
                    trigger_kind,
                    client_model: context.client_model.clone(),
                    upstream_model: Some(context.upstream_model.clone()),
                    api_operation: context.api_operation.as_str().to_owned(),
                    request_protocol: context.request_protocol.as_str().to_owned(),
                    outcome: outcome.tracing_outcome().to_owned(),
                    upstream_status: context.upstream_status,
                    upstream_headers: context.diagnostics.upstream_headers,
                    upstream_body,
                    upstream_body_encoding,
                    upstream_body_bytes,
                    upstream_body_truncated,
                    terminal_frame: context.usage.take_terminal_frame(),
                    stream_tail,
                    usage_diagnostic,
                    request_body,
                };
                context.diagnostics.recorder.try_record(record);
            }
        }

        let upstream_error = context.usage.error_details().unwrap_or_default();
        let explicit_error = context.error_details.unwrap_or_default();
        let error_summary = upstream_error
            .summary
            .or(explicit_error.summary)
            .or_else(|| outcome.default_error_summary(context.upstream_status));
        let error_code = upstream_error
            .code
            .or_else(|| outcome.error_code().map(str::to_owned));
        let total_duration_ms = clamp_duration_ms(context.started_at.elapsed());
        let billing_ttft_ms = (!context.api_operation.is_images())
            .then(|| context.first_byte_at.map(clamp_duration_ms))
            .flatten();
        let observed_tier = context.usage.observed_service_tier().map(str::to_owned);
        let effective_tier = effective_service_tier(
            observed_tier.as_deref(),
            context.upstream_service_tier.as_deref(),
        );
        let service_tier_multiplier = context
            .advanced_billing
            .service_tier_multiplier(effective_tier.as_deref());
        let billing = request_billing(
            &context.price_snapshot,
            &context.advanced_billing,
            RequestBillingFactors::new(
                context.started_wall_at,
                context.billing_multiplier,
                context.request_billing_multiplier,
            )
            .with_service_tier_multiplier(service_tier_multiplier),
            usage,
            total_duration_ms,
            billing_ttft_ms,
            log_outcome,
        );
        tracing::info!(
            event = "proxy_request_completed",
            request_id = %context.event_id,
            api_key_id = %context.api_key_id,
            client_model = %context.client_model,
            upstream_model = %context.upstream_model,
            channel_id = %context.channel_id,
            api_format = ?context.api_format,
            api_operation = context.api_operation.as_str(),
            request_protocol = context.request_protocol.as_str(),
            upstream_status = ?context.upstream_status,
            latency_ms = context.started_at.elapsed().as_millis(),
            ttft_ms = ?context.first_byte_at.map(|duration| duration.as_millis()),
            input_tokens = ?usage.map(|usage| usage.input_tokens),
            output_tokens = ?usage.map(|usage| usage.output_tokens),
            client_service_tier = ?context.client_service_tier,
            upstream_service_tier = ?context.upstream_service_tier,
            observed_service_tier = ?observed_tier,
            effective_service_tier = ?effective_tier,
            service_tier_multiplier = %service_tier_multiplier,
            session_affinity_rule = ?context.session_affinity_rule,
            session_affinity_hit = ?context.session_affinity_hit,
            candidate_attempt = context.candidate_attempt,
            attempt_phase = context.attempt_phase,
            dispatch_attempts = context.dispatch_attempts,
            outcome = outcome.tracing_outcome(),
            "proxy request completed"
        );
        let event = RequestLogEvent {
            id: context.event_id,
            started_at: context.started_wall_at,
            completed_at: completed_at(context.started_wall_at, context.started_at.elapsed()),
            user_id: context.user_id,
            api_key_id: context.api_key_id,
            request_source: context.request_source,
            api_format: context.api_format,
            api_operation: context.api_operation,
            request_protocol: context.request_protocol,
            client_model: context.client_model,
            reasoning_effort: context.reasoning_effort,
            requested_service_tier: context.upstream_service_tier,
            service_tier: effective_tier,
            upstream_model: Some(context.upstream_model),
            response_model: context.usage.observed_response_model().map(str::to_owned),
            model_rule_id: Some(context.model_rule_id),
            channel_group_id: Some(context.channel_group_id),
            channel_id: Some(context.channel_id),
            upstream_credential_id: context.credential_id,
            model_id: Some(context.model_id),
            outcome: log_outcome,
            response_status_code: context
                .client_visible_status
                .or(context.upstream_status)
                .or(outcome.fallback_status()),
            ttft_ms: context.first_byte_at.map(clamp_duration_ms),
            total_duration_ms,
            billing: Some(billing),
            error_code,
            error_summary,
        };
        context.sink.try_record(event);
    }
}

fn automatic_disable_context(
    channel: &CompiledChannel,
    automatic_disable_service: Option<AutomaticDisableService>,
    automatic_disable_settings: AutomaticDisableSettings,
) -> Option<AutomaticDisableContext> {
    channel
        .auto_disable_allowed()
        .then(|| {
            automatic_disable_service.map(|service| AutomaticDisableContext {
                channel_id: channel.id(),
                settings: automatic_disable_settings,
                service,
                keyword_matcher: None,
            })
        })
        .flatten()
}

pub(super) fn clamp_duration_ms(duration: Duration) -> i32 {
    i32::try_from(duration.as_millis()).unwrap_or(i32::MAX)
}

pub(super) fn completed_at(
    started_at: chrono::DateTime<chrono::Utc>,
    elapsed: Duration,
) -> chrono::DateTime<chrono::Utc> {
    let elapsed = chrono::Duration::from_std(elapsed)
        .unwrap_or_else(|_| chrono::Duration::milliseconds(i64::MAX));
    started_at.checked_add_signed(elapsed).unwrap_or(started_at)
}

impl Drop for CompletionGuard {
    fn drop(&mut self) {
        self.finish(RequestOutcome::Cancelled);
    }
}
