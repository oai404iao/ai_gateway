//! Built-in and plugin connector attempt dispatch.

mod host_boundary;

use ai_gateway_connector_host::{ConnectorPlugins, Plugin, PluginError};
use ai_gateway_connector_sdk::{
    AttemptAuthMode, AttemptDescriptor, ConnectorProtocol, ResponseMode,
};
use axum::http::{
    HeaderMap, HeaderName, HeaderValue, Uri,
    header::{AUTHORIZATION, CONTENT_TYPE},
};
use bytes::Bytes;
use reqwest::{StatusCode, Url};
use serde_json::{Value, json};
use std::sync::{Arc, OnceLock};
use uuid::Uuid;

use crate::{
    domain::{ApiOperation, CompiledChannel, ConnectorKind, RequestProtocol, UpstreamAuth},
    request_policy::{client_header_allowed, connection_header_names, request_header_is_protected},
};

use super::codex::{
    CodexAttemptError, CodexConnectorService, HostOauthAttempt, plugin_error as codex_plugin_error,
};
use super::oauth::HostOauthCredentialUnavailable;
use super::request_body::{ImageEditBodyError, ImageEditRequestBody, ReplayableRequestBody};
use super::response_adapter::ResponseAdapterConfig;
use super::usage::UsageParserConfig;
pub(crate) use host_boundary::sanitize_outbound_request_headers;
use host_boundary::{apply_plugin_headers, validate_plugin_body, validate_plugin_target};

#[derive(Clone, Default)]
pub struct UpstreamConnectorRegistry {
    oauth: Option<CodexConnectorService>,
}

impl UpstreamConnectorRegistry {
    #[must_use]
    pub fn with_codex(mut self, service: CodexConnectorService) -> Self {
        self.oauth = Some(service);
        self
    }

    #[inline(never)]
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn prepare(
        &self,
        channel: &CompiledChannel,
        api_operation: ApiOperation,
        request_id: Uuid,
        affinity_cache_hit: bool,
        client_headers: &HeaderMap,
        affinity_hash: Option<[u8; 32]>,
        plugins: &ConnectorPlugins,
    ) -> Result<PreparedUpstreamAttempt, ConnectorUnavailable> {
        if matches!(channel.connector_kind(), ConnectorKind::OpenAiCompatible) {
            return Ok(PreparedUpstreamAttempt::OpenAiCompatible);
        }
        self.prepare_plugin(
            channel,
            api_operation,
            request_id,
            affinity_cache_hit,
            client_headers,
            affinity_hash,
            plugins,
        )
    }

    #[inline(never)]
    #[allow(clippy::too_many_arguments)]
    fn prepare_plugin(
        &self,
        channel: &CompiledChannel,
        api_operation: ApiOperation,
        request_id: Uuid,
        affinity_cache_hit: bool,
        client_headers: &HeaderMap,
        affinity_hash: Option<[u8; 32]>,
        plugins: &ConnectorPlugins,
    ) -> Result<PreparedUpstreamAttempt, ConnectorUnavailable> {
        let connector = channel.connector_kind();
        let plugin_id = connector.as_str();
        let plugin = plugins
            .get(plugin_id)
            .ok_or(ConnectorUnavailable::Missing)?;
        let codex = connector == ConnectorKind::CodexOauth;
        let unavailable = if codex {
            ConnectorUnavailable::Codex(HostOauthCredentialUnavailable::Unavailable)
        } else {
            ConnectorUnavailable::Missing
        };
        let descriptor = plugin
            .attempt_descriptor(api_operation.as_str())
            .map_err(|_| unavailable)?
            .clone();
        let oauth = if descriptor.auth_mode == AttemptAuthMode::HostOauth {
            let service = self.oauth.as_ref().ok_or(ConnectorUnavailable::Missing)?;
            let credential_id = channel
                .credential_id()
                .ok_or(ConnectorUnavailable::Missing)?;
            let credential = service
                .runtime()
                .credential(credential_id, affinity_cache_hit)
                .map_err(|error| {
                    if codex {
                        ConnectorUnavailable::Codex(error)
                    } else {
                        ConnectorUnavailable::Oauth(error)
                    }
                })?;
            if credential.context().plugin_id != plugin_id {
                return Err(ConnectorUnavailable::Missing);
            }
            Some(HostOauthAttempt::new(credential, service.clone()))
        } else if codex {
            return Err(unavailable);
        } else {
            None
        };
        let request_context = if plugin
            .manifest()
            .commands
            .iter()
            .any(|command| command == "attempt.context")
        {
            let headers = context_headers(client_headers, &descriptor);
            Some(
                plugin
                    .call(
                        "attempt.context",
                        &json!({
                            "operation": api_operation,
                            "credential_id": oauth.as_ref().map(HostOauthAttempt::credential_id),
                            "request_id": request_id,
                            "affinity_hash": affinity_hash,
                            "headers": headers,
                        }),
                        &[],
                    )
                    .map_err(|_| unavailable)?
                    .metadata,
            )
        } else {
            None
        };
        Ok(PreparedUpstreamAttempt::Plugin(Box::new(PluginAttempt {
            plugin,
            operation: api_operation,
            descriptor,
            request_context,
            image_content_type: OnceLock::new(),
            oauth,
        })))
    }

    #[must_use]
    pub(crate) fn can_attempt_responses_websocket(
        &self,
        channel: &CompiledChannel,
        plugins: &ConnectorPlugins,
    ) -> bool {
        let connector = channel.connector_kind();
        if connector == ConnectorKind::OpenAiCompatible {
            return true;
        }
        let Some(plugin) = plugins.get(connector.as_str()) else {
            return false;
        };
        let Ok(descriptor) = plugin.attempt_descriptor(ApiOperation::ResponsesWebSocket.as_str())
        else {
            return false;
        };
        if !descriptor
            .protocols
            .iter()
            .any(|entry| entry.protocol == ConnectorProtocol::Websocket)
        {
            return false;
        }
        descriptor.auth_mode == AttemptAuthMode::ChannelStandard
            || self.oauth.as_ref().is_some_and(|service| {
                // Model and request affinity are unavailable at Upgrade. Draining leases may still qualify.
                channel.credential_id().is_some_and(|id| {
                    service
                        .runtime()
                        .credential(id, true)
                        .is_ok_and(|credential| {
                            credential.context().plugin_id == connector.as_str()
                        })
                })
            })
    }
}

pub(crate) enum PreparedUpstreamAttempt {
    OpenAiCompatible,
    Plugin(Box<PluginAttempt>),
}

pub(crate) struct PluginAttempt {
    plugin: Arc<Plugin>,
    operation: ApiOperation,
    descriptor: AttemptDescriptor,
    request_context: Option<Value>,
    image_content_type: OnceLock<HeaderValue>,
    oauth: Option<HostOauthAttempt>,
}

impl PreparedUpstreamAttempt {
    pub(crate) fn usage_parser(&self, operation: ApiOperation) -> UsageParserConfig {
        match self {
            Self::OpenAiCompatible => UsageParserConfig::for_operation(operation),
            Self::Plugin(attempt) => {
                UsageParserConfig::for_plugin(&attempt.plugin, attempt.operation)
            }
        }
    }

    pub(crate) fn plugin_generation_id(&self) -> Option<&str> {
        match self {
            Self::OpenAiCompatible => None,
            Self::Plugin(attempt) => Some(attempt.plugin.generation_id()),
        }
    }

    pub(crate) async fn adapt_image_edit(
        &self,
        body: ImageEditRequestBody,
    ) -> Result<ReplayableRequestBody, ConnectorAttemptError> {
        match self {
            Self::OpenAiCompatible => body
                .into_openai_replayable()
                .await
                .map_err(ConnectorAttemptError::RequestBody),
            Self::Plugin(attempt) => attempt.adapt_image_edit(body).await,
        }
    }

    pub(crate) fn adapt_json_body(
        &self,
        body: Bytes,
        request_protocol: RequestProtocol,
    ) -> Result<Bytes, ConnectorAttemptError> {
        match self {
            Self::OpenAiCompatible => Ok(body),
            Self::Plugin(attempt) => attempt.adapt_json_body(body, request_protocol),
        }
    }

    pub(crate) fn upstream_url(
        &self,
        channel: &CompiledChannel,
        uri: &Uri,
    ) -> Result<Url, ConnectorAttemptError> {
        match self {
            Self::OpenAiCompatible => standard_upstream_url(channel, uri),
            Self::Plugin(attempt) => attempt.upstream_url(channel, uri),
        }
    }

    pub(crate) fn inject_headers(
        &self,
        headers: &mut HeaderMap,
        channel: &CompiledChannel,
        request_protocol: RequestProtocol,
    ) -> Result<(), ConnectorAttemptError> {
        match self {
            Self::OpenAiCompatible => inject_standard_auth(headers, channel),
            Self::Plugin(attempt) => attempt.inject_headers(headers, channel, request_protocol),
        }?;
        sanitize_outbound_request_headers(headers);
        Ok(())
    }

    #[must_use]
    pub(crate) fn allows_automatic_retry(&self) -> bool {
        match self {
            Self::OpenAiCompatible => true,
            Self::Plugin(attempt) => attempt.descriptor.capabilities.allows_automatic_retry,
        }
    }

    #[must_use]
    pub(crate) fn preserves_affinity_on_failure(&self) -> bool {
        matches!(self, Self::Plugin(attempt) if attempt.descriptor.capabilities.preserves_affinity_on_failure)
    }

    #[must_use]
    pub(crate) fn successful_response_is_sse(&self) -> bool {
        matches!(self, Self::Plugin(attempt) if attempt.descriptor.capabilities.successful_response_is_sse)
    }

    #[must_use]
    pub(crate) fn changes_request_body(&self) -> bool {
        matches!(self, Self::Plugin(attempt) if attempt.descriptor.capabilities.changes_request_body)
    }

    pub(crate) fn uses_codex_websocket_protocol(&self) -> bool {
        matches!(self, Self::Plugin(attempt) if attempt.is_codex())
    }

    pub(crate) fn observe_response(&self, status: StatusCode) {
        if status == StatusCode::UNAUTHORIZED
            && let Self::Plugin(attempt) = self
            && let Some(oauth) = &attempt.oauth
        {
            oauth.report_unauthorized();
        }
    }

    pub(crate) fn response_adapter(
        &self,
        protocol: RequestProtocol,
    ) -> Option<ResponseAdapterConfig> {
        let Self::Plugin(attempt) = self else {
            return None;
        };
        let mode = attempt.response_mode(protocol)?;
        (mode != ResponseMode::Passthrough).then(|| ResponseAdapterConfig {
            plugin: Arc::clone(&attempt.plugin),
            operation: attempt.operation,
            mode,
        })
    }
}

impl PluginAttempt {
    fn is_codex(&self) -> bool {
        self.oauth.as_ref().is_some_and(HostOauthAttempt::is_codex)
    }

    fn response_mode(&self, protocol: RequestProtocol) -> Option<ResponseMode> {
        self.descriptor
            .protocols
            .iter()
            .find(|entry| entry.protocol == connector_protocol(protocol))
            .map(|entry| entry.response)
    }

    fn metadata(&self, protocol: RequestProtocol) -> Value {
        let mut metadata = json!({"operation": self.operation, "protocol": protocol});
        if let Some(context) = &self.request_context {
            metadata["request_context"] = context.clone();
        }
        metadata
    }

    fn map_error(
        &self,
        error: PluginError,
        default: ConnectorAttemptError,
    ) -> ConnectorAttemptError {
        if self.is_codex() {
            codex_plugin_error(error).into()
        } else {
            default
        }
    }

    async fn adapt_image_edit(
        &self,
        body: ImageEditRequestBody,
    ) -> Result<ReplayableRequestBody, ConnectorAttemptError> {
        if self.operation != ApiOperation::ImagesEdit {
            return Err(ConnectorAttemptError::InvalidTarget);
        }
        let (body, content_type) = body
            .to_plugin_body(&self.plugin)
            .await
            .map_err(ConnectorAttemptError::RequestBody)?;
        if self.is_codex() && content_type != "application/json" {
            return Err(ConnectorAttemptError::InvalidTarget);
        }
        self.image_content_type
            .set(content_type)
            .map_err(|_| ConnectorAttemptError::InvalidTarget)?;
        Ok(body)
    }

    fn adapt_json_body(
        &self,
        body: Bytes,
        protocol: RequestProtocol,
    ) -> Result<Bytes, ConnectorAttemptError> {
        let supported_protocol = self.response_mode(protocol).is_some();
        // Pinned Codex returns operation-specific client errors for unsupported streaming modes.
        if !supported_protocol && !self.is_codex() {
            return Err(ConnectorAttemptError::InvalidTarget);
        }
        let output = self
            .plugin
            .call("attempt.body", &self.metadata(protocol), &body)
            .map_err(|error| self.map_error(error, ConnectorAttemptError::InvalidTarget))?;
        if !supported_protocol {
            return Err(ConnectorAttemptError::InvalidTarget);
        }
        let validated = validate_plugin_body(&body, &output.body)?;
        if let Some(codex) = self.oauth.as_ref().filter(|oauth| oauth.is_codex()) {
            codex.bind_response_routing(self.operation, validated)?;
        }
        Ok(Bytes::from(output.body))
    }

    fn upstream_url(
        &self,
        channel: &CompiledChannel,
        uri: &Uri,
    ) -> Result<Url, ConnectorAttemptError> {
        let base = channel.base_url();
        let mut metadata = json!({
            "operation": self.operation, "base_url": base.as_str(), "query": uri.query(),
        });
        if !self.is_codex() {
            metadata["path"] = json!(uri.path());
        }
        let output = self
            .plugin
            .call("attempt.target", &metadata, &[])
            .map_err(|error| self.map_error(error, ConnectorAttemptError::InvalidTarget))?;
        let url = output.metadata["url"]
            .as_str()
            .ok_or(ConnectorAttemptError::InvalidTarget)?;
        validate_plugin_target(base, url)
    }

    fn inject_headers(
        &self,
        headers: &mut HeaderMap,
        channel: &CompiledChannel,
        protocol: RequestProtocol,
    ) -> Result<(), ConnectorAttemptError> {
        let mut metadata = self.metadata(protocol);
        if let Some(codex) = self.oauth.as_ref().filter(|oauth| oauth.is_codex()) {
            headers.remove("x-codex-routing-hint");
            codex.add_header_metadata(&mut metadata);
        }
        metadata["headers"] = header_metadata(headers.iter());
        let output = self
            .plugin
            .call("attempt.headers", &metadata, &[])
            .map_err(|error| self.map_error(error, ConnectorAttemptError::InvalidCredentials))?;
        let mut updated = apply_plugin_headers(headers, &output.metadata)?;
        if let Some(content_type) = self.image_content_type.get() {
            updated.insert(CONTENT_TYPE, content_type.clone());
        }
        if let Some(oauth) = &self.oauth {
            if oauth.is_codex() {
                oauth.validate_headers(&updated)?;
            } else {
                oauth.inject_bearer(&mut updated)?;
            }
        } else {
            updated.remove(AUTHORIZATION);
            inject_standard_auth(&mut updated, channel)?;
        }
        *headers = updated;
        Ok(())
    }
}

fn context_headers(headers: &HeaderMap, descriptor: &AttemptDescriptor) -> Value {
    let connection_names = connection_header_names(headers);
    header_metadata(headers.iter().filter(|(name, _)| {
        descriptor
            .context_headers
            .iter()
            .any(|header| name.as_str().eq_ignore_ascii_case(header))
            && client_header_allowed(name)
            && !request_header_is_protected(name.as_str())
            && !connection_names.contains(*name)
    }))
}

fn header_metadata<'a>(headers: impl Iterator<Item = (&'a HeaderName, &'a HeaderValue)>) -> Value {
    Value::Object(
        headers
            .filter_map(|(name, value)| {
                value
                    .to_str()
                    .ok()
                    .map(|value| (name.to_string(), Value::String(value.into())))
            })
            .collect(),
    )
}

fn connector_protocol(protocol: RequestProtocol) -> ConnectorProtocol {
    match protocol {
        RequestProtocol::NonStream => ConnectorProtocol::NonStream,
        RequestProtocol::Sse => ConnectorProtocol::Sse,
        RequestProtocol::WebSocket => ConnectorProtocol::Websocket,
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ConnectorUnavailable {
    Missing,
    Codex(HostOauthCredentialUnavailable),
    Oauth(HostOauthCredentialUnavailable),
}

impl ConnectorUnavailable {
    #[must_use]
    pub(crate) const fn code(self) -> &'static str {
        match self {
            Self::Missing => "upstream_connector_missing",
            Self::Codex(HostOauthCredentialUnavailable::Missing) => "codex_credential_missing",
            Self::Codex(HostOauthCredentialUnavailable::Draining) => "codex_credential_draining",
            Self::Codex(HostOauthCredentialUnavailable::Unavailable) => {
                "codex_credential_unavailable"
            }
            Self::Codex(HostOauthCredentialUnavailable::Disabled) => "codex_credential_disabled",
            Self::Codex(HostOauthCredentialUnavailable::Expired) => "codex_credential_expired",
            Self::Oauth(HostOauthCredentialUnavailable::Missing) => "oauth_credential_missing",
            Self::Oauth(HostOauthCredentialUnavailable::Draining) => "oauth_credential_draining",
            Self::Oauth(HostOauthCredentialUnavailable::Unavailable) => {
                "oauth_credential_unavailable"
            }
            Self::Oauth(HostOauthCredentialUnavailable::Disabled) => "oauth_credential_disabled",
            Self::Oauth(HostOauthCredentialUnavailable::Expired) => "oauth_credential_expired",
        }
    }

    #[must_use]
    pub(crate) const fn sticky_code(self) -> &'static str {
        match self {
            Self::Codex(_) => "codex_sticky_credential_unavailable",
            Self::Oauth(_) => "oauth_sticky_credential_unavailable",
            Self::Missing => "upstream_connector_sticky_unavailable",
        }
    }
}

#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) enum ConnectorAttemptError {
    ClientRequest {
        message: &'static str,
        param: &'static str,
        code: &'static str,
    },
    RequestBody(ImageEditBodyError),
    InvalidTarget,
    InvalidCredentials,
}

impl From<CodexAttemptError> for ConnectorAttemptError {
    fn from(value: CodexAttemptError) -> Self {
        match value {
            CodexAttemptError::StreamingRequired => Self::ClientRequest {
                message: "Codex OAuth channels currently require `stream: true`.",
                param: "stream",
                code: "codex_streaming_required",
            },
            CodexAttemptError::SearchStreamingUnsupported => Self::ClientRequest {
                message: "Standalone web search does not support streaming.",
                param: "stream",
                code: "standalone_web_search_streaming_unsupported",
            },
            CodexAttemptError::ImageStreamingUnsupported => Self::ClientRequest {
                message: "Codex OAuth Images generation does not support streaming.",
                param: "stream",
                code: "image_streaming_unsupported",
            },
            CodexAttemptError::UnsupportedOperation => Self::InvalidTarget,
            CodexAttemptError::InvalidRequestBody => Self::ClientRequest {
                message: "Request body must be a JSON object.",
                param: "body",
                code: "invalid_request",
            },
            CodexAttemptError::InvalidTarget => Self::InvalidTarget,
            CodexAttemptError::InvalidCredentials => Self::InvalidCredentials,
            CodexAttemptError::PolicyRejected { code, param } => Self::ClientRequest {
                message: "The selected connector rejected an unsupported request field or value.",
                param,
                code,
            },
        }
    }
}

pub(crate) fn standard_upstream_url(
    channel: &CompiledChannel,
    uri: &Uri,
) -> Result<Url, ConnectorAttemptError> {
    let base = channel.base_url().as_str().trim_end_matches('/');
    let query = uri
        .query()
        .map_or_else(String::new, |query| format!("?{query}"));
    Url::parse(&format!("{base}{}{query}", uri.path()))
        .map_err(|_| ConnectorAttemptError::InvalidTarget)
}

pub(crate) fn inject_standard_auth(
    headers: &mut HeaderMap,
    channel: &CompiledChannel,
) -> Result<(), ConnectorAttemptError> {
    match channel.upstream_auth() {
        UpstreamAuth::None => {}
        UpstreamAuth::Bearer(token) => {
            headers.insert(
                AUTHORIZATION,
                HeaderValue::from_str(&format!("Bearer {token}"))
                    .map_err(|_| ConnectorAttemptError::InvalidCredentials)?,
            );
        }
        UpstreamAuth::Header { name, value } => {
            headers.insert(
                name.clone(),
                HeaderValue::from_str(value)
                    .map_err(|_| ConnectorAttemptError::InvalidCredentials)?,
            );
        }
    }
    Ok(())
}

#[cfg(test)]
pub(crate) mod tests {
    use std::{collections::HashSet, sync::Arc};

    use reqwest::header::HeaderName;
    use uuid::Uuid;

    use rust_decimal::Decimal;

    use crate::domain::{
        ApiFormat, CompiledChannel, CompiledChannelUpstreamPolicy, ConnectorKind,
        RequestCompression,
    };

    use super::*;

    #[test]
    fn context_headers_follow_the_descriptor_and_host_policy() {
        let mut headers = HeaderMap::new();
        for (name, value) in [
            ("session-id", "session"),
            ("thread-id", "thread"),
            ("x-codex-window-id", "window"),
            ("authorization", "Bearer downstream-secret"),
            ("x-api-key", "downstream-secret"),
            ("cookie", "id=private"),
            ("connection", "x-request-id"),
            ("x-request-id", "hop-only"),
        ] {
            headers.insert(name, HeaderValue::from_static(value));
        }
        let mut descriptor: AttemptDescriptor = serde_json::from_value(json!({
            "capabilities": {"changes_request_body": false, "preserves_affinity_on_failure": false, "successful_response_is_sse": false},
            "protocols": [{"protocol": "sse", "response": "passthrough"}],
            "context_headers": ["Session-Id", "Authorization", "Cookie", "X-Request-Id"],
        })).unwrap();
        assert_eq!(
            context_headers(&headers, &descriptor),
            json!({"session-id":"session"})
        );
        descriptor.context_headers.clear();
        assert_eq!(context_headers(&headers, &descriptor), json!({}));
    }

    #[cfg(target_os = "linux")]
    fn fixture(
        empty_commands: bool,
    ) -> Result<ConnectorPlugins, ai_gateway_connector_host::PluginError> {
        fixture_with_mode(empty_commands, 0)
    }

    #[cfg(target_os = "linux")]
    pub(crate) fn fixture_with_mode(
        empty_commands: bool,
        body_mode: u8,
    ) -> Result<ConnectorPlugins, ai_gateway_connector_host::PluginError> {
        use sha2::{Digest, Sha256};
        use std::path::PathBuf;

        let codex_path = PathBuf::from(
            std::env::var_os("AI_GATEWAY_TEST_CODEX_PLUGIN")
                .expect("run scripts/prepare-connector-tests.sh and export its plugin path"),
        );
        let filename = if empty_commands {
            "fixture-empty.so".to_owned()
        } else {
            format!("fixture-{body_mode}.so")
        };
        let path = codex_path
            .parent()
            .expect("the test Codex plugin path must have a parent directory")
            .join(filename);
        let bytes = std::fs::read(&path).unwrap_or_else(|error| {
            panic!(
                "missing prepared connector fixture {}: {error}; rerun scripts/prepare-connector-tests.sh",
                path.display()
            )
        });
        let sha256 = Sha256::digest(bytes)
            .iter()
            .map(|byte| format!("{byte:02x}"))
            .collect();
        ConnectorPlugins::load(&[ai_gateway_connector_host::PluginConfig {
            id: "fixture".into(),
            path,
            sha256,
        }])
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn generic_external_connector_cannot_add_authorization_to_other_auth_modes() {
        let plugins = fixture(false).unwrap();
        let registry = UpstreamConnectorRegistry::default();
        for auth in [
            UpstreamAuth::None,
            UpstreamAuth::Header {
                name: HeaderName::from_static("x-provider"),
                value: Arc::from("host-selected-secret"),
            },
        ] {
            let custom_header = matches!(auth, UpstreamAuth::Header { .. });
            let channel = CompiledChannel::from_capability(
                Uuid::new_v4(),
                Uuid::new_v4(),
                crate::domain::ChannelIdentity::for_test(crate::domain::ApiOperation::Responses),
                ConnectorKind::parse("fixture").unwrap(),
                RequestCompression::Default,
                Url::parse("https://upstream.test/base").unwrap(),
                Decimal::ONE,
                auth,
                HashSet::new(),
                false,
                false,
                None,
                CompiledChannelUpstreamPolicy::transparent(ApiFormat::OpenAiResponses),
            );
            let attempt = registry
                .prepare(
                    &channel,
                    ApiOperation::Responses,
                    Uuid::new_v4(),
                    false,
                    &HeaderMap::new(),
                    None,
                    &plugins,
                )
                .unwrap();
            let mut headers = HeaderMap::new();
            attempt
                .inject_headers(&mut headers, &channel, RequestProtocol::Sse)
                .unwrap();
            assert!(!headers.contains_key(AUTHORIZATION));
            assert_eq!(
                headers["x-provider"],
                if custom_header {
                    "host-selected-secret"
                } else {
                    "fixture"
                }
            );
        }
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn generic_external_connector_dispatches_through_native_abi_with_host_auth() {
        let plugins = fixture(false).unwrap();
        let registry = UpstreamConnectorRegistry::default();
        let channel = CompiledChannel::from_capability(
            Uuid::new_v4(),
            Uuid::new_v4(),
            crate::domain::ChannelIdentity::for_test(crate::domain::ApiOperation::Responses),
            ConnectorKind::parse("fixture").unwrap(),
            RequestCompression::Default,
            Url::parse("https://upstream.test/base").unwrap(),
            Decimal::ONE,
            UpstreamAuth::Bearer(Arc::from("host-owned-secret")),
            HashSet::new(),
            false,
            false,
            None,
            CompiledChannelUpstreamPolicy::transparent(ApiFormat::OpenAiResponses),
        );
        let mut attempt = registry
            .prepare(
                &channel,
                ApiOperation::Responses,
                Uuid::new_v4(),
                false,
                &HeaderMap::new(),
                None,
                &plugins,
            )
            .unwrap();
        let body = Bytes::from_static(br#"{ "model":"selected","input":"hello","stream":true }"#);
        assert_eq!(
            attempt
                .adapt_json_body(body.clone(), RequestProtocol::Sse)
                .unwrap(),
            body
        );
        assert_eq!(
            attempt
                .upstream_url(&channel, &"/v1/responses".parse().unwrap())
                .unwrap()
                .as_str(),
            "https://upstream.test/base/responses"
        );
        let mut headers = HeaderMap::new();
        headers.insert("x-remove", HeaderValue::from_static("old"));
        attempt
            .inject_headers(&mut headers, &channel, RequestProtocol::Sse)
            .unwrap();
        assert_eq!(headers["authorization"], "Bearer host-owned-secret");
        assert_eq!(headers["x-provider"], "fixture");
        assert!(!headers.contains_key("x-remove"));
        assert!(attempt.successful_response_is_sse());
        assert!(!attempt.changes_request_body());
        assert!(!attempt.preserves_affinity_on_failure());
        assert!(!attempt.allows_automatic_retry());
        assert!(attempt.response_adapter(RequestProtocol::Sse).is_none());
        let PreparedUpstreamAttempt::Plugin(plugin_attempt) = &mut attempt else {
            panic!("plugin attempt");
        };
        plugin_attempt.descriptor.capabilities.changes_request_body = true;
        plugin_attempt
            .descriptor
            .capabilities
            .preserves_affinity_on_failure = true;
        plugin_attempt
            .descriptor
            .capabilities
            .allows_automatic_retry = true;
        plugin_attempt
            .descriptor
            .protocols
            .iter_mut()
            .find(|entry| entry.protocol == ConnectorProtocol::Sse)
            .unwrap()
            .response = ResponseMode::Sse;
        plugin_attempt.request_context = Some(json!({"session_id":"session"}));
        assert_eq!(
            plugin_attempt.metadata(RequestProtocol::Sse),
            json!({"operation":"responses","protocol":"sse","request_context":{"session_id":"session"}})
        );
        assert!(attempt.changes_request_body());
        assert!(attempt.preserves_affinity_on_failure());
        assert!(attempt.allows_automatic_retry());
        assert_eq!(
            attempt.response_adapter(RequestProtocol::Sse).unwrap().mode,
            ResponseMode::Sse
        );
        assert!(registry.can_attempt_responses_websocket(&channel, &plugins));
        let image_attempt = registry
            .prepare(
                &channel,
                ApiOperation::ImagesEdit,
                Uuid::new_v4(),
                false,
                &HeaderMap::new(),
                None,
                &plugins,
            )
            .unwrap();
        let PreparedUpstreamAttempt::Plugin(image_plugin) = &image_attempt else {
            panic!("plugin attempt");
        };
        image_plugin
            .image_content_type
            .set(HeaderValue::from_static(
                "multipart/form-data; boundary=retained",
            ))
            .unwrap();
        image_attempt
            .inject_headers(&mut headers, &channel, RequestProtocol::NonStream)
            .unwrap();
        assert_eq!(
            headers[axum::http::header::CONTENT_TYPE],
            "multipart/form-data; boundary=retained"
        );
        assert!(
            registry
                .prepare(
                    &channel,
                    ApiOperation::ImagesGeneration,
                    Uuid::new_v4(),
                    false,
                    &HeaderMap::new(),
                    None,
                    &plugins
                )
                .is_err()
        );
        assert!(matches!(
            fixture(true),
            Err(ai_gateway_connector_host::PluginError::Manifest)
        ));
    }

    #[test]
    fn standard_connector_preserves_path_and_injects_configured_auth() {
        let channel = CompiledChannel::from_capability(
            Uuid::new_v4(),
            Uuid::new_v4(),
            crate::domain::ChannelIdentity::for_test(crate::domain::ApiOperation::ChatCompletions),
            crate::domain::ConnectorKind::OpenAiCompatible,
            crate::domain::RequestCompression::Default,
            Url::parse("https://example.test/base").unwrap(),
            rust_decimal::Decimal::ONE,
            UpstreamAuth::Header {
                name: HeaderName::from_static("x-api-key"),
                value: Arc::from("upstream-secret"),
            },
            HashSet::new(),
            false,
            false,
            None,
            crate::domain::CompiledChannelUpstreamPolicy::transparent(
                ApiFormat::OpenAiChatCompletions,
            ),
        );
        let attempt = PreparedUpstreamAttempt::OpenAiCompatible;
        let target = attempt
            .upstream_url(
                &channel,
                &"/v1/chat/completions?trace=1".parse::<Uri>().unwrap(),
            )
            .unwrap();
        assert_eq!(
            target.as_str(),
            "https://example.test/base/v1/chat/completions?trace=1"
        );

        let mut headers = HeaderMap::new();
        attempt
            .inject_headers(&mut headers, &channel, RequestProtocol::NonStream)
            .unwrap();
        assert_eq!(headers.get("x-api-key").unwrap(), "upstream-secret");
        assert!(attempt.allows_automatic_retry());
        assert!(
            UpstreamConnectorRegistry::default()
                .can_attempt_responses_websocket(&channel, &ConnectorPlugins::default())
        );
    }

    #[test]
    fn websocket_preflight_excludes_a_missing_codex_connector() {
        let channel = CompiledChannel::from_capability(
            Uuid::new_v4(),
            Uuid::new_v4(),
            crate::domain::ChannelIdentity::for_test(
                crate::domain::ApiOperation::ResponsesWebSocket,
            ),
            ConnectorKind::CodexOauth,
            RequestCompression::Default,
            Url::parse("https://example.test/backend-api/codex").unwrap(),
            Decimal::ONE,
            UpstreamAuth::None,
            HashSet::new(),
            false,
            false,
            None,
            CompiledChannelUpstreamPolicy::transparent(ApiFormat::OpenAiResponses),
        );

        assert!(
            !UpstreamConnectorRegistry::default()
                .can_attempt_responses_websocket(&channel, &ConnectorPlugins::default())
        );
    }
}
