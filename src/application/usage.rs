//! Binds an observation session to one upstream attempt and plugin generation.
use crate::domain::{ApiFormat, ApiOperation};
use ai_gateway_connector_host::{NativeObserver, Plugin};
pub(crate) use ai_gateway_connector_sdk::{
    CanonicalUsage as ResponseUsage, ResponseErrorDetails, TerminalOutcome as SseTerminalOutcome,
};
use ai_gateway_connector_sdk::{
    GeneralObserver, Observation, ObservationInput, ObservationPlan, ObservationWire,
    ObserverStart, ResponseObserver, UsageFormat, WebSocketEvent,
};
use std::sync::Arc;

#[derive(Clone)]
pub(crate) struct ObservationConfig {
    operation: ApiOperation,
    source: Source,
    pub(crate) successful_response_is_sse: bool,
    pub(crate) websocket_limit_header: Option<String>,
}
#[derive(Clone)]
enum Source {
    General(UsageFormat),
    Native(Arc<Plugin>, String),
}

pub(crate) fn general_format(format: ApiFormat) -> UsageFormat {
    match format {
        ApiFormat::OpenAiChatCompletions => UsageFormat::OpenAiChatCompletions,
        ApiFormat::OpenAiResponses => UsageFormat::OpenAiResponses,
        ApiFormat::OpenAiImages => UsageFormat::OpenAiImages,
    }
}

impl ObservationConfig {
    pub(crate) fn for_operation(operation: ApiOperation) -> Self {
        Self {
            operation,
            source: Source::General(general_format(operation.api_format())),
            successful_response_is_sse: false,
            websocket_limit_header: (operation == ApiOperation::ResponsesWebSocket)
                .then(|| ai_gateway_connector_sdk::RESPONSES_MESSAGE_LIMIT_HEADER.into()),
        }
    }
    pub(crate) fn for_plugin(plugin: &Arc<Plugin>, operation: ApiOperation) -> Self {
        let descriptor = plugin
            .attempt_descriptor(operation.as_str())
            .expect("validated operation descriptor");
        let source = match &descriptor.observation {
            ObservationPlan::General { format } => Source::General(*format),
            ObservationPlan::Native { interface } => {
                Source::Native(Arc::clone(plugin), interface.clone())
            }
        };
        Self {
            operation,
            source,
            websocket_limit_header: descriptor.websocket_limit_header.clone(),
            successful_response_is_sse: descriptor.capabilities.successful_response_is_sse,
        }
    }
    pub(crate) fn inspect_control(&self, bytes: &[u8]) -> Option<WebSocketEvent> {
        let mut session = ResponseObservation::new(self.clone());
        session.websocket(bytes).ok().map(|(event, _)| event)
    }
}

enum Session {
    Pending,
    General(Box<GeneralObserver>),
    Native(NativeObserver, Box<Observation>),
    Fault,
}

pub(crate) struct ResponseObservation {
    config: ObservationConfig,
    session: Session,
    wire: ObservationWire,
    status: u16,
    diagnostics: bool,
    textual_error: bool,
    ended: bool,
}

impl ResponseObservation {
    pub(crate) fn new(config: ObservationConfig) -> Self {
        Self {
            config,
            session: Session::Pending,
            wire: ObservationWire::Json,
            status: 200,
            diagnostics: false,
            textual_error: false,
            ended: false,
        }
    }
    pub(crate) fn configure_http(&mut self, status: u16, sse: bool, textual_error: bool) {
        self.status = status;
        self.wire = if sse {
            ObservationWire::Sse
        } else {
            ObservationWire::Json
        };
        self.textual_error = textual_error;
    }
    pub(crate) fn capture_diagnostics(&mut self) {
        self.diagnostics = true;
    }
    fn start(&self) -> Session {
        let mut start = ObserverStart {
            operation: self.config.operation.as_str().into(),
            interface: String::new(),
            wire: self.wire,
            status: self.status,
            capture_diagnostics: self.diagnostics,
        };
        match &self.config.source {
            Source::General(format) => {
                Session::General(Box::new(GeneralObserver::new(*format, start)))
            }
            Source::Native(plugin, interface) => {
                start.interface.clone_from(interface);
                match plugin.open_observer(&start) {
                    Ok(observer) => Session::Native(observer, Box::default()),
                    Err(_) => Session::Fault,
                }
            }
        }
    }
    fn push(&mut self, input: ObservationInput<'_>) {
        if matches!(self.session, Session::Pending) {
            self.session = self.start();
            if matches!(self.session, Session::Fault) {
                tracing::warn!(
                    event = "response_observation_failed",
                    operation = self.config.operation.as_str(),
                    "native observer could not start"
                );
            }
        }
        match &mut self.session {
            Session::General(observer) => {
                observer.push(input);
                return;
            }
            Session::Native(observer, facts) => match observer.push(input) {
                Ok(Some(mut update))
                    if (self.wire == ObservationWire::WebSocket) == update.websocket.is_some()
                        && (self.wire == ObservationWire::WebSocket
                            || update.terminal != Some(SseTerminalOutcome::Interrupted)) =>
                {
                    if !self.diagnostics {
                        update.raw_usage = None;
                        update.terminal_frame = None;
                    }
                    **facts = update;
                    return;
                }
                Ok(None) => {
                    if self.wire == ObservationWire::WebSocket {
                        facts.websocket = Some(WebSocketEvent {
                            parsed: true,
                            ..Default::default()
                        });
                    }
                    return;
                }
                _ => self.session = Session::Fault,
            },
            Session::Fault => return,
            Session::Pending => unreachable!(),
        }
        tracing::warn!(
            event = "response_observation_failed",
            operation = self.config.operation.as_str(),
            "native response observation failed"
        );
    }
    fn facts(&self) -> Option<&Observation> {
        match &self.session {
            Session::General(observer) => Some(observer.snapshot()),
            Session::Native(_, facts) => Some(facts),
            _ => None,
        }
    }
    pub(crate) fn observe(&mut self, bytes: &[u8]) {
        if !self.ended && self.sse_terminal_outcome().is_none() {
            self.push(ObservationInput::Bytes(bytes));
        }
    }
    pub(crate) fn finalize(&mut self) {
        if !self.ended && self.sse_terminal_outcome().is_none() {
            self.ended = true;
            self.push(ObservationInput::Eof);
        }
    }
    pub(crate) fn websocket(
        &mut self,
        bytes: &[u8],
    ) -> Result<(WebSocketEvent, Option<SseTerminalOutcome>), ()> {
        self.wire = ObservationWire::WebSocket;
        self.status = 101;
        self.push(ObservationInput::WebSocket(bytes));
        let facts = self.facts().ok_or(())?;
        let event = facts
            .websocket
            .as_ref()
            .filter(|e| {
                e.parsed
                    && e.validate()
                    && (facts.terminal.is_none()
                        || (!e.created && !e.metadata_only && e.control.is_none()))
            })
            .ok_or(())?;
        Ok((event.clone(), facts.terminal))
    }
    pub(crate) fn missing_terminal(&self) -> bool {
        self.facts().is_some_and(|f| f.missing_terminal)
            || (matches!(self.session, Session::Fault) && self.wire != ObservationWire::Json)
    }
    pub(crate) fn latest(&self) -> Option<ResponseUsage> {
        self.facts()?.usage
    }
    pub(crate) fn usage_clamped(&self) -> bool {
        self.facts().is_some_and(|f| f.usage_clamped)
    }
    pub(crate) fn oversized_sse_frame(&self) -> bool {
        self.facts().is_some_and(|f| f.oversized_sse_frame)
    }
    pub(crate) fn last_raw_usage(&self) -> Option<&serde_json::Value> {
        self.facts()?.raw_usage.as_ref()
    }
    pub(crate) fn take_terminal_frame(&mut self) -> Option<String> {
        match &mut self.session {
            Session::General(observer) => observer.take_terminal_frame(),
            Session::Native(_, facts) => facts.terminal_frame.take(),
            _ => None,
        }
    }
    pub(crate) fn observed_service_tier(&self) -> Option<&str> {
        self.facts()?.service_tier.as_deref()
    }
    pub(crate) fn observed_response_model(&self) -> Option<&str> {
        self.facts()?.model.as_deref()
    }
    pub(crate) fn sse_terminal_outcome(&self) -> Option<SseTerminalOutcome> {
        if self.wire == ObservationWire::Json && !self.ended {
            return None;
        }
        self.facts()?.terminal
    }
    pub(crate) fn error_details(&self) -> Option<ResponseErrorDetails> {
        if self.wire == ObservationWire::Json && self.status >= 300 && !self.textual_error {
            return None;
        }
        self.facts()?.error.clone()
    }
}
#[cfg(test)]
mod tests {
    use axum::body::Bytes;

    use super::*;
    use serde_json::Value;
    fn collector(format: ApiFormat, sse: bool) -> ResponseObservation {
        with_format(format, sse, general_format(format))
    }
    fn with_format(format: ApiFormat, sse: bool, upstream: UsageFormat) -> ResponseObservation {
        let operation = match format {
            ApiFormat::OpenAiResponses => ApiOperation::Responses,
            ApiFormat::OpenAiChatCompletions => ApiOperation::ChatCompletions,
            ApiFormat::OpenAiImages => ApiOperation::ImagesGeneration,
        };
        let mut observation = ResponseObservation::new(ObservationConfig {
            source: Source::General(upstream),
            ..ObservationConfig::for_operation(operation)
        });
        observation.configure_http(200, sse, false);
        observation
    }

    #[test]
    fn websocket_rejects_ambiguous_terminal_identity() {
        let mut obs = ResponseObservation::new(ObservationConfig::for_operation(
            ApiOperation::ResponsesWebSocket,
        ));
        assert!(
            obs.websocket(
                br#"{"type":"response.completed","response":{"id":"r"},"status":"completed"}"#
            )
            .is_err()
        );
    }

    #[test]
    fn anthropic_stop_is_required_across_chunks() {
        for stop in [false, true] {
            let mut obs = with_format(
                ApiFormat::OpenAiResponses,
                true,
                UsageFormat::AnthropicMessages,
            );
            obs.observe(b"data: {\"type\":\"message_start\"}\n\n");
            if stop {
                for byte in b"data: {\"type\":\"message_stop\"}\n\n" {
                    obs.observe(&[*byte]);
                }
            }
            obs.finalize();
            obs.finalize();
            assert_eq!(obs.missing_terminal(), !stop);
            assert_eq!(
                obs.sse_terminal_outcome(),
                stop.then_some(SseTerminalOutcome::Completed)
            );
        }
    }

    fn structured_error_detail(summary: &str) -> Value {
        let json = summary
            .split_once("\n\n")
            .map_or(summary, |(_, detail)| detail);
        serde_json::from_str(json)
            .expect("the complete error summary must retain structured detail")
    }

    #[test]
    fn raw_evidence_is_opt_in_and_does_not_change_metering() {
        let event = Bytes::from_static(br#"{"type":"response.completed","response":{"usage":{"input_tokens":7,"output_tokens":2}}}"#);
        for capture in [false, true] {
            for sse in [false, true] {
                let mut collector = collector(ApiFormat::OpenAiResponses, sse);
                if capture {
                    collector.capture_diagnostics();
                }
                if sse {
                    collector.observe(&Bytes::from_static(b"data: "));
                    collector.observe(&event);
                    collector.finalize();
                } else {
                    collector.websocket(&event).unwrap();
                }
                assert_eq!(collector.latest().unwrap().input_tokens, 7);
                assert_eq!(collector.last_raw_usage().is_some(), capture);
                assert_eq!(collector.take_terminal_frame().is_some(), capture);
                assert!(collector.take_terminal_frame().is_none());
            }
        }
    }

    #[test]
    fn extracts_chat_usage_from_split_nonstreaming_json_without_buffering_body() {
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, false);
        collector.observe(&Bytes::from_static(br#"{"id":"x","usage":{"prompt_"#));
        assert_eq!(collector.latest(), None);
        collector.observe(&Bytes::from_static(
            br#"tokens":10,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":1}}}"#,
        ));
        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 10,
                cached_input_tokens: 3,
                cache_write_tokens: 0,
                output_tokens: 4,
                reasoning_tokens: 1,
            })
        );
    }

    #[test]
    fn extracts_deepseek_nonstreaming_chat_usage_without_subtracting_reasoning() {
        let body = br#"{
            "id": "b6de8b7e-d52a-4e36-9032-7362d940c5fd",
            "object": "chat.completion",
            "created": 1785837502,
            "model": "deepseek-v4-flash",
            "choices": [{
                "index": 0,
                "message": {
                    "role": "assistant",
                    "content": "pong",
                    "reasoning_content": "The answer is pong."
                },
                "finish_reason": "stop"
            }],
            "usage": {
                "prompt_tokens": 11,
                "completion_tokens": 49,
                "total_tokens": 60,
                "prompt_tokens_details": {
                    "cached_tokens": 0
                },
                "completion_tokens_details": {
                    "reasoning_tokens": 46
                },
                "prompt_cache_hit_tokens": 0,
                "prompt_cache_miss_tokens": 11
            }
        }"#;
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, false);
        for chunk in body.chunks(73) {
            collector.observe(&Bytes::copy_from_slice(chunk));
        }

        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 11,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 49,
                reasoning_tokens: 46,
            })
        );
    }

    #[test]
    fn extracts_deepseek_streaming_chat_usage_from_the_finish_chunk() {
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, true);
        collector.observe(&Bytes::from_static(
            br#"data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":null,"reasoning_content":"The answer is pong."},"finish_reason":null}]}

data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"pong","reasoning_content":null},"finish_reason":null}]}

data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","reasoning_content":null},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":45,"total_tokens":56,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":42},"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":11}}

data: [DONE]

"#,
        ));

        assert_eq!(
            collector.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Completed)
        );
        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 11,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 45,
                reasoning_tokens: 42,
            })
        );
    }

    #[test]
    fn extracts_responses_usage_from_completed_sse_event() {
        let mut collector = collector(ApiFormat::OpenAiResponses, true);
        collector.observe(&Bytes::from_static(
            b"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp1\",\"usage\":{\"input_tokens\":100,\"input_tokens_details\":{\"cached_tokens\":40,\"cache_write_tokens\":60},\"output_tokens\":10,\"output_tokens_details\":{\"reasoning_tokens\":5},\"total_tokens\":110}}}\n\n",
        ));
        assert_eq!(
            collector.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Completed)
        );
        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 100,
                cached_input_tokens: 40,
                cache_write_tokens: 60,
                output_tokens: 10,
                reasoning_tokens: 5,
            })
        );
    }

    #[test]
    fn extracts_responses_usage_and_terminal_state_from_websocket_event() {
        let mut collector = collector(ApiFormat::OpenAiResponses, false);
        let terminal = collector.websocket(&Bytes::from_static(
            br#"{"type":"response.completed","response":{"usage":{"input_tokens":9,"output_tokens":2,"input_tokens_details":{"cached_tokens":1},"output_tokens_details":{"reasoning_tokens":1}}}}"#,
        )).unwrap().1;
        assert_eq!(terminal, Some(SseTerminalOutcome::Completed));
        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 9,
                cached_input_tokens: 1,
                cache_write_tokens: 0,
                output_tokens: 2,
                reasoning_tokens: 1,
            })
        );
    }

    #[test]
    fn extracts_images_usage_without_buffering_base64_output() {
        let mut collector = collector(ApiFormat::OpenAiImages, false);
        collector.observe(&Bytes::from_static(
            br#"{"created":1,"data":[{"b64_json":"aW1h"#,
        ));
        collector.observe(&Bytes::from_static(
            br#"Z2U="}],"usage":{"input_tokens":7,"output_tokens":11,"input_tokens_details":{"image_tokens":0,"text_tokens":7},"output_tokens_details":{"image_tokens":11,"text_tokens":0}}}"#,
        ));

        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 7,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 11,
                reasoning_tokens: 0,
            })
        );
    }

    #[test]
    fn extracts_responses_error_from_websocket_terminal_event() {
        let mut collector = collector(ApiFormat::OpenAiResponses, false);
        assert_eq!(
            collector.websocket(&Bytes::from_static(
                br#"{"type":"error","status":404,"error":{"code":"previous_response_not_found","message":"Previous response was not found. Retrying the full request."}}"#,
            )).unwrap().1,
            Some(SseTerminalOutcome::Failed)
        );
        collector.finalize();
        let error = collector.error_details().unwrap();
        assert_eq!(error.code.as_deref(), Some("previous_response_not_found"));
        let summary = error.summary.unwrap();
        let detail = structured_error_detail(&summary);
        assert_eq!(detail["status"].as_u64(), Some(404));
        assert_eq!(detail["error"]["code"], "previous_response_not_found");
        assert_eq!(
            detail["error"]["message"],
            "Previous response was not found. Retrying the full request."
        );
    }

    #[test]
    fn malformed_oversized_sse_frame_is_skipped_until_its_blank_line() {
        let oversized = Bytes::from(format!(
            "data: {{\"delta\":\"{}",
            "x".repeat(8 * 1024 * 1024)
        ));
        let terminal = br#"data: {"type":"response.completed","response":{"id":"r","usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}}"#;
        for ending in [b"\r\n".as_slice(), b"\r", b"\n"] {
            let mut collector = collector(ApiFormat::OpenAiResponses, true);
            collector.observe(&oversized);
            // This terminal-looking data belongs to the same oversized event.
            for byte in [ending, terminal, ending, ending].concat() {
                collector.observe(&Bytes::from(vec![byte]));
                assert_eq!(collector.sse_terminal_outcome(), None);
            }
            collector.observe(&Bytes::from([terminal, ending, ending].concat()));
            assert_eq!(
                collector.sse_terminal_outcome(),
                Some(SseTerminalOutcome::Completed)
            );
            assert_eq!(collector.latest().unwrap().input_tokens, 3);
        }
    }

    #[test]
    fn recognizes_done_sentinel_split_across_chunks() {
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, true);
        collector.observe(&Bytes::from_static(b"data: [DO"));
        assert_eq!(collector.sse_terminal_outcome(), None);
        collector.observe(&Bytes::from_static(b"NE]\n\n"));
        assert_eq!(
            collector.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Completed)
        );
    }

    #[test]
    fn recognizes_responses_error_event_split_across_chunks() {
        let mut collector = collector(ApiFormat::OpenAiResponses, true);
        collector.observe(&Bytes::from_static(b"event: err"));
        assert_eq!(collector.sse_terminal_outcome(), None);
        collector.observe(&Bytes::from_static(
            b"or\r\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"failed\",\"param\":null,\"sequence_number\":3}\r\n\r\n",
        ));
        assert_eq!(
            collector.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Failed)
        );
        collector.finalize();
        let error = collector.error_details().unwrap();
        assert_eq!(error.code.as_deref(), Some("server_error"));
        let summary = error.summary.unwrap();
        let detail = structured_error_detail(&summary);
        assert_eq!(detail["message"], "failed");
        assert_eq!(detail.get("param"), Some(&Value::Null));
        assert_eq!(detail["sequence_number"].as_u64(), Some(3));
    }

    #[test]
    fn recognizes_response_failed_and_its_terminal_usage() {
        let mut collector = collector(ApiFormat::OpenAiResponses, true);
        collector.observe(&Bytes::from_static(
            b"event: response.failed\rdata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"model_error\",\"message\":\"generation failed\"},\"usage\":{\"input_tokens\":7,\"output_tokens\":1,\"input_tokens_details\":{\"cached_tokens\":2}}}}\r\r",
        ));
        assert_eq!(
            collector.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Failed)
        );
        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 7,
                cached_input_tokens: 2,
                cache_write_tokens: 0,
                output_tokens: 1,
                reasoning_tokens: 0,
            })
        );
        collector.finalize();
        let error = collector.error_details().unwrap();
        assert_eq!(error.code.as_deref(), Some("model_error"));
        let summary = error.summary.unwrap();
        let detail = structured_error_detail(&summary);
        assert_eq!(detail["response"]["error"]["message"], "generation failed");
        assert_eq!(
            detail["response"]["usage"]["input_tokens"].as_u64(),
            Some(7)
        );
        assert_eq!(
            detail["response"]["usage"]["output_tokens"].as_u64(),
            Some(1)
        );
    }

    #[test]
    fn recognizes_chat_error_envelope_without_misclassifying_normal_chunks() {
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, true);
        collector.observe(&Bytes::from_static(
            b"data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"error\"}}]}\n\n",
        ));
        assert_eq!(collector.sse_terminal_outcome(), None);
        collector.observe(&Bytes::from_static(
            b"data: {\"error\":{\"message\":\"upstream failed\",\"type\":\"server_error\",\"code\":null}}\n\n",
        ));
        assert_eq!(
            collector.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Failed)
        );
        collector.finalize();
        let error = collector.error_details().unwrap();
        assert_eq!(error.code.as_deref(), Some("server_error"));
        let summary = error.summary.unwrap();
        let detail = structured_error_detail(&summary);
        assert_eq!(detail["error"]["message"], "upstream failed");
        assert_eq!(detail["error"]["type"], "server_error");
        assert_eq!(detail["error"].get("code"), Some(&Value::Null));
    }

    #[test]
    fn sanitizes_and_bounds_sse_error_fields() {
        let mut collector = collector(ApiFormat::OpenAiResponses, true);
        let message = format!("first\r\nsecond\0{}", "界".repeat(10_000));
        collector.observe(&Bytes::from(
            format!(
                "event: error\ndata: {}\n\n",
                serde_json::json!({
                    "type": "error",
                    "code": "provider\ncode",
                    "message": message,
                })
            )
            .into_bytes(),
        ));
        collector.finalize();
        let error = collector.error_details().unwrap();
        assert_eq!(error.code.as_deref(), Some("provider code"));
        assert!(
            error
                .summary
                .as_ref()
                .unwrap()
                .starts_with("first\nsecond ")
        );
        assert!(error.summary.as_ref().unwrap().ends_with('…'));
        assert!(error.summary.as_ref().unwrap().len() <= 16 * 1024);
    }

    #[test]
    fn captures_complete_nonstreaming_json_error_details() {
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, false);
        collector.configure_http(400, false, true);
        collector.observe(&Bytes::from_static(
            br#"{"error":{"message":"quota exhausted","type":"rate_limit_error","#,
        ));
        collector.observe(&Bytes::from_static(
            br#""param":"organization","code":"insufficient_quota"},"request_id":"req_123"}"#,
        ));

        collector.finalize();
        let error = collector.error_details().unwrap();
        assert_eq!(error.code.as_deref(), Some("insufficient_quota"));
        let summary = error.summary.unwrap();
        let (message, json) = summary.split_once("\n\n").unwrap();
        assert_eq!(message, "quota exhausted");
        let detail: Value = serde_json::from_str(json).unwrap();
        assert!(
            json.contains('\n'),
            "structured detail is rendered on multiple lines"
        );
        assert_eq!(detail["error"]["param"], "organization");
        assert_eq!(detail["request_id"], "req_123");
    }

    #[test]
    fn bounds_plain_text_error_bodies() {
        let mut collector = collector(ApiFormat::OpenAiResponses, false);
        collector.configure_http(400, false, true);
        collector.observe(&Bytes::from("failure ".repeat(4_096)));

        collector.finalize();
        let error = collector.error_details().unwrap();
        assert_eq!(error.code, None);
        let summary = error.summary.unwrap();
        assert!(summary.starts_with("failure failure"));
        assert!(summary.ends_with('…'));
        assert!(summary.len() <= 16 * 1024);
    }

    #[test]
    fn extracts_deepseek_chat_cache_hits_from_top_level_usage() {
        let value = serde_json::json!({
            "usage": {
                "prompt_tokens": 87,
                "completion_tokens": 4,
                "prompt_tokens_details": {
                    "cached_tokens": 0
                },
                "prompt_cache_hit_tokens": 43,
                "prompt_cache_miss_tokens": 44
            }
        });
        assert_eq!(
            ai_gateway_connector_sdk::parse_general_usage(
                UsageFormat::OpenAiChatCompletions,
                &value["usage"]
            ),
            Some(ResponseUsage {
                input_tokens: 87,
                cached_input_tokens: 43,
                cache_write_tokens: 0,
                output_tokens: 4,
                reasoning_tokens: 0,
            })
        );
    }

    #[test]
    fn finalizes_an_unterminated_terminal_sse_usage_frame() {
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, true);
        collector.observe(&Bytes::from_static(
            br#"data: {"object":"chat.completion.chunk","choices":[{"delta":{"content":null,"reasoning_content":"The answer is pong."},"finish_reason":null}]}

data: {"object":"chat.completion.chunk","choices":[{"delta":{"content":""},"finish_reason":"stop","index":0}],"usage":{"prompt_tokens":11,"completion_tokens":45,"total_tokens":56,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":42},"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":11}}"#,
        ));
        assert_eq!(collector.latest(), None);

        collector.finalize();

        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 11,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 45,
                reasoning_tokens: 42,
            })
        );
    }

    #[test]
    fn prefers_a_later_openai_usage_summary_over_finish_chunk_usage() {
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, true);
        collector.observe(&Bytes::from_static(
            br#"data: {"object":"chat.completion.chunk","choices":[{"delta":{"content":""},"finish_reason":"stop","index":0}],"usage":{"prompt_tokens":11,"completion_tokens":44,"total_tokens":55,"completion_tokens_details":{"reasoning_tokens":41}}}

data: {"object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":45,"total_tokens":56,"completion_tokens_details":{"reasoning_tokens":42}}}

"#,
        ));

        assert_eq!(
            collector.latest(),
            Some(ResponseUsage {
                input_tokens: 11,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 45,
                reasoning_tokens: 42,
            })
        );
    }

    #[test]
    fn rejects_reasoning_tokens_larger_than_total_output() {
        let value = serde_json::json!({
            "usage": {
                "input_tokens": 1,
                "output_tokens": 2,
                "output_tokens_details": {
                    "reasoning_tokens": 3
                }
            }
        });

        assert_eq!(
            ai_gateway_connector_sdk::parse_general_usage(
                UsageFormat::OpenAiResponses,
                &value["usage"]
            ),
            Some(ResponseUsage {
                input_tokens: 1,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 2,
                reasoning_tokens: 2,
            })
        );
    }

    #[test]
    fn top_level_null_usage_falls_back_to_response_and_message_usage() {
        let mut response_collector = collector(ApiFormat::OpenAiResponses, true);
        response_collector.observe(&Bytes::from_static(
            b"event: response.completed\ndata: {\"usage\":null,\"response\":{\"usage\":{\"input_tokens\":12,\"output_tokens\":4,\"input_tokens_details\":{\"cached_tokens\":null}}}}\n\n",
        ));
        assert_eq!(
            response_collector.latest(),
            Some(ResponseUsage {
                input_tokens: 12,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 4,
                reasoning_tokens: 0,
            })
        );
        assert!(!response_collector.usage_clamped());

        let mut message_collector = collector(ApiFormat::OpenAiResponses, true);
        message_collector.observe(&Bytes::from_static(
            b"data: {\"usage\":null,\"message\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":3,\"input_tokens_details\":{\"cached_tokens\":10}}}}\n\n",
        ));
        assert_eq!(
            message_collector.latest(),
            Some(ResponseUsage {
                input_tokens: 7,
                cached_input_tokens: 7,
                cache_write_tokens: 0,
                output_tokens: 3,
                reasoning_tokens: 0,
            })
        );
        assert!(message_collector.usage_clamped());
    }

    #[test]
    fn incomplete_and_cancelled_responses_are_failed_terminals_with_usage() {
        for kind in ["response.incomplete", "response.cancelled"] {
            for include_type in [false, true] {
                let mut value = serde_json::json!({
                    "response":{"status":"incomplete","usage":{"input_tokens":5,"output_tokens":2}}
                });
                if include_type {
                    value["type"] = serde_json::json!(kind);
                }
                let bytes = Bytes::from(format!("event: {kind}\ndata: {value}\n\n"));
                let mut collector = collector(ApiFormat::OpenAiResponses, true);
                collector.observe(&bytes);
                assert_eq!(
                    collector.sse_terminal_outcome(),
                    Some(SseTerminalOutcome::Failed)
                );
                let usage = collector.latest().unwrap();
                assert_eq!((usage.input_tokens, usage.output_tokens), (5, 2));
            }
        }
    }

    #[test]
    fn upstream_usage_interface_is_independent_of_client_api_format() {
        let body = Bytes::from_static(br#"{"usage":{"input_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":1,"output_tokens":4}}"#);
        for format in [
            ApiFormat::OpenAiChatCompletions,
            ApiFormat::OpenAiResponses,
            ApiFormat::OpenAiImages,
        ] {
            let mut usage = with_format(format, false, UsageFormat::AnthropicMessages);
            usage.observe(&body);
            assert_eq!(
                usage.latest(),
                Some(ResponseUsage {
                    input_tokens: 6,
                    cached_input_tokens: 3,
                    cache_write_tokens: 1,
                    output_tokens: 4,
                    reasoning_tokens: 0,
                })
            );
        }
    }

    #[test]
    fn anthropic_streaming_usage_is_a_request_local_cumulative_snapshot() {
        let parser = UsageFormat::AnthropicMessages;
        let mut first = with_format(ApiFormat::OpenAiResponses, true, parser);
        let mut second = with_format(ApiFormat::OpenAiResponses, true, parser);
        first.observe(&Bytes::from_static(b"event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":2,\"cache_read_input_tokens\":3,\"cache_creation_input_tokens\":1,\"output_tokens\":0}}}\n\n"));
        second.observe(&Bytes::from_static(b"event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":0}}}\n\n"));
        for output in [2, 4] {
            first.observe(&Bytes::from(format!(
                "event: message_delta\ndata: {{\"usage\":{{\"output_tokens\":{output}}}}}\n\n"
            )));
        }
        assert_eq!(
            first.latest(),
            Some(ResponseUsage {
                input_tokens: 6,
                cached_input_tokens: 3,
                cache_write_tokens: 1,
                output_tokens: 4,
                reasoning_tokens: 0,
            })
        );
        assert_eq!(second.latest().unwrap().input_tokens, 7);
        assert_eq!(second.latest().unwrap().output_tokens, 0);
        first = with_format(ApiFormat::OpenAiResponses, false, parser);
        first.observe(&Bytes::from_static(
            br#"{"usage":{"input_tokens":1,"output_tokens":2}}"#,
        ));
        assert_eq!(
            first.latest(),
            Some(ResponseUsage {
                input_tokens: 1,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 2,
                reasoning_tokens: 0,
            })
        );
    }

    #[test]
    fn invalid_terminal_usage_cannot_reuse_an_earlier_valid_summary() {
        let mut usage = collector(ApiFormat::OpenAiResponses, true);
        usage.observe(&Bytes::from_static(
            b"data: {\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}\n\n",
        ));
        assert!(usage.latest().is_some());
        usage.observe(&Bytes::from_static(b"event: response.completed\ndata: {\"response\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"input_tokens_details\":{\"cached_tokens\":-1}}}}\n\n"));
        assert_eq!(
            usage.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Completed)
        );
        assert!(usage.latest().is_none());
        usage.observe(&Bytes::from_static(
            b"data: {\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}\n\n",
        ));
        assert!(usage.latest().is_none());
    }

    #[test]
    fn explicit_nonobject_or_oversized_usage_invalidates_earlier_counts() {
        for invalid in [
            "null",
            r#""invalid""#,
            r#"[{"usage":{"input_tokens":99,"output_tokens":99}}]"#,
        ] {
            let mut usage = collector(ApiFormat::OpenAiResponses, true);
            usage.observe(&Bytes::from_static(
                b"data: {\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}\n\n",
            ));
            usage.observe(&Bytes::from(format!(
                "event: response.completed\ndata: {{\"response\":{{\"usage\":{invalid}}}}}\n\n"
            )));
            assert!(usage.latest().is_none(), "{invalid:.20}");
            let mut usage = collector(ApiFormat::OpenAiResponses, false);
            usage.observe(&Bytes::from_static(
                br#"{"usage":{"input_tokens":5,"output_tokens":2},"#,
            ));
            usage.observe(&Bytes::from(format!("\"usage\":{invalid}}}")));
            assert!(usage.latest().is_none(), "{invalid:.20}");
        }
        // Non-streaming JSON GeneralJsonScanner still drops usage objects above 2 MiB.
        let oversized = format!(
            "{{\"input_tokens\":5,\"output_tokens\":2,\"padding\":\"{}\"}}",
            "x".repeat(ai_gateway_connector_sdk::MAX_USAGE_BYTES)
        );
        let mut usage = collector(ApiFormat::OpenAiResponses, false);
        usage.observe(&Bytes::from_static(
            br#"{"usage":{"input_tokens":5,"output_tokens":2},"#,
        ));
        usage.observe(&Bytes::from(format!("\"usage\":{oversized}}}")));
        assert!(usage.latest().is_none());
    }

    #[test]
    fn large_usage_with_attribution_is_parsed_across_all_transports() {
        let mut items = serde_json::Map::new();
        for i in 0..1200 {
            items.insert(
                format!("item_{i:04}"),
                serde_json::json!({
                    "input_tokens": 100,
                    "output_tokens": 50,
                    "metadata": "a".repeat(80),
                }),
            );
        }
        let usage_json = serde_json::json!({
            "input_tokens": 120_000,
            "input_tokens_details": {"cached_tokens": 90_000},
            "output_tokens": 4_500,
            "output_tokens_details": {"reasoning_tokens": 1_200},
            "total_tokens": 124_500,
            "attribution": {"items": items},
        });
        assert!(serde_json::to_vec(&usage_json).unwrap().len() > 100 * 1024);
        let expected = ResponseUsage {
            input_tokens: 120_000,
            cached_input_tokens: 90_000,
            cache_write_tokens: 0,
            output_tokens: 4_500,
            reasoning_tokens: 1_200,
        };

        // Non-streaming JSON
        let body = serde_json::to_vec(&serde_json::json!({
            "id": "resp_large_json",
            "usage": usage_json,
        }))
        .unwrap();
        let mut json_collector = collector(ApiFormat::OpenAiResponses, false);
        json_collector.observe(&Bytes::from(body));
        json_collector.finalize();
        assert_eq!(json_collector.latest(), Some(expected));

        // SSE
        let sse_payload = serde_json::to_string(&serde_json::json!({
            "type": "response.completed",
            "response": {
                "id": "resp_large_sse",
                "usage": usage_json,
            }
        }))
        .unwrap();
        let mut sse_collector = collector(ApiFormat::OpenAiResponses, true);
        sse_collector.observe(&Bytes::from(format!(
            "event: response.completed\ndata: {sse_payload}\n\n"
        )));
        assert_eq!(sse_collector.latest(), Some(expected));

        // WebSocket
        let mut ws_collector = collector(ApiFormat::OpenAiResponses, false);
        ws_collector.websocket(&Bytes::from(sse_payload)).unwrap();
        assert_eq!(ws_collector.latest(), Some(expected));
    }

    #[test]
    fn malformed_or_truncated_usage_cannot_reuse_earlier_counts() {
        for invalid in [r#"{"input_tokens":}"#, r#"{"input_tokens":5"#] {
            let mut usage = collector(ApiFormat::OpenAiResponses, false);
            usage.observe(&Bytes::from_static(
                br#"{"usage":{"input_tokens":5,"output_tokens":2},"#,
            ));
            usage.observe(&Bytes::from(format!("\"usage\":{invalid}")));
            usage.finalize();
            assert!(usage.latest().is_none());
        }
        for data in [b"{invalid".as_slice(), b"[]", br#""invalid""#] {
            let mut usage = collector(ApiFormat::OpenAiResponses, true);
            usage.observe(&Bytes::from_static(
                b"data: {\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}\n\n",
            ));
            usage.observe(&Bytes::from(format!(
                "event: response.completed\ndata: {}\n\n",
                std::str::from_utf8(data).unwrap()
            )));
            assert!(usage.latest().is_none());
        }
    }

    #[test]
    fn invalid_late_chat_usage_clears_preferred_finish_chunk_counts() {
        let mut usage = collector(ApiFormat::OpenAiChatCompletions, true);
        usage.observe(&Bytes::from_static(b"data: {\"choices\":[{\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\n"));
        assert!(usage.latest().is_some());
        usage.observe(&Bytes::from_static(b"data: {\"usage\":null}\n\n"));
        usage.observe(&Bytes::from_static(b"data: [DONE]\n\n"));
        assert!(usage.latest().is_none());
    }

    #[test]
    fn malformed_anthropic_components_remain_unknown_until_replaced() {
        let mut usage = with_format(
            ApiFormat::OpenAiResponses,
            true,
            UsageFormat::AnthropicMessages,
        );
        for frame in [
            r#"{"usage":{"input_tokens":2,"output_tokens":1,"cache_read_input_tokens":3}}"#,
            r#"{"usage":{"cache_read_input_tokens":-1}}"#,
            r#"{"usage":{"output_tokens":4}}"#,
        ] {
            usage.observe(&Bytes::from(format!("data: {frame}\n\n")));
        }
        assert!(usage.latest().is_none());
        usage.observe(&Bytes::from_static(
            b"data: {\"usage\":{\"cache_read_input_tokens\":3}}\n\n",
        ));
        assert_eq!(usage.latest().unwrap().input_tokens, 5);
        assert_eq!(usage.latest().unwrap().output_tokens, 4);
    }

    #[test]
    fn rejected_whole_anthropic_usage_cannot_resurrect_stale_partial_counts() {
        for invalid in [
            "null".into(),
            format!(
                "{{\"input_tokens\":-1,\"padding\":\"{}\"}}",
                "x".repeat(ai_gateway_connector_sdk::MAX_USAGE_BYTES)
            ),
        ] {
            let mut usage = with_format(
                ApiFormat::OpenAiResponses,
                true,
                UsageFormat::AnthropicMessages,
            );
            usage.observe(&Bytes::from_static(b"data: {\"usage\":{\"input_tokens\":2,\"cache_read_input_tokens\":3,\"cache_creation_input_tokens\":1,\"output_tokens\":1}}\n\n"));
            usage.observe(&Bytes::from(format!("data: {{\"usage\":{invalid}}}\n\n")));
            usage.observe(&Bytes::from_static(
                b"data: {\"usage\":{\"output_tokens\":4}}\n\n",
            ));
            assert!(usage.latest().is_none());
            usage.observe(&Bytes::from_static(b"data: {\"usage\":{\"input_tokens\":2,\"cache_read_input_tokens\":3,\"cache_creation_input_tokens\":1}}\n\n"));
            assert_eq!(usage.latest().unwrap().input_tokens, 6);
            assert_eq!(usage.latest().unwrap().output_tokens, 4);
        }
    }

    #[test]
    fn large_anthropic_usage_over_100kib_parses_without_billing_loss() {
        let padding = "x".repeat(120 * 1024);
        let usage_json = serde_json::json!({
            "input_tokens": 120,
            "cache_read_input_tokens": 80,
            "cache_creation_input_tokens": 20,
            "output_tokens": 45,
            "extra_metadata": padding,
        });
        assert!(serde_json::to_vec(&usage_json).unwrap().len() > 100 * 1024);
        let expected = ResponseUsage {
            input_tokens: 220,
            cached_input_tokens: 80,
            cache_write_tokens: 20,
            output_tokens: 45,
            reasoning_tokens: 0,
        };

        let mut json_collector = with_format(
            ApiFormat::OpenAiResponses,
            false,
            UsageFormat::AnthropicMessages,
        );
        json_collector.observe(&Bytes::from(
            serde_json::json!({ "usage": usage_json }).to_string(),
        ));
        assert_eq!(json_collector.latest(), Some(expected));

        let mut sse_collector = with_format(
            ApiFormat::OpenAiResponses,
            true,
            UsageFormat::AnthropicMessages,
        );
        sse_collector.observe(&Bytes::from(format!(
            "data: {}\n\n",
            serde_json::json!({ "usage": usage_json })
        )));
        assert_eq!(sse_collector.latest(), Some(expected));
    }

    #[test]
    fn oversized_responses_event_projects_the_model_after_output() {
        let mut collector = collector(ApiFormat::OpenAiResponses, true);
        collector.observe(&Bytes::from_static(
            br#"data: {"type":"response.completed","response":{"output":[{"text":""#,
        ));
        collector.observe(&Bytes::from(vec![b'x'; 8 * 1024 * 1024]));
        collector.observe(&Bytes::from_static(br#""}],"model":"snapshot"}}"#));
        collector.finalize();
        assert!(collector.oversized_sse_frame());
        assert_eq!(collector.observed_response_model(), Some("snapshot"));
        assert_eq!(
            collector.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Completed)
        );
    }

    #[test]
    fn oversized_non_responses_sse_frame_does_not_wipe_captured_usage() {
        let mut collector = collector(ApiFormat::OpenAiChatCompletions, true);
        collector.observe(&Bytes::from_static(
            b"data: {\"id\":\"cmpl_1\",\"choices\":[],\"usage\":{\"prompt_tokens\":42,\"completion_tokens\":17}}\n\n",
        ));
        assert_eq!(collector.latest().unwrap().input_tokens, 42);
        assert_eq!(collector.latest().unwrap().output_tokens, 17);

        let oversized = Bytes::from(format!(
            "data: {{\"id\":\"cmpl_1\",\"choices\":[{{\"delta\":{{\"content\":\"{}\"}}}}],\"model\":\"chat-snapshot\",\"service_tier\":\"priority\",\"usage\":null}}\n\n",
            "x".repeat(8 * 1024 * 1024)
        ));
        collector.observe(&oversized);
        assert!(collector.oversized_sse_frame());
        assert_eq!(collector.observed_response_model(), Some("chat-snapshot"));
        assert_eq!(collector.observed_service_tier(), None);
        assert_eq!(collector.latest().unwrap().input_tokens, 42);
        assert_eq!(collector.latest().unwrap().output_tokens, 17);
    }

    #[test]
    fn response_model_survives_json_chunk_boundaries_and_ignores_payload_decoys() {
        for (format, json, expected) in [
            (
                ApiFormat::OpenAiChatCompletions,
                r#"{"model":"Vendor\/Model-\u0031","choices":[{"message":{"model":"decoy"}}]}"#,
                "Vendor/Model-1",
            ),
            (
                ApiFormat::OpenAiResponses,
                r#"{"response":{"model":"二号"},"metadata":{"model":"decoy"}}"#,
                "二号",
            ),
            (
                ApiFormat::OpenAiImages,
                r#"{"data":[{"model":"decoy"}],"model":"image-1"}"#,
                "image-1",
            ),
        ] {
            let mut collector = collector(format, false);
            for byte in json.as_bytes().chunks(1) {
                collector.observe(&Bytes::copy_from_slice(byte));
            }
            collector.finalize();
            assert_eq!(collector.observed_response_model(), Some(expected));
            collector = ResponseObservation::new(collector.config.clone());
            assert_eq!(collector.observed_response_model(), None);
        }
    }

    #[test]
    fn invalid_response_models_do_not_affect_usage_or_service_tier() {
        use serde_json::json;
        for model in [
            json!(null),
            json!(123),
            json!("  "),
            json!("x\n"),
            json!("\0"),
            json!("界".repeat(301)),
            json!("x".repeat(10_000)),
        ] {
            let body = json!({"model":model,"service_tier":"priority","usage":{"model":"decoy","input_tokens":1,"output_tokens":2}});
            for sse in [false, true] {
                let mut collector = collector(ApiFormat::OpenAiResponses, sse);
                collector.observe(&Bytes::from(if sse {
                    format!("data: {body}\n\n")
                } else {
                    body.to_string()
                }));
                assert_eq!(collector.observed_response_model(), None);
                assert_eq!(collector.observed_service_tier(), Some("priority"));
                assert_eq!(collector.latest().unwrap().output_tokens, 2);
            }
        }
        let mut collector = collector(ApiFormat::OpenAiResponses, false);
        collector.observe(&Bytes::from(format!(
            r#"{{"model":"{}"}}"#,
            r"\uD83D\uDE00".repeat(300)
        )));
        assert_eq!(
            collector.observed_response_model(),
            Some("😀".repeat(300).as_str())
        );
    }

    #[test]
    fn sse_records_model_without_usage_and_keeps_it_through_done_or_eof() {
        let mut chat = collector(ApiFormat::OpenAiChatCompletions, true);
        chat.observe(&Bytes::from_static(b"data: {\"model\":\"provider-1\"}\n\ndata: {\"model\":null}\n\ndata: [DONE]\n\ndata: {\"model\":\"late\"}\n\n"));
        assert_eq!(chat.observed_response_model(), Some("provider-1"));
        let mut messages = collector(ApiFormat::OpenAiResponses, true);
        messages.observe(&Bytes::from_static(
            br#"data: {"type":"message_start","message":{"model":"msg-1"}}"#,
        ));
        messages.finalize();
        assert_eq!(messages.observed_response_model(), Some("msg-1"));
    }

    #[test]
    fn observes_service_tier_across_json_sse_and_websocket_events() {
        let mut json_collector = collector(ApiFormat::OpenAiChatCompletions, false);
        json_collector.observe(&Bytes::from_static(
            br#"{"id":"cmpl_1","service_tier":"  Priority ","usage":{"prompt_tokens":4,"completion_tokens":2}}"#,
        ));
        assert_eq!(json_collector.observed_service_tier(), Some("priority"));
        assert_eq!(json_collector.latest().unwrap().input_tokens, 4);

        let mut sse_collector = collector(ApiFormat::OpenAiResponses, true);
        sse_collector.observe(&Bytes::from_static(
            b"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"resp-model\",\"service_tier\":\"default\",\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\n",
        ));
        assert_eq!(sse_collector.observed_response_model(), Some("resp-model"));
        assert_eq!(sse_collector.observed_service_tier(), Some("default"));
        assert_eq!(sse_collector.latest().unwrap().input_tokens, 5);

        let mut ws_collector = collector(ApiFormat::OpenAiResponses, false);
        let outcome = ws_collector.websocket(
            &Bytes::from_static(
                br#"{"type":"response.completed","response":{"id":"resp_2","service_tier":"ultrafast","usage":{"input_tokens":7,"output_tokens":4}}}"#,
            )).unwrap().1;
        assert_eq!(outcome, Some(SseTerminalOutcome::Completed));
        assert_eq!(ws_collector.observed_service_tier(), Some("ultrafast"));
        assert_eq!(ws_collector.latest().unwrap().output_tokens, 4);
    }

    #[test]
    fn ignores_auto_service_tier_across_json_sse_websocket() {
        let mut json_collector = collector(ApiFormat::OpenAiChatCompletions, false);
        json_collector.observe(&Bytes::from_static(
            br#"{"id":"cmpl_auto","service_tier":"auto","usage":{"prompt_tokens":4,"completion_tokens":2}}"#,
        ));
        assert_eq!(json_collector.observed_service_tier(), None);

        let mut sse_collector = collector(ApiFormat::OpenAiResponses, true);
        sse_collector.observe(&Bytes::from_static(
            b"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_auto\",\"service_tier\":\" AUTO \",\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\n",
        ));
        assert_eq!(sse_collector.observed_service_tier(), None);

        let mut ws_collector = collector(ApiFormat::OpenAiResponses, false);
        assert_eq!(
            ws_collector.websocket(
                &Bytes::from_static(
                    br#"{"type":"response.completed","response":{"id":"resp_ws_auto","service_tier":"auto","usage":{"input_tokens":7,"output_tokens":4}}}"#,
                )).unwrap().1,
            Some(SseTerminalOutcome::Completed)
        );
        assert_eq!(ws_collector.observed_service_tier(), None);
    }

    #[test]
    fn extracts_anthropic_usage_and_message_usage_service_tier_in_json_and_sse() {
        let parser = UsageFormat::AnthropicMessages;

        // Non-streaming JSON: /usage/service_tier
        let mut json_collector = with_format(ApiFormat::OpenAiResponses, false, parser);
        json_collector.observe(&Bytes::from_static(
            br#"{"id":"msg_1","usage":{"input_tokens":12,"output_tokens":5,"service_tier":"priority"}}"#,
        ));
        assert_eq!(json_collector.observed_service_tier(), Some("priority"));
        assert_eq!(json_collector.latest().unwrap().input_tokens, 12);

        // Non-streaming JSON: top-level service_tier takes precedence over /usage/service_tier
        let mut top_precedence = with_format(ApiFormat::OpenAiResponses, false, parser);
        top_precedence.observe(&Bytes::from_static(
            br#"{"id":"msg_2","service_tier":"ultrafast","usage":{"input_tokens":12,"output_tokens":5,"service_tier":"standard"}}"#,
        ));
        assert_eq!(top_precedence.observed_service_tier(), Some("ultrafast"));

        // SSE: /message/usage/service_tier on message_start, then /usage/service_tier on message_delta
        let mut sse_collector = with_format(ApiFormat::OpenAiResponses, true, parser);
        sse_collector.observe(&Bytes::from_static(
            b"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20,\"output_tokens\":0,\"service_tier\":\"standard\"}}}\n\n",
        ));
        assert_eq!(sse_collector.observed_service_tier(), Some("standard"));
        sse_collector.observe(&Bytes::from_static(
            b"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":9,\"service_tier\":\"priority\"}}\n\n",
        ));
        assert_eq!(sse_collector.observed_service_tier(), Some("priority"));
        assert_eq!(sse_collector.latest().unwrap().input_tokens, 20);
        assert_eq!(sse_collector.latest().unwrap().output_tokens, 9);
    }
}
