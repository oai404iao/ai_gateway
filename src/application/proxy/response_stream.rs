use std::{collections::VecDeque, error::Error, io, pin::Pin, time::Duration};

use ai_gateway_connector_sdk::{MAX_RESPONSE_JSON_BYTES, ResponseMode};
use axum::{
    body::{Body, Bytes},
    http::{
        HeaderMap, HeaderName, HeaderValue, Response, StatusCode,
        header::{ACCEPT_RANGES, CONTENT_ENCODING, CONTENT_LENGTH, CONTENT_TYPE},
    },
    response::Response as AxumResponse,
};
use futures_util::{Stream, StreamExt, stream};
use tokio::time::timeout;

use super::{
    CompletionGuard, ProxyError, RequestOutcome,
    error::{format_error_chain, proxy_error_with_source},
    request_parsing::forward_response_headers,
};
use crate::{
    application::{
        response_adapter::{ResponseAdapterConfig, SseResponseAdapter},
        usage::SseTerminalOutcome,
    },
    domain::ApiFormat,
    transforms::{
        SseEventPatchPlan, SseTransformer, apply_response_header_plan,
        strip_responses_json_usage_attribution, strip_responses_sse_frame_usage_attribution,
        transform_sse_frame,
    },
    upstream::{DecodedBodyError, ResponseContentCodings, decode_response_body},
};

pub(super) async fn response_from_upstream(
    upstream_response: reqwest::Response,
    stream_idle_timeout: Duration,
    mut completion: CompletionGuard,
    connector_success_response_is_sse: bool,
    response_headers: &crate::transforms::HeaderPlan,
    sse_event_patches: SseEventPatchPlan,
    response_adapter: Option<ResponseAdapterConfig>,
) -> Result<AxumResponse, ProxyError> {
    let upstream_status = upstream_response.status();
    let status = StatusCode::from_u16(upstream_status.as_u16())
        .expect("reqwest status code is valid for an Axum response");
    completion.set_upstream_status(upstream_status.as_u16());
    // Framing is a property of the upstream response, not of configured
    // presentation headers. Response plans are also forbidden from touching
    // these headers, but classify first to keep that invariant explicit.
    let original_upstream_headers = upstream_response.headers();
    let content_codings = match ResponseContentCodings::parse(original_upstream_headers) {
        Ok(codings) => codings,
        Err(_) => {
            let error = ProxyError::unsupported_upstream_content_encoding();
            completion.set_client_visible_status(StatusCode::BAD_GATEWAY.as_u16());
            completion.finish_with_proxy_error(
                RequestOutcome::UpstreamContentEncodingUnsupported,
                &error,
            );
            return Err(error);
        }
    };
    let response_is_sse = is_sse_response(original_upstream_headers)
        || (connector_success_response_is_sse && upstream_status.is_success());
    let response_adapter = response_adapter.filter(|_| upstream_status.is_success());
    if response_adapter.as_ref().is_some_and(|adapter| {
        response_is_sse != (adapter.mode == ResponseMode::Sse)
            || (adapter.mode == ResponseMode::Json
                && !original_upstream_headers
                    .get(CONTENT_TYPE)
                    .and_then(|value| value.to_str().ok())
                    .is_some_and(|value| {
                        value.split(';').next().is_some_and(|mime| {
                            mime.trim().eq_ignore_ascii_case("application/json")
                        })
                    }))
    }) {
        let error = ProxyError::response_transform_failed();
        completion.set_client_visible_status(StatusCode::BAD_GATEWAY.as_u16());
        completion.finish_with_proxy_error(RequestOutcome::ResponseTransformFailed, &error);
        return Err(error);
    }
    let strip_responses_attribution =
        completion.is_openai_responses() && upstream_status.is_success();
    let strip_responses_sse = strip_responses_attribution && response_is_sse;
    let transform_sse = sse_event_patches.has_operations() && response_is_sse;
    let capture_error_body = !response_is_sse
        && !upstream_status.is_success()
        && response_error_body_is_textual(original_upstream_headers);
    completion.configure_usage_collector(response_is_sse, capture_error_body);
    completion.capture_upstream_headers(
        original_upstream_headers,
        response_is_sse,
        upstream_status.is_success(),
    );
    let mut upstream_headers = original_upstream_headers.clone();
    if let Err(apply_error) = apply_response_header_plan(&mut upstream_headers, response_headers) {
        let error = ProxyError::response_transform_failed();
        completion.set_client_visible_status(StatusCode::BAD_GATEWAY.as_u16());
        completion.finish_with_error_details(
            RequestOutcome::ResponseTransformFailed,
            proxy_error_with_source(&error, &apply_error),
        );
        return Err(error);
    }
    if connector_success_response_is_sse && upstream_status.is_success() {
        upstream_headers.insert(CONTENT_TYPE, HeaderValue::from_static("text/event-stream"));
    }
    upstream_headers.remove(CONTENT_ENCODING);
    if content_codings.is_encoded() {
        remove_decoded_entity_headers(&mut upstream_headers);
    }
    let mut headers = forward_response_headers(&upstream_headers);
    if transform_sse || strip_responses_sse || response_adapter.is_some() {
        remove_transformed_entity_headers(&mut headers);
    }
    let expected_body_bytes = (!transform_sse
        && !strip_responses_sse
        && response_adapter.is_none()
        && !content_codings.is_encoded())
    .then(|| upstream_response.content_length())
    .flatten();
    if response_has_no_body(status) || expected_body_bytes == Some(0) {
        completion.finish_transport(upstream_status.is_success());
        let mut response = Response::new(Body::empty());
        *response.status_mut() = status;
        *response.headers_mut() = headers;
        return Ok(response);
    }
    if let Some(adapter) = response_adapter
        .as_ref()
        .filter(|adapter| adapter.mode == ResponseMode::Json)
    {
        let mut upstream = Box::pin(decode_response_body(upstream_response, &content_codings));
        let mut body = Vec::new();
        loop {
            let next = match timeout(stream_idle_timeout, upstream.next()).await {
                Ok(next) => next,
                Err(_) => {
                    let error = ProxyError::response_transform_failed();
                    completion.set_client_visible_status(StatusCode::BAD_GATEWAY.as_u16());
                    completion
                        .finish_with_proxy_error(RequestOutcome::ResponseTransformFailed, &error);
                    return Err(error);
                }
            };
            match next {
                Some(Ok(bytes)) => {
                    completion.observe_diagnostic_body_chunk(&bytes);
                    completion.observe_upstream_error_body(&bytes);
                    completion.observe_usage(&bytes);
                    if body.len().saturating_add(bytes.len()) > MAX_RESPONSE_JSON_BYTES {
                        let error = ProxyError::response_transform_failed();
                        completion.set_client_visible_status(StatusCode::BAD_GATEWAY.as_u16());
                        completion.finish_with_proxy_error(
                            RequestOutcome::ResponseTransformFailed,
                            &error,
                        );
                        return Err(error);
                    }
                    body.extend_from_slice(&bytes);
                }
                Some(Err(_)) => {
                    let error = ProxyError::response_transform_failed();
                    completion.set_client_visible_status(StatusCode::BAD_GATEWAY.as_u16());
                    completion
                        .finish_with_proxy_error(RequestOutcome::ResponseTransformFailed, &error);
                    return Err(error);
                }
                None => break,
            }
        }
        let adapted = match adapter.adapt_json(status.as_u16(), &body) {
            Ok(body) => body,
            Err(_) => {
                let error = ProxyError::response_transform_failed();
                completion.set_client_visible_status(StatusCode::BAD_GATEWAY.as_u16());
                completion.finish_with_proxy_error(RequestOutcome::ResponseTransformFailed, &error);
                return Err(error);
            }
        };
        let adapted = if strip_responses_attribution {
            strip_responses_json_usage_attribution(adapted).0
        } else {
            adapted
        };
        completion.record_first_byte();
        completion.finish_transport(upstream_status.is_success());
        let mut response = Response::new(Body::from(adapted));
        *response.status_mut() = status;
        *response.headers_mut() = headers;
        return Ok(response);
    }
    if strip_responses_attribution
        && !response_is_sse
        && response_adapter.is_none()
        && is_json_response(original_upstream_headers)
        && expected_body_bytes.is_none_or(|len| len <= MAX_RESPONSE_JSON_BYTES as u64)
    {
        let mut upstream = Box::pin(decode_response_body(upstream_response, &content_codings));
        let mut body = Vec::new();
        let mut overflowed = None;
        loop {
            let next = match timeout(stream_idle_timeout, upstream.next()).await {
                Ok(next) => next,
                Err(_) => {
                    let error = ProxyError::response_header_timeout();
                    completion.set_client_visible_status(StatusCode::GATEWAY_TIMEOUT.as_u16());
                    completion.finish_with_message(
                        RequestOutcome::StreamIdleTimeout,
                        Some("stream_idle_timeout"),
                        "The upstream response stream was idle for too long.",
                    );
                    return Err(error);
                }
            };
            match next {
                Some(Ok(bytes)) => {
                    if !bytes.is_empty() {
                        completion.record_first_byte();
                    }
                    if body.len().saturating_add(bytes.len()) > MAX_RESPONSE_JSON_BYTES {
                        overflowed = Some(bytes);
                        break;
                    }
                    body.extend_from_slice(&bytes);
                }
                Some(Err(error)) => {
                    let proxy_error = ProxyError::upstream_unavailable();
                    completion.set_client_visible_status(StatusCode::BAD_GATEWAY.as_u16());
                    completion.finish_with_message(
                        RequestOutcome::UpstreamBodyError,
                        Some("upstream_body_error"),
                        &format_error_chain(error.as_ref()),
                    );
                    return Err(proxy_error);
                }
                None => break,
            }
        }
        if let Some(overflow_chunk) = overflowed {
            let prefix = stream::iter([Ok(Bytes::from(body)), Ok(overflow_chunk)]);
            let stream = timed_upstream_stream(
                prefix.chain(upstream),
                stream_idle_timeout,
                completion,
                upstream_status.is_success(),
                expected_body_bytes,
                None,
                None,
                sse_event_patches,
                false,
            );
            let mut response = Response::new(Body::from_stream(stream));
            *response.status_mut() = status;
            *response.headers_mut() = headers;
            return Ok(response);
        }
        let raw = Bytes::from(body);
        if !raw.is_empty() {
            completion.observe_diagnostic_body_chunk(&raw);
            completion.observe_upstream_error_body(&raw);
            completion.observe_usage(&raw);
        }
        let (stripped_body, stripped) = strip_responses_json_usage_attribution(raw);
        if stripped {
            remove_transformed_entity_headers(&mut headers);
        }
        completion.finish_transport(upstream_status.is_success());
        let mut response = Response::new(Body::from(stripped_body));
        *response.status_mut() = status;
        *response.headers_mut() = headers;
        return Ok(response);
    }
    let adapter_format = response_adapter
        .as_ref()
        .map(|adapter| adapter.operation.api_format());
    let adapter = response_adapter.map(|adapter| {
        SseResponseAdapter::new(
            adapter,
            status.as_u16(),
            adapter_format.expect("adapter format"),
        )
    });
    let sse_format = match &sse_event_patches {
        SseEventPatchPlan::OpenAiChatCompletions { .. } => ApiFormat::OpenAiChatCompletions,
        SseEventPatchPlan::OpenAiResponses { .. } => ApiFormat::OpenAiResponses,
        SseEventPatchPlan::OpenAiImages => ApiFormat::OpenAiImages,
    };
    let framer = if adapter.is_some() {
        Some(SseTransformer::new(SseEventPatchPlan::empty(
            adapter_format.expect("adapter format"),
        )))
    } else if transform_sse {
        Some(SseTransformer::new(SseEventPatchPlan::empty(sse_format)))
    } else if strip_responses_sse {
        Some(SseTransformer::new_passthrough_oversized(
            SseEventPatchPlan::empty(ApiFormat::OpenAiResponses),
        ))
    } else {
        None
    };
    let stream = timed_upstream_stream(
        decode_response_body(upstream_response, &content_codings),
        stream_idle_timeout,
        completion,
        upstream_status.is_success(),
        expected_body_bytes,
        framer,
        adapter,
        sse_event_patches,
        strip_responses_sse,
    );
    let mut response = Response::new(Body::from_stream(stream));
    *response.status_mut() = status;
    *response.headers_mut() = headers;
    Ok(response)
}

fn is_sse_response(headers: &HeaderMap) -> bool {
    headers
        .get("content-type")
        .and_then(|value| value.to_str().ok())
        .and_then(|value| value.split(';').next())
        .is_some_and(|media_type| media_type.trim().eq_ignore_ascii_case("text/event-stream"))
}

fn is_json_response(headers: &HeaderMap) -> bool {
    headers
        .get(CONTENT_TYPE)
        .and_then(|value| value.to_str().ok())
        .and_then(|value| value.split(';').next())
        .map(str::trim)
        .is_some_and(|media_type| {
            media_type.eq_ignore_ascii_case("application/json")
                || (media_type.len() > 5
                    && media_type[media_type.len() - 5..].eq_ignore_ascii_case("+json"))
        })
}

pub(super) fn response_error_body_is_textual(headers: &HeaderMap) -> bool {
    let Some(media_type) = headers
        .get(CONTENT_TYPE)
        .and_then(|value| value.to_str().ok())
        .and_then(|value| value.split(';').next())
        .map(str::trim)
        .filter(|value| !value.is_empty())
    else {
        return true;
    };
    let media_type = media_type.to_ascii_lowercase();
    !media_type.starts_with("image/")
        && !media_type.starts_with("audio/")
        && !media_type.starts_with("video/")
        && !media_type.starts_with("font/")
        && !media_type.starts_with("multipart/")
        && !matches!(
            media_type.as_str(),
            "application/octet-stream" | "application/pdf" | "application/zip" | "application/gzip"
        )
}

fn remove_decoded_entity_headers(headers: &mut HeaderMap) {
    for name in [
        CONTENT_ENCODING,
        CONTENT_LENGTH,
        ACCEPT_RANGES,
        HeaderName::from_static("etag"),
        HeaderName::from_static("content-md5"),
        HeaderName::from_static("digest"),
        HeaderName::from_static("content-digest"),
        HeaderName::from_static("repr-digest"),
    ] {
        headers.remove(name);
    }
}

fn remove_transformed_entity_headers(headers: &mut HeaderMap) {
    for name in [
        CONTENT_LENGTH,
        HeaderName::from_static("etag"),
        HeaderName::from_static("last-modified"),
        HeaderName::from_static("content-md5"),
        HeaderName::from_static("digest"),
        HeaderName::from_static("content-digest"),
        HeaderName::from_static("repr-digest"),
    ] {
        headers.remove(name);
    }
}

pub(super) fn response_has_no_body(status: StatusCode) -> bool {
    status.is_informational()
        || status == StatusCode::NO_CONTENT
        || status == StatusCode::NOT_MODIFIED
}

pub(super) type UpstreamByteStream =
    Pin<Box<dyn Stream<Item = Result<Bytes, DecodedBodyError>> + Send>>;
pub(super) type BodyStreamError = DecodedBodyError;

struct StreamState {
    upstream: Option<UpstreamByteStream>,
    idle_timeout: Duration,
    completion: CompletionGuard,
    upstream_succeeded: bool,
    remaining_bytes: Option<u64>,
    sse_transformer: Option<SseTransformer>,
    response_adapter: Option<SseResponseAdapter>,
    sse_patches: SseEventPatchPlan,
    strip_responses_attribution: bool,
    adapted_frames: VecDeque<Bytes>,
    adapted_terminal: Option<SseTerminalOutcome>,
    yield_after_sse_frame: bool,
}

#[allow(clippy::too_many_arguments)]
pub(super) fn timed_upstream_stream(
    upstream: impl Stream<Item = Result<Bytes, DecodedBodyError>> + Send + 'static,
    idle_timeout: Duration,
    completion: CompletionGuard,
    upstream_succeeded: bool,
    remaining_bytes: Option<u64>,
    sse_transformer: Option<SseTransformer>,
    response_adapter: Option<SseResponseAdapter>,
    sse_patches: SseEventPatchPlan,
    strip_responses_attribution: bool,
) -> impl Stream<Item = Result<Bytes, BodyStreamError>> + Send {
    stream::unfold(
        StreamState {
            upstream: Some(Box::pin(upstream)),
            idle_timeout,
            completion,
            upstream_succeeded,
            remaining_bytes,
            sse_transformer,
            response_adapter,
            sse_patches,
            strip_responses_attribution,
            adapted_frames: VecDeque::new(),
            adapted_terminal: None,
            yield_after_sse_frame: false,
        },
        |mut state| async move {
            if state.yield_after_sse_frame {
                state.yield_after_sse_frame = false;
                tokio::task::yield_now().await;
            }
            loop {
                if let Some(frame) = state.adapted_frames.pop_front() {
                    state.completion.record_first_byte();
                    if state.adapted_frames.is_empty()
                        && let Some(terminal) = state.adapted_terminal.take()
                    {
                        state.completion.finish(sse_terminal_request_outcome(
                            terminal,
                            state.upstream_succeeded,
                        ));
                    }
                    state.yield_after_sse_frame = true;
                    return Some((Ok(frame), state));
                }
                if let Some(transformer) = &mut state.sse_transformer {
                    match transformer.next_frame() {
                        Ok(Some(frame)) => {
                            if state.response_adapter.is_some() {
                                if adapt_stream_frame(&mut state, &frame).is_err() {
                                    return Some((Err(fail_response_adapter(&mut state)), state));
                                }
                                continue;
                            }
                            let raw_len = frame.len() as u64;
                            let terminal = if !frame.is_empty() {
                                state.completion.observe_upstream_error_body(&frame);
                                state.completion.observe_usage(&frame)
                            } else {
                                None
                            };
                            let frame = match transform_sse_frame(frame, &state.sse_patches) {
                                Ok(frame) => frame,
                                Err(source) => {
                                    state.upstream.take();
                                    state.sse_transformer = None;
                                    state.response_adapter = None;
                                    let error = ProxyError::response_transform_failed();
                                    state.completion.finish_with_error_details(
                                        RequestOutcome::ResponseTransformFailed,
                                        proxy_error_with_source(&error, &source),
                                    );
                                    let error: BodyStreamError =
                                        Box::new(ResponseTransformBodyError);
                                    return Some((Err(error), state));
                                }
                            };
                            if raw_len > 0 {
                                state.completion.record_first_byte();
                                if let Some(terminal) = terminal {
                                    state.completion.finish(sse_terminal_request_outcome(
                                        terminal,
                                        state.upstream_succeeded,
                                    ));
                                }
                            }
                            if let Some(remaining) = &mut state.remaining_bytes {
                                *remaining = remaining.saturating_sub(raw_len);
                                if *remaining == 0 {
                                    state.completion.finish_transport(state.upstream_succeeded);
                                }
                            }
                            let frame = if state.strip_responses_attribution {
                                strip_responses_sse_frame_usage_attribution(frame)
                            } else {
                                frame
                            };
                            state.yield_after_sse_frame = true;
                            return Some((Ok(frame), state));
                        }
                        Ok(None) => {}
                        Err(source) => {
                            state.upstream.take();
                            state.sse_transformer = None;
                            state.response_adapter = None;
                            let error = ProxyError::response_transform_failed();
                            state.completion.finish_with_error_details(
                                RequestOutcome::ResponseTransformFailed,
                                proxy_error_with_source(&error, &source),
                            );
                            let error: BodyStreamError = Box::new(ResponseTransformBodyError);
                            return Some((Err(error), state));
                        }
                    }
                }
                let next = match state.upstream.as_mut() {
                    Some(upstream) => timeout(state.idle_timeout, upstream.next()).await,
                    None => {
                        return finish_stream(&mut state).map(|error| (Err(error), state));
                    }
                };

                match next {
                    Ok(Some(Ok(bytes))) => {
                        state.completion.observe_diagnostic_body_chunk(&bytes);
                        if let Some(transformer) = &mut state.sse_transformer {
                            transformer.push(bytes);
                            continue;
                        }
                        record_stream_bytes(&mut state, &bytes);
                        return Some((Ok(bytes), state));
                    }
                    Ok(Some(Err(error))) => {
                        state.upstream.take();
                        state.response_adapter = None;
                        state.completion.finish_with_message(
                            RequestOutcome::UpstreamBodyError,
                            Some("upstream_body_error"),
                            &format_error_chain(error.as_ref()),
                        );
                        return Some((Err(error), state));
                    }
                    Ok(None) => {
                        state.upstream.take();
                        if let Some(transformer) = &mut state.sse_transformer
                            && let Some(residual) = transformer.finish()
                        {
                            if state.response_adapter.is_some() {
                                if adapt_stream_frame(&mut state, &residual).is_err() {
                                    return Some((Err(fail_response_adapter(&mut state)), state));
                                }
                                continue;
                            }
                            record_stream_bytes(&mut state, &residual);
                            state.completion.finish_transport(state.upstream_succeeded);
                            let residual = if state.strip_responses_attribution {
                                strip_responses_sse_frame_usage_attribution(residual)
                            } else {
                                residual
                            };
                            return Some((Ok(residual), state));
                        }
                        return finish_stream(&mut state).map(|error| (Err(error), state));
                    }
                    Err(_) => {
                        state.upstream.take();
                        state.response_adapter = None;
                        state.completion.finish_with_message(
                            RequestOutcome::StreamIdleTimeout,
                            Some("stream_idle_timeout"),
                            "The upstream response stream was idle for too long.",
                        );
                        let error: BodyStreamError = Box::new(io::Error::new(
                            io::ErrorKind::TimedOut,
                            "upstream response stream was idle for too long",
                        ));
                        return Some((Err(error), state));
                    }
                }
            }
        },
    )
    .fuse()
}

fn finish_stream(state: &mut StreamState) -> Option<BodyStreamError> {
    if let Some(adapter) = &mut state.response_adapter
        && adapter.finish().is_err()
    {
        state.completion.finalize_usage();
        if state.completion.missing_terminal() {
            state.completion.finish_transport(state.upstream_succeeded);
        }
        return Some(fail_response_adapter(state));
    }
    state.completion.finish_transport(state.upstream_succeeded);
    None
}

fn adapt_stream_frame(
    state: &mut StreamState,
    frame: &Bytes,
) -> Result<(), crate::application::response_adapter::ResponseAdaptationError> {
    state.completion.observe_upstream_error_body(frame);
    let terminal = state.completion.observe_usage(frame).or_else(|| {
        if state.upstream.is_none() {
            state.completion.finalize_usage()
        } else {
            None
        }
    });
    let adapter = state.response_adapter.as_mut().expect("response adapter");
    let frames = adapter.adapt_frame(frame)?;
    for frame in frames {
        let frame = transform_sse_frame(frame, &state.sse_patches)
            .map_err(|_| crate::application::response_adapter::ResponseAdaptationError)?;
        let frame = if state.strip_responses_attribution {
            strip_responses_sse_frame_usage_attribution(frame)
        } else {
            frame
        };
        state.adapted_frames.push_back(frame);
    }
    state.adapted_terminal = terminal;
    Ok(())
}

fn fail_response_adapter(state: &mut StreamState) -> BodyStreamError {
    state.upstream.take();
    state.sse_transformer = None;
    state.response_adapter = None;
    state.adapted_frames.clear();
    let error = ProxyError::response_transform_failed();
    state
        .completion
        .finish_with_proxy_error(RequestOutcome::ResponseTransformFailed, &error);
    Box::new(crate::application::response_adapter::ResponseAdaptationError)
}

fn record_stream_bytes(state: &mut StreamState, bytes: &Bytes) {
    if !bytes.is_empty() {
        state.completion.observe_upstream_error_body(bytes);
        state.completion.record_first_byte();
        if let Some(terminal) = state.completion.observe_usage(bytes) {
            state.completion.finish(sse_terminal_request_outcome(
                terminal,
                state.upstream_succeeded,
            ));
        }
    }
    if let Some(remaining) = &mut state.remaining_bytes {
        *remaining = remaining.saturating_sub(bytes.len() as u64);
        if *remaining == 0 {
            state.completion.finish_transport(state.upstream_succeeded);
        }
    }
}

pub(super) const fn completed_transport_outcome(upstream_succeeded: bool) -> RequestOutcome {
    if upstream_succeeded {
        RequestOutcome::Succeeded
    } else {
        RequestOutcome::UpstreamHttpError
    }
}

pub(super) const fn sse_terminal_request_outcome(
    terminal: SseTerminalOutcome,
    upstream_succeeded: bool,
) -> RequestOutcome {
    match (terminal, upstream_succeeded) {
        (SseTerminalOutcome::Completed, true) => RequestOutcome::Succeeded,
        (SseTerminalOutcome::Failed | SseTerminalOutcome::Interrupted, true) => {
            RequestOutcome::UpstreamSseError
        }
        (_, false) => RequestOutcome::UpstreamHttpError,
    }
}

#[derive(Debug)]
struct ResponseTransformBodyError;

impl std::fmt::Display for ResponseTransformBodyError {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter.write_str("response_transform_failed")
    }
}

impl Error for ResponseTransformBodyError {}
