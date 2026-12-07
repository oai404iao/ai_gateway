use std::{collections::HashSet, io, sync::Arc};

use axum::{
    body::{Body, Bytes, to_bytes},
    http::{
        HeaderMap, HeaderName,
        header::{
            ACCEPT_ENCODING, AUTHORIZATION, CONNECTION, CONTENT_ENCODING, CONTENT_LENGTH, HOST,
            PROXY_AUTHORIZATION,
        },
    },
};
use futures_util::stream;
use rust_decimal::Decimal;
use serde::Deserialize;
use serde_json::Value;
use sha2::{Digest, Sha256};
use tokio::io::{AsyncReadExt, BufReader};
use tokio_util::io::StreamReader;

use super::ProxyError;
use crate::{
    application::{
        request_billing_multiplier_for_value,
        request_body::{ImageEditBodyError, ImageEditRequestBody, PreparedRequestBody},
    },
    domain::{
        ApiFormat, ApiOperation, CompiledAdvancedBilling, RequestProtocol,
        SessionAffinityKeySource, SessionAffinitySettings, normalize_service_tier,
    },
    request_policy::client_header_explicitly_ignored,
    routing::SessionAffinityMatch,
    transforms::parse_connection_header_names,
};

#[derive(Deserialize)]
struct RequestProbe {
    model: String,
    #[serde(default)]
    stream: bool,
    #[serde(default)]
    reasoning_effort: Value,
    #[serde(default)]
    reasoning: Value,
    #[serde(default)]
    service_tier: Value,
}

pub(super) const OPENAI_SERVICE_TIER_HEADER: &str = "openai-service-tier";

#[derive(Clone, Debug, Default, Eq, PartialEq)]
pub(super) enum RequestedServiceTier {
    #[default]
    Omitted,
    Value(String),
    Invalid,
}

pub(super) struct ParsedRequest {
    pub(super) model: String,
    pub(super) log_metadata: RequestLogMetadata,
    pub(super) request_protocol: RequestProtocol,
    pub(super) requested_service_tier: RequestedServiceTier,
}

#[derive(Clone, Debug, Default, Eq, PartialEq)]
pub(super) struct RequestLogMetadata {
    pub(super) reasoning_effort: Option<String>,
    pub(super) service_tier: Option<String>,
}

#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct UpstreamRequestFacts {
    pub(crate) service_tier: Option<String>,
    pub(crate) reasoning_effort: Option<String>,
    pub(crate) request_billing_multiplier: Decimal,
}

impl Default for UpstreamRequestFacts {
    fn default() -> Self {
        Self {
            service_tier: None,
            reasoning_effort: None,
            request_billing_multiplier: Decimal::ONE,
        }
    }
}

pub(crate) enum OutboundRequestBody<'a> {
    Json(&'a [u8]),
    ImageEdit(&'a ImageEditRequestBody),
}

pub(crate) const fn supports_service_tier(api_operation: ApiOperation) -> bool {
    matches!(
        api_operation,
        ApiOperation::ChatCompletions | ApiOperation::Responses | ApiOperation::ResponsesWebSocket
    )
}

pub(super) fn extract_requested_service_tier(
    body_service_tier: &Value,
    headers: &HeaderMap,
) -> RequestedServiceTier {
    match body_service_tier {
        Value::String(raw) => {
            let trimmed = raw.trim();
            if trimmed.is_empty() {
                RequestedServiceTier::Invalid
            } else {
                RequestedServiceTier::Value(trimmed.to_owned())
            }
        }
        Value::Null => match headers.get(OPENAI_SERVICE_TIER_HEADER) {
            None => RequestedServiceTier::Omitted,
            Some(header) => match header.to_str() {
                Ok(raw) if !raw.trim().is_empty() => {
                    RequestedServiceTier::Value(raw.trim().to_owned())
                }
                _ => RequestedServiceTier::Invalid,
            },
        },
        _ => RequestedServiceTier::Invalid,
    }
}

pub(super) fn validate_requested_service_tier(
    advanced_billing: &CompiledAdvancedBilling,
    model: &str,
    requested: &RequestedServiceTier,
) -> Result<Option<String>, ProxyError> {
    match requested {
        RequestedServiceTier::Omitted => advanced_billing
            .validate_service_tier(None)
            .map(Some)
            .map_err(|supported| {
                ProxyError::unsupported_service_tier(model, "default", &supported)
            }),
        RequestedServiceTier::Value(raw) => advanced_billing
            .validate_service_tier(Some(raw))
            .map(Some)
            .map_err(|supported| ProxyError::unsupported_service_tier(model, raw, &supported)),
        RequestedServiceTier::Invalid => Err(ProxyError::unsupported_service_tier(
            model,
            "<invalid>",
            &advanced_billing.supported_service_tier_ids(),
        )),
    }
}

pub(super) fn parse_request(
    api_operation: ApiOperation,
    body: &PreparedRequestBody,
    headers: &HeaderMap,
) -> Result<ParsedRequest, ProxyError> {
    if let Some(edit) = body.image_edit() {
        if edit.stream_requested() {
            return Err(ProxyError::image_edit_body(
                ImageEditBodyError::StreamingUnsupported,
            ));
        }
        return Ok(ParsedRequest {
            model: edit.model().to_owned(),
            log_metadata: RequestLogMetadata::default(),
            request_protocol: RequestProtocol::NonStream,
            requested_service_tier: RequestedServiceTier::Omitted,
        });
    }
    let body = body
        .json_bytes()
        .expect("non-edit requests use validated JSON bodies");
    let probe = serde_json::from_slice::<RequestProbe>(body).map_err(|_| {
        ProxyError::invalid_request("Request body must contain a string model.", "model")
    })?;
    if probe.model.trim().is_empty() {
        return Err(ProxyError::invalid_request(
            "Request body must contain a non-empty model.",
            "model",
        ));
    }
    if probe.model.chars().count() > 300 {
        return Err(ProxyError::invalid_request(
            "Request model exceeds the supported length.",
            "model",
        ));
    }
    if api_operation.is_images() && probe.stream {
        return Err(ProxyError::invalid_request_with_code(
            "Image API streaming is not supported yet.",
            "stream",
            "image_streaming_unsupported",
        ));
    }
    let requested_service_tier = if supports_service_tier(api_operation) {
        extract_requested_service_tier(&probe.service_tier, headers)
    } else {
        RequestedServiceTier::Omitted
    };
    Ok(ParsedRequest {
        model: probe.model,
        log_metadata: request_log_metadata(
            api_operation,
            &probe.reasoning_effort,
            &probe.reasoning,
            &requested_service_tier,
        ),
        request_protocol: RequestProtocol::from_http_streamed(probe.stream),
        requested_service_tier,
    })
}

pub(crate) fn inspect_upstream_request(
    api_operation: ApiOperation,
    body: OutboundRequestBody<'_>,
    headers: &HeaderMap,
    advanced_billing: &CompiledAdvancedBilling,
) -> UpstreamRequestFacts {
    match body {
        OutboundRequestBody::ImageEdit(edit) => UpstreamRequestFacts {
            service_tier: None,
            reasoning_effort: None,
            request_billing_multiplier: if advanced_billing.has_request_multipliers() {
                request_billing_multiplier_for_value(advanced_billing, &edit.request_value())
            } else {
                Decimal::ONE
            },
        },
        OutboundRequestBody::Json(bytes) => {
            let value = serde_json::from_slice::<Value>(bytes).unwrap_or(Value::Null);
            let service_tier = if supports_service_tier(api_operation) {
                let body_service_tier = value.get("service_tier").unwrap_or(&Value::Null);
                match extract_requested_service_tier(body_service_tier, headers) {
                    RequestedServiceTier::Omitted => Some("default".to_owned()),
                    RequestedServiceTier::Value(raw) => normalize_service_tier(&raw),
                    RequestedServiceTier::Invalid => None,
                }
            } else {
                None
            };
            let reasoning_effort = extract_reasoning_effort(
                api_operation.api_format(),
                value.get("reasoning_effort").unwrap_or(&Value::Null),
                value.get("reasoning").unwrap_or(&Value::Null),
            );
            let request_billing_multiplier = if advanced_billing.has_request_multipliers() {
                advanced_billing.request_multiplier(&value)
            } else {
                Decimal::ONE
            };
            UpstreamRequestFacts {
                service_tier,
                reasoning_effort,
                request_billing_multiplier,
            }
        }
    }
}

pub(super) fn request_log_metadata(
    api_operation: ApiOperation,
    reasoning_effort: &Value,
    reasoning: &Value,
    requested_service_tier: &RequestedServiceTier,
) -> RequestLogMetadata {
    let reasoning_effort =
        extract_reasoning_effort(api_operation.api_format(), reasoning_effort, reasoning);
    let service_tier = if supports_service_tier(api_operation) {
        match requested_service_tier {
            RequestedServiceTier::Omitted => Some("default".to_owned()),
            RequestedServiceTier::Value(raw) => normalize_service_tier(raw),
            RequestedServiceTier::Invalid => None,
        }
    } else {
        None
    };
    RequestLogMetadata {
        reasoning_effort,
        service_tier,
    }
}

fn extract_reasoning_effort(
    api_format: ApiFormat,
    reasoning_effort: &Value,
    reasoning: &Value,
) -> Option<String> {
    let top_level_effort = normalized_request_label(reasoning_effort);
    let nested_effort = reasoning.get("effort").and_then(normalized_request_label);
    match api_format {
        ApiFormat::OpenAiChatCompletions => top_level_effort.or(nested_effort),
        ApiFormat::OpenAiResponses => nested_effort.or(top_level_effort),
        ApiFormat::OpenAiImages => None,
    }
}

fn normalized_request_label(value: &Value) -> Option<String> {
    const MAX_LABEL_CHARS: usize = 32;

    let value = value.as_str()?.trim();
    (!value.is_empty()
        && value.chars().count() <= MAX_LABEL_CHARS
        && value
            .chars()
            .all(|character| character.is_ascii_alphanumeric() || matches!(character, '_' | '-')))
    .then(|| value.to_ascii_lowercase())
}

const MAX_SESSION_AFFINITY_VALUE_BYTES: usize = 8192;

pub(super) fn match_session_affinity(
    settings: &SessionAffinitySettings,
    api_format: ApiFormat,
    model: &str,
    headers: &HeaderMap,
    body: &[u8],
) -> Option<SessionAffinityMatch> {
    if !settings.enabled() {
        return None;
    }
    let mut parsed_json: Option<Option<Value>> = None;
    for rule in settings.rules() {
        if !rule.matches_request(api_format, model) {
            continue;
        }
        for source in rule.key_sources() {
            let value = match source {
                SessionAffinityKeySource::RequestHeader(name) => headers
                    .get(name)
                    .and_then(|value| value.to_str().ok())
                    .map(str::trim)
                    .filter(|value| !value.is_empty())
                    .map(str::to_owned),
                SessionAffinityKeySource::JsonPointer(pointer) => {
                    let parsed = parsed_json
                        .get_or_insert_with(|| serde_json::from_slice::<Value>(body).ok());
                    parsed
                        .as_ref()
                        .and_then(|value| value.pointer(pointer))
                        .and_then(session_affinity_scalar)
                }
            };
            let Some(value) = value.filter(|value| {
                !value.is_empty() && value.len() <= MAX_SESSION_AFFINITY_VALUE_BYTES
            }) else {
                continue;
            };
            if !rule.matches_value(&value) {
                continue;
            }
            let session_hash = Sha256::digest(value.as_bytes()).into();
            return Some(SessionAffinityMatch::new(
                Arc::from(rule.name()),
                rule.fingerprint(),
                session_hash,
                rule.ttl(),
            ));
        }
    }
    None
}

fn session_affinity_scalar(value: &Value) -> Option<String> {
    match value {
        Value::String(value) => {
            let value = value.trim();
            (!value.is_empty()).then(|| value.to_owned())
        }
        Value::Number(value) => Some(value.to_string()),
        Value::Bool(value) => Some(value.to_string()),
        Value::Null | Value::Array(_) | Value::Object(_) => None,
    }
}

/// Documents the deliberate no-row policy for requests that cannot be safely
/// represented by the append-only request_logs schema.
pub(super) fn trace_unlogged(reason: &'static str) {
    tracing::debug!(
        event = "proxy_request_unlogged",
        reason,
        "proxy request has no request log"
    );
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(super) enum JsonRequestBodyError {
    TooLarge,
    Unreadable,
    UnsupportedContentEncoding,
    InvalidContentEncoding,
}

impl JsonRequestBodyError {
    pub(super) const fn trace_reason(self) -> &'static str {
        match self {
            Self::TooLarge | Self::Unreadable => "unreadable_or_oversized_body",
            Self::UnsupportedContentEncoding | Self::InvalidContentEncoding => {
                "invalid_request_content_encoding"
            }
        }
    }

    pub(super) fn into_proxy_error(self) -> ProxyError {
        match self {
            Self::TooLarge => ProxyError::payload_too_large(),
            Self::Unreadable => {
                ProxyError::invalid_request("Request body could not be read.", "body")
            }
            Self::UnsupportedContentEncoding => ProxyError::request_content_encoding_unsupported(),
            Self::InvalidContentEncoding => ProxyError::request_content_encoding_invalid(),
        }
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum ClientRequestContentCoding {
    Identity,
    Zstd,
}

fn parse_client_request_content_coding(
    api_operation: ApiOperation,
    headers: &HeaderMap,
) -> Result<ClientRequestContentCoding, JsonRequestBodyError> {
    let mut tokens = Vec::new();
    for value in headers.get_all(CONTENT_ENCODING) {
        let value = value
            .to_str()
            .map_err(|_| JsonRequestBodyError::UnsupportedContentEncoding)?;
        for token in value.split(',') {
            let token = token.trim();
            if token.is_empty() {
                return Err(JsonRequestBodyError::UnsupportedContentEncoding);
            }
            tokens.push(token);
        }
    }
    match tokens.as_slice() {
        [] | ["identity"] => Ok(ClientRequestContentCoding::Identity),
        ["zstd"] if api_operation == ApiOperation::Responses => {
            Ok(ClientRequestContentCoding::Zstd)
        }
        _ => Err(JsonRequestBodyError::UnsupportedContentEncoding),
    }
}

pub(super) async fn read_json_request_body(
    api_operation: ApiOperation,
    headers: &HeaderMap,
    body: Body,
    max_bytes: usize,
) -> Result<(Bytes, bool), JsonRequestBodyError> {
    match parse_client_request_content_coding(api_operation, headers)? {
        ClientRequestContentCoding::Identity => read_bounded_json_body(body, max_bytes)
            .await
            .map(|body| (body, false)),
        ClientRequestContentCoding::Zstd => {
            let encoded = read_bounded_json_body(body, max_bytes).await?;
            let stream = stream::iter([Ok::<Bytes, io::Error>(encoded)]);
            let reader = StreamReader::new(stream);
            let mut decoder =
                async_compression::tokio::bufread::ZstdDecoder::new(BufReader::new(reader));
            decoder.multiple_members(true);
            let mut decoded = Vec::with_capacity(max_bytes.min(64 * 1024));
            let decoded_limit = u64::try_from(max_bytes.saturating_add(1)).unwrap_or(u64::MAX);
            let mut limited = decoder.take(decoded_limit);
            limited
                .read_to_end(&mut decoded)
                .await
                .map_err(|_| JsonRequestBodyError::InvalidContentEncoding)?;
            if decoded.len() > max_bytes {
                return Err(JsonRequestBodyError::TooLarge);
            }
            Ok((Bytes::from(decoded), true))
        }
    }
}

async fn read_bounded_json_body(
    body: Body,
    max_bytes: usize,
) -> Result<Bytes, JsonRequestBodyError> {
    to_bytes(body, max_bytes).await.map_err(|error| {
        if error.into_inner().is::<http_body_util::LengthLimitError>() {
            JsonRequestBodyError::TooLarge
        } else {
            JsonRequestBodyError::Unreadable
        }
    })
}

pub(super) fn parse_bearer_token(headers: &HeaderMap) -> Result<&str, ProxyError> {
    let value = headers
        .get(AUTHORIZATION)
        .ok_or_else(ProxyError::invalid_api_key)?
        .to_str()
        .map_err(|_| ProxyError::invalid_api_key())?;
    let (scheme, token) = value
        .split_once(' ')
        .ok_or_else(ProxyError::invalid_api_key)?;
    if !scheme.eq_ignore_ascii_case("bearer")
        || token.is_empty()
        || token.chars().any(char::is_whitespace)
    {
        return Err(ProxyError::invalid_api_key());
    }
    Ok(token)
}

pub(super) fn forward_request_headers(headers: &HeaderMap) -> HeaderMap {
    forward_headers(headers, true)
}

pub(super) fn forward_response_headers(headers: &HeaderMap) -> HeaderMap {
    forward_headers(headers, false)
}

fn forward_headers(headers: &HeaderMap, request: bool) -> HeaderMap {
    let connection_names = connection_header_names(headers);
    let mut forwarded = HeaderMap::new();
    for (name, value) in headers {
        if is_hop_by_hop(name, &connection_names)
            || (request
                && (matches!(
                    *name,
                    HOST | CONTENT_LENGTH | AUTHORIZATION | PROXY_AUTHORIZATION | ACCEPT_ENCODING
                ) || client_header_explicitly_ignored(name)))
        {
            continue;
        }
        forwarded.append(name.clone(), value.clone());
    }
    forwarded
}

fn connection_header_names(headers: &HeaderMap) -> HashSet<HeaderName> {
    headers
        .get_all(CONNECTION)
        .iter()
        .flat_map(parse_connection_header_names)
        .collect()
}

fn is_hop_by_hop(name: &HeaderName, connection_names: &HashSet<HeaderName>) -> bool {
    connection_names.contains(name) || crate::request_policy::header_is_hop_by_hop(name.as_str())
}
