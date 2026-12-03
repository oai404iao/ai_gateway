mod candidate;
mod completion;
mod error;
mod http_attempt;
mod request_parsing;
mod response_stream;
mod websocket;

use std::{
    collections::{BTreeMap, BTreeSet},
    sync::Arc,
    time::Instant,
};

use axum::{
    body::{Body, Bytes},
    http::{
        HeaderMap, HeaderValue, Request, StatusCode, Uri,
        header::{CONTENT_TYPE, ETAG, IF_NONE_MATCH},
    },
    response::Response as AxumResponse,
};
use serde::Serialize;
use sha2::{Digest, Sha256};
use tokio::time::timeout;
use uuid::Uuid;

use completion::{
    AttemptedCandidateSlots, CompletionGuard, PreHeaderFailure, RequestOutcome, clamp_duration_ms,
    completed_at,
};
pub use error::ProxyError;
use error::proxy_error_with_source;
use http_attempt::HttpRequestInput;
use request_parsing::{
    OPENAI_SERVICE_TIER_HEADER, RequestLogMetadata, RequestedServiceTier,
    extract_requested_service_tier, forward_request_headers, match_session_affinity,
    parse_bearer_token, parse_request, read_json_request_body, request_billing_multiplier_for_body,
    request_log_metadata, trace_unlogged, validate_requested_service_tier,
};
use response_stream::{response_from_upstream, sse_terminal_request_outcome};

use crate::{
    admission::{AdmissionError, AdmissionRuntime},
    application::{
        AutomaticDisableService, DiagnosticsRecorder, NoopRequestLogSink, RequestLogSink,
        UpstreamConnectorRegistry,
    },
    domain::{
        ApiFormat, ApiKeyPermission, ApiOperation, CodexModelInfo, CompiledApiKey,
        CompiledModelRule, RequestLogEvent, RequestLogOutcome, RequestLogSource, RequestProtocol,
        build_codex_model_info,
    },
    request_policy::{RequestInterface, filter_client_headers},
    routing::{RoutingRuntime, SelectionResult, SessionAffinityMatch, SessionAffinitySelection},
    runtime_config::RuntimeConfig,
    upstream::UpstreamClientRegistry,
};

use super::{
    request_billing_multiplier,
    request_body::{
        ImageBodySpoolSnapshot, ImageEditBodyPolicy, PreparedRequestBody, ProxyRequestBodyLimits,
    },
};

/// Data-plane use case backed by a single immutable configuration snapshot per
/// request and a process-shared upstream client registry.
#[derive(Clone)]
pub struct ProxyService {
    runtime: Arc<RuntimeConfig>,
    upstream_clients: Arc<UpstreamClientRegistry>,
    max_request_body_bytes: usize,
    image_edit_body: ImageEditBodyPolicy,
    request_log_sink: Arc<dyn RequestLogSink>,
    routing: RoutingRuntime,
    admission: AdmissionRuntime,
    automatic_disable: Option<AutomaticDisableService>,
    diagnostics: DiagnosticsRecorder,
    connectors: UpstreamConnectorRegistry,
    websocket_lifecycle: websocket::WebSocketLifecycle,
}

#[derive(Clone, Copy, Debug, Default)]
pub(crate) struct WebSocketRuntimeSnapshot {
    pub(crate) active_downstream_sessions: u64,
    pub(crate) enabled: bool,
    pub(crate) idle_upstream_connections: u64,
    pub(crate) leased_upstream_connections: u64,
    pub(crate) pool_capacity: u64,
    pub(crate) pool_hits_total: u64,
    pub(crate) pool_misses_total: u64,
    pub(crate) pool_discarded_total: u64,
    pub(crate) idle_timeout_seconds: u64,
    pub(crate) max_connection_age_seconds: u64,
}

impl ProxyService {
    pub fn new<L>(
        runtime: Arc<RuntimeConfig>,
        request_body_limits: L,
    ) -> Result<Self, reqwest::Error>
    where
        L: Into<ProxyRequestBodyLimits>,
    {
        Self::with_log_sink(runtime, request_body_limits, Arc::new(NoopRequestLogSink))
    }

    pub fn with_log_sink<L>(
        runtime: Arc<RuntimeConfig>,
        request_body_limits: L,
        request_log_sink: Arc<dyn RequestLogSink>,
    ) -> Result<Self, reqwest::Error>
    where
        L: Into<ProxyRequestBodyLimits>,
    {
        Self::with_log_sink_and_routing(
            runtime,
            request_body_limits,
            request_log_sink,
            RoutingRuntime::new(crate::routing::PassiveHealthPolicy::default()),
        )
    }

    pub fn with_log_sink_and_routing<L>(
        runtime: Arc<RuntimeConfig>,
        request_body_limits: L,
        request_log_sink: Arc<dyn RequestLogSink>,
        routing: RoutingRuntime,
    ) -> Result<Self, reqwest::Error>
    where
        L: Into<ProxyRequestBodyLimits>,
    {
        Self::with_dependencies(
            runtime,
            request_body_limits,
            request_log_sink,
            routing,
            AdmissionRuntime::new(),
        )
    }

    pub fn with_dependencies<L>(
        runtime: Arc<RuntimeConfig>,
        request_body_limits: L,
        request_log_sink: Arc<dyn RequestLogSink>,
        routing: RoutingRuntime,
        admission: AdmissionRuntime,
    ) -> Result<Self, reqwest::Error>
    where
        L: Into<ProxyRequestBodyLimits>,
    {
        Self::with_dependencies_and_registry(
            runtime,
            request_body_limits,
            Arc::new(UpstreamClientRegistry::new()),
            request_log_sink,
            routing,
            admission,
        )
    }

    /// Constructs a proxy with a process-shared registry supplied by the host.
    pub fn with_dependencies_and_registry<L>(
        runtime: Arc<RuntimeConfig>,
        request_body_limits: L,
        upstream_clients: Arc<UpstreamClientRegistry>,
        request_log_sink: Arc<dyn RequestLogSink>,
        routing: RoutingRuntime,
        admission: AdmissionRuntime,
    ) -> Result<Self, reqwest::Error>
    where
        L: Into<ProxyRequestBodyLimits>,
    {
        Self::with_dependencies_and_registry_and_automation(
            runtime,
            request_body_limits,
            upstream_clients,
            request_log_sink,
            routing,
            admission,
            None,
        )
    }

    /// Adds asynchronous automatic-disable reporting to the proxy without
    /// allowing persistence to delay client-visible forwarding.
    pub fn with_dependencies_and_registry_and_automation<L>(
        runtime: Arc<RuntimeConfig>,
        request_body_limits: L,
        upstream_clients: Arc<UpstreamClientRegistry>,
        request_log_sink: Arc<dyn RequestLogSink>,
        routing: RoutingRuntime,
        admission: AdmissionRuntime,
        automatic_disable: Option<AutomaticDisableService>,
    ) -> Result<Self, reqwest::Error>
    where
        L: Into<ProxyRequestBodyLimits>,
    {
        let request_body_limits = request_body_limits.into();
        let snapshot = runtime.snapshot();
        routing.reconcile(&snapshot);
        upstream_clients.configure_websockets(snapshot.system_settings().websocket());
        Ok(Self {
            runtime,
            upstream_clients,
            max_request_body_bytes: request_body_limits.proxy_body_bytes,
            image_edit_body: request_body_limits.image_edit().clone(),
            request_log_sink,
            routing,
            admission,
            automatic_disable,
            diagnostics: DiagnosticsRecorder::disabled(),
            connectors: UpstreamConnectorRegistry::default(),
            websocket_lifecycle: websocket::WebSocketLifecycle::new(),
        })
    }

    #[must_use]
    pub fn with_diagnostics(mut self, diagnostics: DiagnosticsRecorder) -> Self {
        self.diagnostics = diagnostics;
        self
    }

    #[must_use]
    pub fn with_connector_registry(mut self, connectors: UpstreamConnectorRegistry) -> Self {
        self.connectors = connectors;
        self
    }

    pub(crate) async fn image_body_spool_snapshot(&self) -> ImageBodySpoolSnapshot {
        self.image_edit_body.spool_snapshot().await
    }

    pub async fn proxy(
        &self,
        api_operation: ApiOperation,
        request: Request<Body>,
    ) -> Result<AxumResponse, ProxyError> {
        let started_at = Instant::now();
        let started_wall_at = chrono::Utc::now();
        let (parts, body) = request.into_parts();
        let (snapshot, api_key) = self.authenticate_api_key(&parts.headers)?;
        self.proxy_authenticated_parts(
            api_operation,
            parts,
            body,
            snapshot,
            api_key,
            RequestLogSource::Client,
            started_wall_at,
            started_at,
        )
        .await
    }

    pub(crate) fn authenticate_api_key(
        &self,
        headers: &HeaderMap,
    ) -> Result<
        (
            Arc<crate::domain::CompiledRuntimeConfig>,
            Arc<CompiledApiKey>,
        ),
        ProxyError,
    > {
        let snapshot = self.runtime.snapshot();
        let api_key = self.authenticate_api_key_in_snapshot(headers, &snapshot)?;
        Ok((snapshot, api_key))
    }

    pub(crate) fn authenticate_api_key_in_snapshot(
        &self,
        headers: &HeaderMap,
        snapshot: &Arc<crate::domain::CompiledRuntimeConfig>,
    ) -> Result<Arc<CompiledApiKey>, ProxyError> {
        let client_key = parse_bearer_token(headers).inspect_err(|_| {
            trace_unlogged("invalid_api_key");
        })?;
        let api_key = snapshot.authenticate(client_key).ok_or_else(|| {
            trace_unlogged("invalid_or_expired_api_key");
            ProxyError::invalid_api_key()
        })?;
        Ok(api_key)
    }

    #[allow(clippy::too_many_arguments)]
    async fn proxy_authenticated_parts(
        &self,
        api_operation: ApiOperation,
        parts: axum::http::request::Parts,
        body: Body,
        snapshot: Arc<crate::domain::CompiledRuntimeConfig>,
        api_key: Arc<CompiledApiKey>,
        request_source: RequestLogSource,
        started_wall_at: chrono::DateTime<chrono::Utc>,
        started_at: Instant,
    ) -> Result<AxumResponse, ProxyError> {
        let api_format = api_operation.api_format();
        if !api_key.permits(ApiKeyPermission::Proxy) {
            trace_unlogged("proxy_permission_denied");
            return Err(ProxyError::forbidden("This API key cannot proxy requests."));
        }
        let admission = match self.admission.admit(&api_key) {
            Ok(lease) => lease,
            Err(AdmissionError::RateLimited { retry_after }) => {
                trace_unlogged("rate_limited");
                return Err(ProxyError::rate_limited(retry_after));
            }
            Err(AdmissionError::ConcurrentLimited) => {
                trace_unlogged("concurrent_limited");
                return Err(ProxyError::concurrent_limited());
            }
            Err(AdmissionError::InsufficientQuota) => {
                trace_unlogged("insufficient_quota");
                return Err(ProxyError::insufficient_quota());
            }
        };

        let (original_body, client_body_decoded) = if api_operation == ApiOperation::ImagesEdit {
            match self.image_edit_body.capture(&parts.headers, body).await {
                Ok(value) => (PreparedRequestBody::ImageEdit(value), false),
                Err(error) => {
                    trace_unlogged("invalid_image_edit_body");
                    return Err(ProxyError::image_edit_body(error));
                }
            }
        } else {
            let value = match read_json_request_body(
                api_operation,
                &parts.headers,
                body,
                self.max_request_body_bytes,
            )
            .await
            {
                Ok(value) => value,
                Err(error) => {
                    trace_unlogged(error.trace_reason());
                    return Err(error.into_proxy_error());
                }
            };
            let (value, decoded) = value;
            (PreparedRequestBody::Json(value), decoded)
        };
        let interface = RequestInterface::for_http(api_operation);
        let (original_body, client_body_changed) = match original_body.apply_policy(interface) {
            Ok(value) => value,
            Err(error) => {
                trace_unlogged("request_policy_rejected");
                return Err(ProxyError::request_policy(error));
            }
        };
        let (original_body, fast_mode_filtered) =
            match original_body.filter_fast_mode(api_key.filter_fast_mode(), interface) {
                Ok(value) => value,
                Err(error) => {
                    trace_unlogged("request_policy_rejected");
                    return Err(ProxyError::request_policy(error));
                }
            };
        let mut client_headers = match filter_client_headers(interface, &parts.headers) {
            Ok(headers) => headers,
            Err(error) => {
                trace_unlogged("request_policy_rejected");
                return Err(ProxyError::request_policy(error));
            }
        };
        if api_key.filter_fast_mode() {
            client_headers.remove(OPENAI_SERVICE_TIER_HEADER);
        }
        let parsed = match parse_request(api_operation, &original_body, &client_headers) {
            Ok(value) => value,
            Err(error) => {
                trace_unlogged("malformed_or_overlength_model");
                return Err(error);
            }
        };
        let resolved_service_tier = if matches!(
            api_operation,
            ApiOperation::ChatCompletions | ApiOperation::Responses
        ) {
            if let Some(rule) = snapshot
                .operation_rule(api_operation, &parsed.model)
                .filter(|rule| api_key.permits_route(rule.route_slot()))
            {
                validate_requested_service_tier(
                    rule.advanced_billing(),
                    &parsed.model,
                    &parsed.requested_service_tier,
                )?
            } else {
                None
            }
        } else {
            None
        };
        let session_affinity = match_session_affinity(
            snapshot.system_settings().session_affinity(),
            api_format,
            &parsed.model,
            &client_headers,
            original_body
                .json_bytes()
                .map(Bytes::as_ref)
                .unwrap_or_default(),
        );
        let route = match self.routing.select_operation_with_affinity(
            &snapshot,
            &api_key,
            api_operation,
            parsed.request_protocol,
            &parsed.model,
            session_affinity.clone(),
        ) {
            SelectionResult::Selected(route) => route,
            SelectionResult::UnknownOrInaccessibleModel => {
                self.record_rejected(
                    &api_key,
                    request_source,
                    api_format,
                    api_operation,
                    &parsed.model,
                    &parsed.log_metadata,
                    parsed.request_protocol,
                    started_wall_at,
                    started_at,
                );
                return Err(ProxyError::unknown_model(&parsed.model));
            }
            SelectionResult::NoHealthyChannel { rule } => {
                self.record_unrouted(
                    &api_key,
                    request_source,
                    api_format,
                    api_operation,
                    &parsed.model,
                    &parsed.log_metadata,
                    parsed.request_protocol,
                    &rule,
                    started_wall_at,
                    started_at,
                    &ProxyError::no_healthy_channel(),
                );
                return Err(ProxyError::no_healthy_channel());
            }
        };
        let crate::routing::SelectedRoute {
            rule,
            channel,
            candidate_slot,
            channel_slot: _,
            upstream_model,
            session_affinity: selected_session_affinity,
            lease,
        } = route;
        let current_rule = rule;
        let mut current_channel = channel;
        let mut current_candidate_slot = candidate_slot;
        let mut current_upstream_model = upstream_model;
        let mut current_session_affinity = selected_session_affinity;
        let request_multiplier =
            request_billing_multiplier_for_body(current_rule.advanced_billing(), &original_body);
        let mut completion = CompletionGuard::new(
            Arc::clone(&self.request_log_sink),
            &api_key,
            request_source,
            &parsed.model,
            &parsed.log_metadata,
            parsed.request_protocol,
            api_format,
            api_operation,
            &current_rule,
            &current_channel,
            &current_upstream_model,
            lease,
            admission,
            started_wall_at,
            started_at,
            self.automatic_disable.clone(),
            snapshot.system_settings().automatic_disable().clone(),
            current_session_affinity.as_ref(),
            request_multiplier,
            resolved_service_tier,
            self.diagnostics.clone(),
            snapshot.system_settings().diagnostics(),
            original_body.json_bytes().cloned(),
        );
        completion.admit_request_log()?;
        let retry_settings = snapshot.system_settings().request_retry();
        let max_retries = if retry_settings.enabled() {
            retry_settings.max_retries()
        } else {
            0
        };
        let max_attempts = max_retries.saturating_add(1);
        let mut attempt = 1_u32;
        let mut attempted_candidate_slots = AttemptedCandidateSlots::new();

        let request_input = HttpRequestInput {
            method: &parts.method,
            uri: &parts.uri,
            headers: &client_headers,
            body: &original_body,
            body_changed: client_body_changed || fast_mode_filtered || client_body_decoded,
            filter_fast_mode: api_key.filter_fast_mode(),
            client_model: &parsed.model,
            operation: api_operation,
            protocol: parsed.request_protocol,
        };

        loop {
            attempted_candidate_slots.push(current_candidate_slot);
            let affinity_hit = current_session_affinity
                .as_ref()
                .is_some_and(SessionAffinitySelection::cache_hit);
            let prepared_attempt = match self.connectors.prepare(
                &current_channel,
                api_operation,
                affinity_hit,
                &client_headers,
                session_affinity
                    .as_ref()
                    .map(SessionAffinityMatch::session_hash),
                snapshot.plugins(),
            ) {
                Ok(attempt) => attempt,
                Err(error) => {
                    if affinity_hit {
                        completion.set_preserve_affinity_on_failure(true);
                        let error = ProxyError::sticky_connector_unavailable(error);
                        completion
                            .finish_with_proxy_error(RequestOutcome::UpstreamUnavailable, &error);
                        return Err(error);
                    }
                    let retry_route = self.routing.select_operation_with_affinity_excluding(
                        &snapshot,
                        &api_key,
                        api_operation,
                        parsed.request_protocol,
                        &parsed.model,
                        session_affinity.clone(),
                        attempted_candidate_slots.as_slice(),
                    );
                    let SelectionResult::Selected(route) = retry_route else {
                        let error = ProxyError::connector_unavailable(error);
                        completion
                            .finish_with_proxy_error(RequestOutcome::UpstreamUnavailable, &error);
                        return Err(error);
                    };
                    let crate::routing::SelectedRoute {
                        rule,
                        channel,
                        candidate_slot,
                        channel_slot: _,
                        upstream_model,
                        session_affinity: selected_session_affinity,
                        lease,
                    } = route;
                    let request_billing_multiplier = request_billing_multiplier_for_body(
                        rule.advanced_billing(),
                        &original_body,
                    );
                    completion.retry_with_route(
                        error.code(),
                        &rule,
                        &channel,
                        &upstream_model,
                        lease,
                        self.automatic_disable.clone(),
                        snapshot.system_settings().automatic_disable().clone(),
                        selected_session_affinity.as_ref(),
                        request_billing_multiplier,
                    );
                    current_channel = channel;
                    current_candidate_slot = candidate_slot;
                    current_upstream_model = upstream_model;
                    current_session_affinity = selected_session_affinity;
                    continue;
                }
            };
            completion
                .set_preserve_affinity_on_failure(prepared_attempt.preserves_affinity_on_failure());
            completion.set_usage_parser(prepared_attempt.usage_parser(api_operation));
            let outbound = request_input
                .build_for(
                    &current_channel,
                    &current_upstream_model,
                    &prepared_attempt,
                    &self.upstream_clients,
                    snapshot.system_settings().upstream_timeouts(),
                )
                .await
                .map_err(|error| error.finish(&mut completion))?;
            completion.begin_dispatch();
            let send_result =
                match timeout(outbound.timeouts.response_header(), outbound.request.send()).await {
                    Err(_) => Err(PreHeaderFailure::ResponseHeaderTimeout),
                    Ok(Err(error)) if error.is_timeout() && error.is_connect() => {
                        Err(PreHeaderFailure::ConnectTimeout)
                    }
                    Ok(Err(error)) if error.is_connect() => {
                        Err(PreHeaderFailure::ConnectionFailure)
                    }
                    Ok(Err(source)) => {
                        let error = ProxyError::upstream_unavailable();
                        completion.finish_with_error_details(
                            RequestOutcome::UpstreamUnavailable,
                            proxy_error_with_source(&error, &source),
                        );
                        return Err(error);
                    }
                    Ok(Ok(response)) => Ok(response),
                };

            let upstream_response = match send_result {
                Ok(response) => {
                    let status = response.status();
                    prepared_attempt.observe_response(status);
                    completion.response_headers_received();
                    let retry_route = (retry_settings.retries_status(status.as_u16())
                        && prepared_attempt.allows_automatic_retry()
                        && api_operation.permits_automatic_retry()
                        && attempt < max_attempts)
                        .then(|| {
                            self.routing.select_operation_with_affinity_excluding(
                                &snapshot,
                                &api_key,
                                api_operation,
                                parsed.request_protocol,
                                &parsed.model,
                                session_affinity.clone(),
                                attempted_candidate_slots.as_slice(),
                            )
                        });
                    if let Some(SelectionResult::Selected(route)) = retry_route {
                        completion.set_upstream_status(status.as_u16());
                        let crate::routing::SelectedRoute {
                            rule,
                            channel,
                            candidate_slot,
                            channel_slot: _,
                            upstream_model,
                            session_affinity: selected_session_affinity,
                            lease,
                        } = route;
                        let request_billing_multiplier = request_billing_multiplier_for_body(
                            rule.advanced_billing(),
                            &original_body,
                        );
                        drop(response);
                        completion.retry_with_route(
                            "configured_upstream_status",
                            &rule,
                            &channel,
                            &upstream_model,
                            lease,
                            self.automatic_disable.clone(),
                            snapshot.system_settings().automatic_disable().clone(),
                            selected_session_affinity.as_ref(),
                            request_billing_multiplier,
                        );
                        current_channel = channel;
                        current_candidate_slot = candidate_slot;
                        current_upstream_model = upstream_model;
                        current_session_affinity = selected_session_affinity;
                        attempt = attempt.saturating_add(1);
                        continue;
                    }
                    response
                }
                Err(failure) => {
                    failure.record_health(&mut completion);
                    let retry_route = (prepared_attempt.allows_automatic_retry()
                        && api_operation.permits_automatic_retry()
                        && attempt < max_attempts)
                        .then(|| {
                            self.routing.select_operation_with_affinity_excluding(
                                &snapshot,
                                &api_key,
                                api_operation,
                                parsed.request_protocol,
                                &parsed.model,
                                session_affinity.clone(),
                                attempted_candidate_slots.as_slice(),
                            )
                        });
                    let Some(SelectionResult::Selected(route)) = retry_route else {
                        let error = failure.proxy_error();
                        completion.finish_with_proxy_error(failure.outcome(), &error);
                        return Err(error);
                    };
                    let crate::routing::SelectedRoute {
                        rule,
                        channel,
                        candidate_slot,
                        channel_slot: _,
                        upstream_model,
                        session_affinity: selected_session_affinity,
                        lease,
                    } = route;
                    let request_billing_multiplier = request_billing_multiplier_for_body(
                        rule.advanced_billing(),
                        &original_body,
                    );
                    completion.retry_with_route(
                        failure.error_code(),
                        &rule,
                        &channel,
                        &upstream_model,
                        lease,
                        self.automatic_disable.clone(),
                        snapshot.system_settings().automatic_disable().clone(),
                        selected_session_affinity.as_ref(),
                        request_billing_multiplier,
                    );
                    current_channel = channel;
                    current_candidate_slot = candidate_slot;
                    current_upstream_model = upstream_model;
                    current_session_affinity = selected_session_affinity;
                    attempt = attempt.saturating_add(1);
                    continue;
                }
            };

            let connector_success_response_is_sse = prepared_attempt.successful_response_is_sse();

            let transforms = current_channel.upstream_policy().effective_transforms();
            return response_from_upstream(
                upstream_response,
                outbound.timeouts.stream_idle(),
                completion,
                connector_success_response_is_sse,
                transforms.response_headers(),
                transforms.sse_event_patches().clone(),
                prepared_attempt.response_adapter(parsed.request_protocol),
            )
            .await;
        }
    }

    #[allow(clippy::too_many_arguments)]
    fn record_rejected(
        &self,
        api_key: &CompiledApiKey,
        request_source: RequestLogSource,
        api_format: ApiFormat,
        api_operation: ApiOperation,
        client_model: &str,
        log_metadata: &RequestLogMetadata,
        request_protocol: RequestProtocol,
        started_at: chrono::DateTime<chrono::Utc>,
        started: Instant,
    ) {
        let elapsed = clamp_duration_ms(started.elapsed());
        let error = ProxyError::unknown_model(client_model);
        let event = RequestLogEvent {
            id: Uuid::new_v4(),
            started_at,
            completed_at: completed_at(started_at, started.elapsed()),
            user_id: api_key.user_id(),
            api_key_id: api_key.id(),
            request_source,
            api_format,
            api_operation,
            request_protocol,
            client_model: client_model.to_owned(),
            reasoning_effort: log_metadata.reasoning_effort.clone(),
            fast_mode: log_metadata.fast_mode,
            upstream_model: None,
            model_rule_id: None,
            channel_group_id: None,
            channel_id: None,
            upstream_credential_id: None,
            model_id: None,
            outcome: RequestLogOutcome::Rejected,
            response_status_code: Some(StatusCode::NOT_FOUND.as_u16()),
            ttft_ms: None,
            total_duration_ms: elapsed,
            billing: None,
            error_code: error.code.map(str::to_owned),
            error_summary: error.request_log_details().summary,
        };
        tracing::info!(event = "proxy_request_completed", request_id = %event.id, api_key_id = %api_key.id(), api_format = ?api_format, dispatch_attempts = 0, outcome = "rejected", "proxy request completed");
        self.request_log_sink.try_record(event);
    }

    #[allow(clippy::too_many_arguments)]
    fn record_unrouted(
        &self,
        api_key: &CompiledApiKey,
        request_source: RequestLogSource,
        api_format: ApiFormat,
        api_operation: ApiOperation,
        client_model: &str,
        log_metadata: &RequestLogMetadata,
        request_protocol: RequestProtocol,
        rule: &CompiledModelRule,
        started_at: chrono::DateTime<chrono::Utc>,
        started: Instant,
        error: &ProxyError,
    ) {
        let event = RequestLogEvent {
            id: Uuid::new_v4(),
            started_at,
            completed_at: completed_at(started_at, started.elapsed()),
            user_id: api_key.user_id(),
            api_key_id: api_key.id(),
            request_source,
            api_format,
            api_operation,
            request_protocol,
            client_model: client_model.to_owned(),
            reasoning_effort: log_metadata.reasoning_effort.clone(),
            fast_mode: log_metadata.fast_mode,
            upstream_model: None,
            model_rule_id: Some(rule.id()),
            channel_group_id: None,
            channel_id: None,
            upstream_credential_id: None,
            model_id: Some(rule.model_id()),
            outcome: RequestLogOutcome::Failed,
            response_status_code: Some(error.status.as_u16()),
            ttft_ms: None,
            total_duration_ms: clamp_duration_ms(started.elapsed()),
            billing: None,
            error_code: error.code.map(str::to_owned),
            error_summary: error.request_log_details().summary,
        };
        tracing::info!(event = "proxy_request_completed", request_id = %event.id, api_key_id = %api_key.id(), api_format = ?api_format, dispatch_attempts = 0, outcome = error.code.unwrap_or("unrouted"), "proxy request completed");
        self.request_log_sink.try_record(event);
    }

    pub fn list_models(&self, headers: &HeaderMap) -> Result<ModelsResponse, ProxyError> {
        let client_key = parse_bearer_token(headers)?;
        let snapshot = self.runtime.snapshot();
        let api_key = snapshot
            .authenticate(client_key)
            .ok_or_else(ProxyError::invalid_api_key)?;

        if !api_key.can_list_models() {
            return Err(ProxyError::forbidden("This API key cannot list models."));
        }

        let models = ApiFormat::ALL
            .into_iter()
            .flat_map(|api_format| snapshot.models_for(&api_key, api_format))
            .collect::<BTreeSet<_>>();

        Ok(ModelsResponse {
            object: "list",
            data: models
                .into_iter()
                .map(|id| ModelResponse {
                    id: id.to_string(),
                    object: "model",
                    owned_by: "ai-gateway",
                })
                .collect(),
        })
    }

    pub fn list_models_response(
        &self,
        headers: &HeaderMap,
        uri: &Uri,
    ) -> Result<AxumResponse, ProxyError> {
        let client_key = parse_bearer_token(headers)?;
        let snapshot = self.runtime.snapshot();
        let api_key = snapshot
            .authenticate(client_key)
            .ok_or_else(ProxyError::invalid_api_key)?;

        if !api_key.can_list_models() {
            return Err(ProxyError::forbidden("This API key cannot list models."));
        }

        if !is_codex_models_request(headers, uri) {
            let models = ApiFormat::ALL
                .into_iter()
                .flat_map(|api_format| snapshot.models_for(&api_key, api_format))
                .collect::<BTreeSet<_>>();
            let payload = ModelsResponse {
                object: "list",
                data: models
                    .into_iter()
                    .map(|id| ModelResponse {
                        id: id.to_string(),
                        object: "model",
                        owned_by: "ai-gateway",
                    })
                    .collect(),
            };
            let body = serde_json::to_vec(&payload).expect("models response serializes");
            return Ok(AxumResponse::builder()
                .status(StatusCode::OK)
                .header(CONTENT_TYPE, HeaderValue::from_static("application/json"))
                .body(Body::from(body))
                .expect("models HTTP response builds"));
        }

        let mut accessible_by_slug = BTreeMap::<String, Arc<CompiledModelRule>>::new();
        for rule in snapshot.model_rules() {
            if api_key.permits_route(rule.route_slot()) && api_key.permits_model_capable_route(rule)
            {
                let slug = rule.client_model().to_owned();
                accessible_by_slug
                    .entry(slug)
                    .and_modify(|existing| {
                        if rule.api_operation() == ApiOperation::Responses
                            && existing.api_operation() != ApiOperation::Responses
                        {
                            *existing = Arc::clone(rule);
                        }
                    })
                    .or_insert_with(|| Arc::clone(rule));
            }
        }

        let data = accessible_by_slug
            .keys()
            .map(|id| ModelResponse {
                id: id.clone(),
                object: "model",
                owned_by: "ai-gateway",
            })
            .collect::<Vec<_>>();

        let mut codex_models = accessible_by_slug
            .iter()
            .enumerate()
            .map(|(index, (slug, rule))| {
                let prefer_websockets = snapshot
                    .operation_rule(ApiOperation::ResponsesWebSocket, slug)
                    .is_some_and(|ws_rule| {
                        api_key.permits_route(ws_rule.route_slot())
                            && api_key.permits_model_capable_route(&ws_rule)
                    });
                let advanced = rule.advanced_billing();
                build_codex_model_info(
                    slug,
                    rule.display_name(),
                    i32::try_from(index).unwrap_or(i32::MAX),
                    prefer_websockets,
                    advanced.service_tiers(),
                    advanced.client_capabilities(),
                )
            })
            .collect::<Vec<_>>();
        codex_models.sort_by(|left, right| {
            left.priority
                .cmp(&right.priority)
                .then_with(|| left.slug.cmp(&right.slug))
        });

        let payload = CodexModelsListResponse {
            object: "list",
            data,
            models: codex_models,
        };
        let body = serde_json::to_vec(&payload).expect("codex models response serializes");
        let etag = compute_models_etag(&body);
        let etag_value =
            HeaderValue::from_str(&etag).expect("hex ETag is a valid HTTP header value");

        if if_none_match_matches(headers, &etag) {
            return Ok(AxumResponse::builder()
                .status(StatusCode::NOT_MODIFIED)
                .header(ETAG, etag_value)
                .body(Body::empty())
                .expect("304 response builds"));
        }

        Ok(AxumResponse::builder()
            .status(StatusCode::OK)
            .header(CONTENT_TYPE, HeaderValue::from_static("application/json"))
            .header(ETAG, etag_value)
            .body(Body::from(body))
            .expect("codex models HTTP response builds"))
    }
}

fn is_codex_models_request(headers: &HeaderMap, uri: &Uri) -> bool {
    if uri.query().is_some_and(|query| {
        query.split('&').any(|pair| {
            let key = pair.split('=').next().unwrap_or("");
            key == "client_version"
        })
    }) {
        return true;
    }
    if headers
        .get("originator")
        .and_then(|value| value.to_str().ok())
        .is_some_and(|value| {
            value
                .trim()
                .get(..5)
                .is_some_and(|prefix| prefix.eq_ignore_ascii_case("codex"))
        })
    {
        return true;
    }
    if headers
        .get(axum::http::header::USER_AGENT)
        .and_then(|value| value.to_str().ok())
        .is_some_and(|value| value.to_ascii_lowercase().contains("codex"))
    {
        return true;
    }
    headers
        .keys()
        .any(|name| name.as_str().starts_with("x-codex-"))
}

fn compute_models_etag(body: &[u8]) -> String {
    let digest = Sha256::digest(body);
    let mut hex = String::with_capacity(34);
    hex.push('"');
    for byte in &digest[..16] {
        use std::fmt::Write as _;
        let _ = write!(&mut hex, "{byte:02x}");
    }
    hex.push('"');
    hex
}

fn if_none_match_matches(headers: &HeaderMap, etag: &str) -> bool {
    let target = strip_weak_prefix(etag);
    headers.get_all(IF_NONE_MATCH).iter().any(|value| {
        value.to_str().is_ok_and(|raw| {
            raw.split(',').any(|candidate| {
                let candidate = candidate.trim();
                candidate == "*" || strip_weak_prefix(candidate) == target
            })
        })
    })
}

fn strip_weak_prefix(etag: &str) -> &str {
    etag.strip_prefix("W/")
        .or_else(|| etag.strip_prefix("w/"))
        .unwrap_or(etag)
}

#[derive(Serialize)]
pub struct ModelsResponse {
    object: &'static str,
    data: Vec<ModelResponse>,
}

#[derive(Serialize)]
struct CodexModelsListResponse {
    object: &'static str,
    data: Vec<ModelResponse>,
    models: Vec<CodexModelInfo>,
}

#[derive(Serialize)]
struct ModelResponse {
    id: String,
    object: &'static str,
    owned_by: &'static str,
}

#[cfg(test)]
mod tests;
