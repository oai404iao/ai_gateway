//! Bounded, format-specific response usage, terminal-state, and error-detail
//! extraction.
//!
//! The collector never buffers an ordinary response body. For JSON it retains
//! only the `usage` object and bounded metadata, plus a prefix when error-body
//! capture is explicitly enabled. For SSE it retains one event frame at a time
//! and inspects its event name and `data:` JSON payload.

use std::io::{self, Write};
use std::sync::Arc;

use ai_gateway_connector_host::Plugin;
use ai_gateway_connector_sdk::{
    CanonicalUsage, MAX_USAGE_BYTES, USAGE_PARSE, UsageDescriptor, UsageFormat, UsageParseInput,
    UsageParseOutput, parse_general_usage_with_diagnostics,
};
use axum::body::Bytes;
use serde::Deserialize;
use serde_json::Value;

use crate::domain::{ApiFormat, ApiOperation, ConnectorKind, normalize_observed_service_tier};

mod oversized_sse;
use oversized_sse::SseProjection;

const MAX_USAGE_OBJECT_BYTES: usize = 2 * 1_024 * 1_024;
const MAX_SSE_FRAME_BYTES: usize = 8 * 1_024 * 1_024;
const MAX_ERROR_CODE_BYTES: usize = 100;
const MAX_ERROR_SUMMARY_BYTES: usize = 16 * 1_024;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct ResponseUsage {
    pub input_tokens: i64,
    pub cached_input_tokens: i64,
    pub cache_write_tokens: i64,
    pub output_tokens: i64,
    pub reasoning_tokens: i64,
}

impl ResponseUsage {
    #[cfg(test)]
    fn from_value(api_format: ApiFormat, value: &Value) -> Option<Self> {
        parse_general_usage_with_diagnostics(
            default_usage_format(api_format),
            usage_object(value).unwrap_or(value),
        )
        .map(|parsed| parsed.usage.into())
    }
}

impl From<CanonicalUsage> for ResponseUsage {
    fn from(usage: CanonicalUsage) -> Self {
        Self {
            input_tokens: usage.input_tokens,
            cached_input_tokens: usage.cached_input_tokens,
            cache_write_tokens: usage.cache_write_tokens,
            output_tokens: usage.output_tokens,
            reasoning_tokens: usage.reasoning_tokens,
        }
    }
}

#[derive(Clone)]
pub(crate) enum UsageParserConfig {
    General(UsageFormat),
    Plugin {
        plugin: Arc<Plugin>,
        operation: ApiOperation,
        interface: String,
    },
}

impl UsageParserConfig {
    pub(crate) fn for_operation(operation: ApiOperation) -> Self {
        Self::General(default_usage_format(operation.api_format()))
    }

    pub(crate) fn for_plugin(plugin: &Arc<Plugin>, operation: ApiOperation) -> Self {
        match plugin
            .attempt_descriptor(operation.as_str())
            .expect("prepared connectors have validated descriptors")
            .usage
            .as_ref()
        {
            Some(UsageDescriptor::General { format }) => Self::General(*format),
            Some(UsageDescriptor::Plugin { interface }) => Self::Plugin {
                plugin: Arc::clone(plugin),
                operation,
                interface: interface.clone(),
            },
            None => Self::General(default_usage_format(operation.api_format())),
        }
    }

    fn parse(
        &self,
        usage: &Value,
        partial: &mut AnthropicUsageSnapshot,
    ) -> Option<(ResponseUsage, bool)> {
        let usage = match self {
            Self::General(UsageFormat::AnthropicMessages) => {
                if !usage.is_object() {
                    partial.invalidate();
                    return None;
                }
                partial.observe(usage)?
            }
            Self::General(format) => {
                return parse_general_usage_with_diagnostics(*format, usage)
                    .map(|parsed| (parsed.usage.into(), parsed.was_clamped));
            }
            Self::Plugin {
                plugin,
                operation,
                interface,
            } => {
                let body = bounded_usage_body(usage)?;
                let input = UsageParseInput {
                    operation: operation.as_str().into(),
                    interface: interface.clone(),
                };
                if !input.validate_bounds(&body) {
                    return None;
                }
                let output = plugin
                    .call(USAGE_PARSE, &serde_json::to_value(input).ok()?, &body)
                    .ok()?;
                if !output.body.is_empty() || output.metadata.get("usage").is_none() {
                    return None;
                }
                let output: UsageParseOutput =
                    serde_json::from_value(output.metadata.clone()).ok()?;
                return output
                    .validate_bounds()
                    .then_some(output.usage)?
                    .map(|usage| (usage.into(), false));
            }
        };
        parse_general_usage_with_diagnostics(UsageFormat::AnthropicMessages, &usage)
            .map(|parsed| (parsed.usage.into(), parsed.was_clamped))
    }
}

fn default_usage_format(api_format: ApiFormat) -> UsageFormat {
    match api_format {
        ApiFormat::OpenAiChatCompletions => UsageFormat::OpenAiChatCompletions,
        ApiFormat::OpenAiResponses => UsageFormat::OpenAiResponses,
        ApiFormat::OpenAiImages => UsageFormat::OpenAiImages,
    }
}

fn usage_object(value: &Value) -> Option<&Value> {
    let top = value.get("usage");
    let response = value
        .get("response")
        .and_then(|response| response.get("usage"));
    let message = value
        .get("message")
        .and_then(|message| message.get("usage"));
    top.filter(|usage| !usage.is_null())
        .or_else(|| response.filter(|usage| !usage.is_null()))
        .or_else(|| message.filter(|usage| !usage.is_null()))
        .or(top)
        .or(response)
        .or(message)
}

fn bounded_usage_body(value: &Value) -> Option<Vec<u8>> {
    struct Body(Vec<u8>);
    impl Write for Body {
        fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
            if bytes.len() > MAX_USAGE_BYTES - self.0.len() {
                return Err(io::Error::other("usage exceeds limit"));
            }
            self.0.extend_from_slice(bytes);
            Ok(bytes.len())
        }
        fn flush(&mut self) -> io::Result<()> {
            Ok(())
        }
    }
    if !value.is_object() {
        return None;
    }
    let mut body = Body(Vec::new());
    serde_json::to_writer(&mut body, value).ok()?;
    Some(body.0)
}

struct AnthropicUsageSnapshot {
    input: Option<i64>,
    cached: Option<i64>,
    written: Option<i64>,
    output: Option<i64>,
}

impl Default for AnthropicUsageSnapshot {
    fn default() -> Self {
        Self {
            input: None,
            cached: Some(0),
            written: Some(0),
            output: None,
        }
    }
}

impl AnthropicUsageSnapshot {
    fn invalidate(&mut self) {
        self.input = None;
        self.cached = None;
        self.written = None;
        self.output = None;
    }

    fn observe(&mut self, value: &Value) -> Option<Value> {
        // Anthropic stream counters are cumulative snapshots, not increments.
        for (key, required, counter) in [
            ("input_tokens", true, &mut self.input),
            ("cache_read_input_tokens", false, &mut self.cached),
            ("cache_creation_input_tokens", false, &mut self.written),
            ("output_tokens", true, &mut self.output),
        ] {
            if let Some(value) = value.get(key) {
                if !required && value.is_null() {
                    continue;
                }
                *counter = value.as_i64().filter(|value| *value >= 0);
            }
        }
        Some(serde_json::json!({
            "input_tokens": self.input?,
            "cache_read_input_tokens": self.cached?,
            "cache_creation_input_tokens": self.written?,
            "output_tokens": self.output?,
        }))
    }
}

pub struct UsageCollector {
    api_format: ApiFormat,
    codex_responses: bool,
    parser: UsageParserConfig,
    partial: AnthropicUsageSnapshot,
    mode: CollectorMode,
    latest: Option<ResponseUsage>,
    terminal: Option<ResponseUsage>,
    // An invalid terminal summary must not fall back to earlier counts.
    terminal_usage_seen: bool,
    usage_clamped: bool,
    last_raw_usage: Option<Value>,
    oversized_sse_frame: bool,
    terminal_frame: Option<String>,
    sse_terminal_outcome: Option<SseTerminalOutcome>,
    response_error: Option<ResponseErrorDetails>,
    error_body: Option<ErrorBodyCapture>,
    metadata: ResponseMetadata,
}

enum CollectorMode {
    Json(TopLevelUsageScanner),
    Sse(SseUsageScanner),
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum SseTerminalOutcome {
    Completed,
    Failed,
}

pub(crate) const WEBSOCKET_CONNECTION_LIMIT_REACHED_CODE: &str =
    "websocket_connection_limit_reached";
pub(crate) const PREVIOUS_RESPONSE_NOT_FOUND_CODE: &str = "previous_response_not_found";

#[derive(Clone, Debug, Default, Eq, PartialEq)]
pub(crate) struct ResponseErrorDetails {
    pub code: Option<String>,
    pub summary: Option<String>,
}

impl ResponseErrorDetails {
    #[must_use]
    pub(crate) fn from_message(code: Option<&str>, message: &str) -> Self {
        Self {
            code: code
                .and_then(|code| sanitize_error_text(code, MAX_ERROR_CODE_BYTES, false, false)),
            summary: sanitize_error_text(message, MAX_ERROR_SUMMARY_BYTES, true, false),
        }
    }

    #[must_use]
    pub(crate) fn from_json(value: &Value) -> Self {
        extract_response_error(Some(value))
    }
}

impl UsageCollector {
    pub(crate) fn for_route(operation: ApiOperation, connector: ConnectorKind) -> Self {
        let mut collector = Self::new(operation.api_format(), false);
        collector.codex_responses = connector == ConnectorKind::CodexOauth
            && matches!(
                operation,
                ApiOperation::Responses | ApiOperation::ResponsesWebSocket
            );
        collector
    }

    #[must_use]
    pub fn new(api_format: ApiFormat, sse: bool) -> Self {
        Self::with_parser(
            api_format,
            sse,
            UsageParserConfig::General(default_usage_format(api_format)),
        )
    }

    pub(crate) fn with_parser(api_format: ApiFormat, sse: bool, parser: UsageParserConfig) -> Self {
        Self {
            api_format,
            codex_responses: false,
            parser,
            partial: AnthropicUsageSnapshot::default(),
            mode: if sse {
                CollectorMode::Sse(SseUsageScanner::default())
            } else {
                CollectorMode::Json(TopLevelUsageScanner::default())
            },
            latest: None,
            terminal: None,
            terminal_usage_seen: false,
            usage_clamped: false,
            last_raw_usage: None,
            oversized_sse_frame: false,
            terminal_frame: None,
            sse_terminal_outcome: None,
            response_error: None,
            error_body: None,
            metadata: ResponseMetadata::default(),
        }
    }

    pub(crate) fn reset(&mut self, sse: bool) {
        let codex_responses = self.codex_responses;
        *self = Self::with_parser(self.api_format, sse, self.parser.clone());
        self.codex_responses = codex_responses;
    }

    pub(crate) fn set_parser(&mut self, parser: UsageParserConfig) {
        self.parser = parser;
        self.reset(false);
    }

    pub(crate) fn is_sse(&self) -> bool {
        matches!(self.mode, CollectorMode::Sse(_))
    }

    /// Retains a bounded prefix of an ordinary response body for diagnostics.
    ///
    /// Callers enable this only after receiving an unsuccessful upstream
    /// status, so successful JSON and Images responses remain unbuffered.
    pub fn capture_error_body(&mut self) {
        if matches!(self.mode, CollectorMode::Json(_)) && self.error_body.is_none() {
            self.error_body = Some(ErrorBodyCapture::default());
        }
    }

    pub fn observe(&mut self, bytes: &Bytes) {
        if self.sse_terminal_outcome.is_some() {
            return;
        }
        if let Some(error_body) = &mut self.error_body {
            error_body.push(bytes);
        }
        if let CollectorMode::Json(scanner) = &mut self.mode {
            let values = scanner.push(bytes, &mut self.metadata);
            self.record(values, true, false);
            return;
        }
        for part in bytes.split_inclusive(|byte| matches!(byte, b'\r' | b'\n')) {
            let CollectorMode::Sse(scanner) = &mut self.mode else {
                unreachable!()
            };
            if let Some(observation) =
                scanner.push_line_part(part, self.api_format, self.codex_responses)
            {
                if observation.oversized_frame {
                    self.oversized_sse_frame = true;
                }
                if let Some(value) = observation.metadata_only {
                    self.metadata.observe_event(&value);
                }
                self.response_error = observation.error;
                self.sse_terminal_outcome = observation.terminal_outcome;
                if self.sse_terminal_outcome.is_some()
                    && let Some(raw_frame) = observation.raw_frame
                {
                    self.terminal_frame = Some(raw_frame);
                }
                if let Some(value) = observation.value {
                    self.record_value(&value, false, self.sse_terminal_outcome.is_some());
                }
                if self.sse_terminal_outcome.is_some() {
                    break;
                }
            }
        }
    }

    /// Observes one complete Responses WebSocket event JSON object.
    ///
    /// WebSocket messages already provide event boundaries, so this path avoids
    /// synthesizing an SSE envelope while preserving the same bounded usage and
    /// structured-error extraction semantics.
    pub fn observe_websocket_event(
        &mut self,
        bytes: &Bytes,
        matching_interrupt: bool,
    ) -> Option<SseTerminalOutcome> {
        if self.sse_terminal_outcome.is_some() {
            return None;
        }
        #[derive(Deserialize)]
        struct EventTypeProbe<'a> {
            #[serde(borrow, rename = "type")]
            kind: Option<&'a str>,
        }

        let Ok(probe) = serde_json::from_slice::<EventTypeProbe<'_>>(bytes) else {
            return None;
        };
        let kind = probe.kind?;
        if matches!(kind, "response.created" | "response.in_progress") {
            if let Ok(value) = serde_json::from_slice::<Value>(bytes) {
                self.metadata.observe_event(&value);
            }
            return None;
        }
        if !matches!(
            kind,
            "response.completed"
                | "response.failed"
                | "response.incomplete"
                | "response.cancelled"
                | "error"
        ) {
            return None;
        }
        let Ok(value) = serde_json::from_slice::<Value>(bytes) else {
            return None;
        };
        let observation = observe_responses_json(
            value,
            self.codex_responses,
            EventTransport::WebSocket { matching_interrupt },
        );
        let terminal_outcome = observation.terminal_outcome?;
        self.sse_terminal_outcome = Some(terminal_outcome);
        self.response_error = observation.error;
        self.terminal_frame = Some(String::from_utf8_lossy(bytes).into_owned());
        if let Some(value) = observation.value {
            self.record_value(&value, false, true);
        }
        Some(terminal_outcome)
    }

    /// Processes one terminal SSE frame that ended with the upstream body
    /// rather than an SSE blank-line delimiter. This must only be called once
    /// the upstream body completed cleanly.
    pub fn finalize(&mut self) {
        if self.sse_terminal_outcome.is_some() {
            return;
        }
        let api_format = self.api_format;
        match &mut self.mode {
            CollectorMode::Json(scanner) => {
                let values = scanner.finalize();
                self.record(values, true, false);
            }
            CollectorMode::Sse(scanner) => {
                let observation = scanner.finalize(api_format, self.codex_responses);
                if let Some(value) = observation.metadata_only {
                    self.metadata.observe_event(&value);
                }
                self.sse_terminal_outcome = observation.terminal_outcome;
                self.response_error = observation.error;
                if observation.terminal_outcome.is_some() && observation.raw_frame.is_some() {
                    self.terminal_frame = observation.raw_frame;
                }
                if let Some(value) = observation.value {
                    self.record_value(&value, false, observation.terminal_outcome.is_some());
                }
            }
        }
    }

    fn record(&mut self, values: Vec<Value>, usage_objects: bool, terminal: bool) {
        let last = values.len().saturating_sub(1);
        for (index, value) in values.into_iter().enumerate() {
            self.record_value(&value, usage_objects, terminal && index == last);
        }
    }

    fn record_value(&mut self, value: &Value, usage_objects: bool, terminal: bool) {
        if !usage_objects {
            self.metadata.observe_event(value);
        } else if self.metadata.service_tier.is_none()
            && let Some(tier) = value
                .get("service_tier")
                .and_then(Value::as_str)
                .and_then(normalize_observed_service_tier)
        {
            self.metadata.service_tier = Some(tier);
        }
        let Some(source) = (if usage_objects {
            Some(value)
        } else {
            usage_object(value)
        }) else {
            return;
        };
        self.last_raw_usage = Some(source.clone());
        let parsed = self.parser.parse(source, &mut self.partial);
        let usage = parsed.map(|(usage, _)| usage);
        let was_clamped = parsed.is_some_and(|(_, clamped)| clamped);
        if is_terminal_usage_event(self.api_format, value) || terminal {
            self.terminal_usage_seen = true;
            self.terminal = usage;
            self.usage_clamped = was_clamped;
        } else {
            if usage.is_none() {
                self.terminal = None;
            }
            if was_clamped {
                self.usage_clamped = true;
            }
        }
        self.latest = usage;
    }

    #[must_use]
    pub fn latest(&self) -> Option<ResponseUsage> {
        if self.terminal_usage_seen {
            self.terminal
        } else {
            self.latest
        }
    }

    #[must_use]
    pub(crate) fn usage_clamped(&self) -> bool {
        self.usage_clamped
    }

    #[must_use]
    pub(crate) fn oversized_sse_frame(&self) -> bool {
        self.oversized_sse_frame
    }

    #[must_use]
    pub(crate) fn last_raw_usage(&self) -> Option<&Value> {
        self.last_raw_usage.as_ref()
    }

    #[must_use]
    pub(crate) fn terminal_frame(&self) -> Option<&str> {
        self.terminal_frame.as_deref()
    }

    #[must_use]
    pub fn observed_service_tier(&self) -> Option<&str> {
        self.metadata.service_tier.as_deref()
    }

    #[must_use]
    pub fn observed_response_model(&self) -> Option<&str> {
        self.metadata.model.as_deref()
    }

    /// Returns the first application-level SSE terminal event observed.
    ///
    /// Clients commonly close immediately after either a successful terminator
    /// or an error event, without waiting for the upstream transport to reach
    /// EOF. Remembering the protocol outcome prevents that disconnect from
    /// overwriting the real upstream result.
    #[must_use]
    pub fn sse_terminal_outcome(&self) -> Option<SseTerminalOutcome> {
        self.sse_terminal_outcome
    }

    /// Returns bounded upstream error fields extracted from the first failing
    /// SSE/WebSocket terminal event or captured non-streaming error body.
    #[must_use]
    pub fn error_details(&self) -> Option<ResponseErrorDetails> {
        self.response_error
            .clone()
            .or_else(|| self.error_body.as_ref().and_then(ErrorBodyCapture::details))
    }
}

#[derive(Default)]
struct ErrorBodyCapture {
    bytes: Vec<u8>,
    truncated: bool,
}

impl ErrorBodyCapture {
    fn push(&mut self, bytes: &Bytes) {
        let remaining = MAX_ERROR_SUMMARY_BYTES.saturating_sub(self.bytes.len());
        let copied = remaining.min(bytes.len());
        self.bytes.extend_from_slice(&bytes[..copied]);
        self.truncated |= copied < bytes.len();
    }

    fn details(&self) -> Option<ResponseErrorDetails> {
        if self.bytes.is_empty() {
            return None;
        }
        if !self.truncated
            && let Ok(value) = serde_json::from_slice::<Value>(&self.bytes)
        {
            return Some(extract_response_error(Some(&value)));
        }
        let text = String::from_utf8_lossy(&self.bytes);
        Some(ResponseErrorDetails {
            code: None,
            summary: sanitize_error_text(&text, MAX_ERROR_SUMMARY_BYTES, true, self.truncated),
        })
    }
}

fn is_terminal_usage_event(api_format: ApiFormat, value: &Value) -> bool {
    match api_format {
        ApiFormat::OpenAiChatCompletions => value
            .get("choices")
            .and_then(Value::as_array)
            .is_some_and(|choices| {
                // OpenAI emits a final usage-only chunk with `choices: []`,
                // while DeepSeek-compatible streams may attach usage to the
                // chunk carrying `finish_reason`. Treat both as terminal
                // usage summaries so a later OpenAI summary supersedes an
                // earlier finish-chunk value.
                choices.is_empty()
                    || choices.iter().any(|choice| {
                        choice
                            .get("finish_reason")
                            .is_some_and(|reason| !reason.is_null())
                    })
            }),
        ApiFormat::OpenAiResponses => {
            matches!(
                value.get("type").and_then(Value::as_str),
                Some(
                    "response.completed"
                        | "response.failed"
                        | "response.incomplete"
                        | "response.cancelled"
                )
            )
        }
        ApiFormat::OpenAiImages => false,
    }
}

const MAX_SERVICE_TIER_JSON_STRING_BYTES: usize = 64;
const MAX_MODEL_CHARS: usize = 300;

#[derive(Default)]
struct ResponseMetadata {
    service_tier: Option<String>,
    model: Option<String>,
}

impl ResponseMetadata {
    fn observe_string(&mut self, field: StringField, raw: &[u8]) {
        let Ok(parsed) = serde_json::from_slice::<String>(raw) else {
            return;
        };
        match field {
            StringField::ServiceTier => {
                if let Some(tier) = normalize_observed_service_tier(&parsed) {
                    self.service_tier = Some(tier);
                }
            }
            StringField::Model => {
                if let Some(model) = valid_response_model(&parsed) {
                    self.model = Some(model.to_owned());
                }
            }
        }
    }

    fn observe_event(&mut self, value: &Value) {
        if let Some(tier) = extract_observed_service_tier(value) {
            self.service_tier = Some(tier);
        }
        let model = [
            value.get("response").and_then(|v| v.get("model")),
            value.get("model"),
            value.get("message").and_then(|v| v.get("model")),
        ]
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .find_map(valid_response_model);
        if let Some(model) = model
            && self.model.as_deref() != Some(model)
        {
            self.model = Some(model.to_owned());
        }
    }
}

fn valid_response_model(raw: &str) -> Option<&str> {
    if raw.len() > MAX_MODEL_CHARS * 4
        || raw.chars().count() > MAX_MODEL_CHARS
        || raw.chars().any(char::is_control)
    {
        return None;
    }
    let model = raw.trim();
    (!model.is_empty()).then_some(model)
}

fn extract_observed_service_tier(value: &Value) -> Option<String> {
    [
        value.get("service_tier"),
        value.pointer("/response/service_tier"),
        value.pointer("/usage/service_tier"),
        value.pointer("/message/usage/service_tier"),
    ]
    .into_iter()
    .flatten()
    .filter_map(Value::as_str)
    .find_map(normalize_observed_service_tier)
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum TopLevelField {
    Usage,
    Envelope,
    String(StringField),
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum StringField {
    ServiceTier,
    Model,
}

#[derive(Default)]
struct TopLevelUsageScanner {
    depth: usize,
    in_string: bool,
    escaped: bool,
    key: Vec<u8>,
    reading_key: bool,
    in_envelope: bool,
    pending_field: Option<TopLevelField>,
    expecting_colon: bool,
    expecting_value: bool,
    capture: Option<JsonObjectCapture>,
    string_capture: Option<JsonStringCapture>,
    disabled: bool,
}

impl TopLevelUsageScanner {
    fn push(&mut self, bytes: &Bytes, metadata: &mut ResponseMetadata) -> Vec<Value> {
        let mut values = Vec::new();
        if self.disabled {
            return values;
        }
        for byte in bytes {
            if let Some(capture) = &mut self.capture {
                if capture.bytes.len() == MAX_USAGE_OBJECT_BYTES {
                    self.capture = None;
                    self.disabled = true;
                    values.push(Value::Null);
                    break;
                }
                if let Some(value) = capture.push(*byte) {
                    self.capture = None;
                    values.push(serde_json::from_slice(&value).unwrap_or(Value::Null));
                }
                continue;
            }
            if let Some(string_capture) = &mut self.string_capture {
                match string_capture.push(*byte) {
                    StringCaptureStep::InProgress => continue,
                    StringCaptureStep::Complete(raw) => {
                        metadata.observe_string(string_capture.field, &raw);
                        self.string_capture = None;
                        continue;
                    }
                    StringCaptureStep::Overflow => {
                        let escaped = string_capture.escaped;
                        self.string_capture = None;
                        self.in_string = true;
                        self.escaped = escaped;
                        // Fall through so `*byte` is processed by the normal string state machine.
                    }
                }
            }
            if self.expecting_colon {
                if byte.is_ascii_whitespace() {
                    continue;
                }
                self.expecting_colon = false;
                if *byte == b':' {
                    self.expecting_value = true;
                    continue;
                }
                self.pending_field = None;
            }
            if self.expecting_value {
                if byte.is_ascii_whitespace() {
                    continue;
                }
                self.expecting_value = false;
                match self.pending_field.take() {
                    Some(TopLevelField::Usage) => {
                        if *byte == b'{' {
                            self.capture = JsonObjectCapture::new(*byte);
                            continue;
                        }
                        values.push(Value::Null);
                    }
                    Some(TopLevelField::String(field)) if *byte == b'"' => {
                        self.string_capture = Some(JsonStringCapture::new(field));
                        continue;
                    }
                    Some(TopLevelField::Envelope) => self.in_envelope = *byte == b'{',
                    _ => {}
                }
            }
            if self.in_string {
                if self.escaped {
                    self.escaped = false;
                    if self.reading_key {
                        self.push_key(*byte);
                    }
                    continue;
                }
                match *byte {
                    b'\\' => self.escaped = true,
                    b'"' => {
                        self.in_string = false;
                        if self.reading_key {
                            self.pending_field = match (self.depth, self.key.as_slice()) {
                                (1, b"usage") => Some(TopLevelField::Usage),
                                (1, b"response" | b"message") => Some(TopLevelField::Envelope),
                                (1, b"service_tier") => {
                                    Some(TopLevelField::String(StringField::ServiceTier))
                                }
                                (_, b"model") => Some(TopLevelField::String(StringField::Model)),
                                _ => None,
                            };
                            self.expecting_colon = self.pending_field.is_some();
                        }
                        self.reading_key = false;
                    }
                    _ if self.reading_key => self.push_key(*byte),
                    _ => {}
                }
                continue;
            }
            match *byte {
                b'{' | b'[' => self.depth = self.depth.saturating_add(1),
                b'}' | b']' => {
                    self.depth = self.depth.saturating_sub(1);
                    if self.depth < 2 {
                        self.in_envelope = false;
                    }
                }
                b'"' => {
                    self.in_string = true;
                    self.reading_key = self.depth == 1 || (self.in_envelope && self.depth == 2);
                    self.key.clear();
                }
                _ => {}
            }
        }
        values
    }

    fn push_key(&mut self, byte: u8) {
        if self.key.len() < b"service_tier".len() {
            self.key.push(byte);
        } else {
            self.reading_key = false;
        }
    }

    fn finalize(&mut self) -> Vec<Value> {
        let pending_usage = self.capture.is_some()
            || (self.pending_field == Some(TopLevelField::Usage)
                && (self.expecting_value || self.expecting_colon));
        if !self.disabled && pending_usage {
            self.capture = None;
            self.disabled = true;
            vec![Value::Null]
        } else {
            Vec::new()
        }
    }
}

enum StringCaptureStep {
    InProgress,
    Complete(Vec<u8>),
    Overflow,
}

struct JsonStringCapture {
    field: StringField,
    bytes: Vec<u8>,
    escaped: bool,
}

impl JsonStringCapture {
    fn new(field: StringField) -> Self {
        Self {
            field,
            bytes: vec![b'"'],
            escaped: false,
        }
    }

    fn push(&mut self, byte: u8) -> StringCaptureStep {
        let limit = match self.field {
            StringField::ServiceTier => MAX_SERVICE_TIER_JSON_STRING_BYTES,
            StringField::Model => 2 + MAX_MODEL_CHARS * 12,
        };
        if self.bytes.len() >= limit {
            return StringCaptureStep::Overflow;
        }
        self.bytes.push(byte);
        if self.escaped {
            self.escaped = false;
            return StringCaptureStep::InProgress;
        }
        match byte {
            b'\\' => {
                self.escaped = true;
                StringCaptureStep::InProgress
            }
            b'"' => StringCaptureStep::Complete(std::mem::take(&mut self.bytes)),
            _ => StringCaptureStep::InProgress,
        }
    }
}

struct JsonObjectCapture {
    bytes: Vec<u8>,
    depth: usize,
    in_string: bool,
    escaped: bool,
}

impl JsonObjectCapture {
    fn new(first: u8) -> Option<Self> {
        Some(Self {
            bytes: vec![first],
            depth: 1,
            in_string: false,
            escaped: false,
        })
    }

    fn push(&mut self, byte: u8) -> Option<Vec<u8>> {
        self.bytes.push(byte);
        if self.in_string {
            if self.escaped {
                self.escaped = false;
            } else if byte == b'\\' {
                self.escaped = true;
            } else if byte == b'"' {
                self.in_string = false;
            }
            return None;
        }
        match byte {
            b'"' => self.in_string = true,
            b'{' | b'[' => self.depth += 1,
            b'}' | b']' => {
                self.depth = self.depth.saturating_sub(1);
                if self.depth == 0 {
                    return Some(std::mem::take(&mut self.bytes));
                }
            }
            _ => {}
        }
        None
    }
}

#[derive(Default)]
struct SseUsageScanner {
    bytes: Vec<u8>,
    oversized: bool,
    projection: Option<Box<SseProjection>>,
    line_has_data: bool,
    after_cr: bool,
}

impl SseUsageScanner {
    fn push_line_part(
        &mut self,
        part: &[u8],
        api_format: ApiFormat,
        codex_responses: bool,
    ) -> Option<SseFrameObservation> {
        // A split CRLF is one line ending, including while skipping an oversized frame.
        if std::mem::take(&mut self.after_cr) && part == b"\n" {
            return None;
        }
        self.after_cr = part.ends_with(b"\r");
        let line_ended = self.after_cr || part.ends_with(b"\n");
        self.line_has_data |= part.len() > usize::from(line_ended);
        let mut observation = None;
        if !self.oversized {
            if self.bytes.len().saturating_add(part.len()) <= MAX_SSE_FRAME_BYTES {
                self.bytes.extend_from_slice(part);
            } else {
                let mut projection = Box::new(SseProjection::new(api_format));
                for buffered in self
                    .bytes
                    .split_inclusive(|byte| matches!(byte, b'\r' | b'\n'))
                {
                    projection.push_line_part(buffered);
                }
                self.projection = Some(projection);
                self.bytes.clear();
                self.oversized = true;
                observation = Some(SseFrameObservation {
                    oversized_frame: true,
                    ..Default::default()
                });
            }
        }
        if let Some(projection) = &mut self.projection {
            projection.push_line_part(part);
        }
        if line_ended && !std::mem::take(&mut self.line_has_data) {
            if !std::mem::take(&mut self.oversized) {
                observation = Some(observe_sse_frame(&self.bytes, api_format, codex_responses));
            } else if let Some(projected) = self
                .projection
                .take()
                .and_then(|p| p.finish(codex_responses))
            {
                observation = Some(projected);
            }
            self.bytes.clear();
        }
        observation
    }

    fn finalize(&mut self, api_format: ApiFormat, codex_responses: bool) -> SseFrameObservation {
        self.line_has_data = false;
        self.after_cr = false;
        if std::mem::take(&mut self.oversized) {
            self.projection
                .take()
                .and_then(|p| p.finish(codex_responses))
                .unwrap_or_default()
        } else {
            let frame = std::mem::take(&mut self.bytes);
            observe_sse_frame(&frame, api_format, codex_responses)
        }
    }
}

#[derive(Default)]
struct SseFrameObservation {
    value: Option<Value>,
    terminal_outcome: Option<SseTerminalOutcome>,
    error: Option<ResponseErrorDetails>,
    raw_frame: Option<String>,
    oversized_frame: bool,
    metadata_only: Option<Value>,
}

fn observe_sse_frame(
    frame: &[u8],
    api_format: ApiFormat,
    codex_responses: bool,
) -> SseFrameObservation {
    let mut event = None;
    let mut data = Vec::new();
    let mut has_data = false;
    let mut cursor = 0;
    while let Some(line) = next_sse_line(frame, &mut cursor) {
        if line.is_empty() {
            break;
        }
        let Some((field, value)) = sse_field(line) else {
            continue;
        };
        match field {
            b"event" => event = Some(value),
            b"data" => {
                if has_data {
                    data.push(b'\n');
                }
                data.extend_from_slice(value);
                has_data = true;
            }
            _ => {}
        }
    }
    let value: Option<Value> = has_data
        .then(|| serde_json::from_slice(&data).ok())
        .flatten();
    let mut observation = observe_sse_payload(value, event, &data, api_format, codex_responses);
    if observation.terminal_outcome.is_some() && !frame.is_empty() {
        observation.raw_frame = Some(String::from_utf8_lossy(frame).into_owned());
    }
    observation
}

fn observe_sse_payload(
    value: Option<Value>,
    event: Option<&[u8]>,
    data: &[u8],
    api_format: ApiFormat,
    codex_responses: bool,
) -> SseFrameObservation {
    if codex_responses {
        return value
            .map(|value| observe_responses_json(value, true, EventTransport::Sse))
            .unwrap_or_default();
    }
    let event_type = value
        .as_ref()
        .and_then(|value| value.get("type"))
        .and_then(Value::as_str);
    let error_envelope = value
        .as_ref()
        .and_then(|value| value.get("error"))
        .is_some_and(|error| !error.is_null());
    let event_name = event.and_then(|name| std::str::from_utf8(name).ok());
    let terminal_outcome = if error_envelope
        || event_name == Some("error")
        || event_type == Some("error")
    {
        Some(SseTerminalOutcome::Failed)
    } else if api_format == ApiFormat::OpenAiResponses {
        let terminals = [event_type, event_name].map(|name| {
            name.and_then(|kind| responses_terminal(kind, &Value::Null, false, EventTransport::Sse))
        });
        if terminals.contains(&Some(SseTerminalOutcome::Failed)) {
            Some(SseTerminalOutcome::Failed)
        } else if data == b"[DONE]" || terminals.contains(&Some(SseTerminalOutcome::Completed)) {
            Some(SseTerminalOutcome::Completed)
        } else {
            None
        }
    } else if data == b"[DONE]" {
        Some(SseTerminalOutcome::Completed)
    } else {
        None
    };
    let error = (terminal_outcome == Some(SseTerminalOutcome::Failed)).then(|| {
        value.as_ref().map_or_else(
            || ResponseErrorDetails::from_message(None, &String::from_utf8_lossy(data)),
            |value| extract_response_error(Some(value)),
        )
    });
    let value = if terminal_outcome == Some(SseTerminalOutcome::Completed)
        && data != b"[DONE]"
        && !value.as_ref().is_some_and(Value::is_object)
    {
        Some(serde_json::json!({"usage":null}))
    } else {
        value
    };
    SseFrameObservation {
        value,
        terminal_outcome,
        error,
        ..Default::default()
    }
}

enum EventTransport {
    Sse,
    WebSocket { matching_interrupt: bool },
}

fn observe_responses_json(
    value: Value,
    codex: bool,
    transport: EventTransport,
) -> SseFrameObservation {
    let kind = value.get("type").and_then(Value::as_str);
    let Some(terminal) = kind.and_then(|kind| responses_terminal(kind, &value, codex, transport))
    else {
        return SseFrameObservation {
            metadata_only: matches!(kind, Some("response.created" | "response.in_progress"))
                .then_some(value),
            ..Default::default()
        };
    };
    if codex && terminal == SseTerminalOutcome::Completed {
        let Some(response) = value.get("response").filter(|response| !response.is_null()) else {
            return SseFrameObservation::default();
        };
        if CodexCompletion::deserialize(response).is_err() {
            return SseFrameObservation {
                terminal_outcome: Some(SseTerminalOutcome::Failed),
                error: Some(extract_response_error(Some(&value))),
                value: None,
                ..Default::default()
            };
        }
    }
    SseFrameObservation {
        terminal_outcome: Some(terminal),
        error: (terminal == SseTerminalOutcome::Failed)
            .then(|| extract_response_error(Some(&value))),
        value: Some(value),
        ..Default::default()
    }
}

fn responses_terminal(
    kind: &str,
    value: &Value,
    codex: bool,
    transport: EventTransport,
) -> Option<SseTerminalOutcome> {
    let interrupted = matches!(
        transport,
        EventTransport::WebSocket {
            matching_interrupt: true
        }
    ) || codex;
    match kind {
        "response.completed" => Some(SseTerminalOutcome::Completed),
        "response.incomplete"
            if interrupted
                && value
                    .pointer("/response/incomplete_details/reason")
                    .and_then(Value::as_str)
                    == Some("interrupted") =>
        {
            Some(SseTerminalOutcome::Completed)
        }
        "response.failed" | "response.incomplete" => Some(SseTerminalOutcome::Failed),
        "response.cancelled" if !codex => Some(SseTerminalOutcome::Failed),
        "error" if !codex => Some(SseTerminalOutcome::Failed),
        "error" => {
            let code = value.pointer("/error/code").and_then(Value::as_str);
            let failed_status = value
                .get("status")
                .or_else(|| value.get("status_code"))
                .and_then(Value::as_u64)
                .is_some_and(|s| (100..600).contains(&s) && !(200..300).contains(&s));
            ((matches!(transport, EventTransport::WebSocket { .. })
                && (failed_status
                    || matches!(
                        code,
                        Some(
                            WEBSOCKET_CONNECTION_LIMIT_REACHED_CODE
                                | PREVIOUS_RESPONSE_NOT_FOUND_CODE
                        )
                    )))
                || code.is_some_and(codex_statusless_failure))
            .then_some(SseTerminalOutcome::Failed)
        }
        _ => None,
    }
}

// These wire types validate completion, independently of the configured metering parser.
#[derive(Deserialize)]
#[allow(dead_code)]
struct CodexCompletion<'a> {
    id: &'a str,
    usage: Option<CodexCompletionUsage>,
    #[serde(borrow)]
    usage_metadata: Option<CodexUsageMetadata<'a>>,
    end_turn: Option<bool>,
}

#[derive(Deserialize)]
#[allow(dead_code)]
struct CodexUsageMetadata<'a> {
    amount: Option<&'a str>,
    metadata: Option<serde::de::IgnoredAny>,
}

#[derive(Deserialize)]
#[allow(dead_code)]
struct CodexCompletionUsage {
    input_tokens: i64,
    #[serde(default)]
    input_tokens_details: Option<CodexInputTokensDetails>,
    output_tokens: i64,
    #[serde(default)]
    output_tokens_details: Option<CodexOutputTokensDetails>,
    #[serde(default)]
    total_tokens: Option<i64>,
    #[serde(default)]
    codex_rollout_budget_units: Option<serde_json::Number>,
}

#[derive(Deserialize)]
#[allow(dead_code)]
struct CodexInputTokensDetails {
    #[serde(default)]
    cached_tokens: Option<i64>,
    #[serde(default)]
    cache_write_tokens: Option<i64>,
}

#[derive(Deserialize)]
#[allow(dead_code)]
struct CodexOutputTokensDetails {
    #[serde(default)]
    reasoning_tokens: Option<i64>,
}

fn codex_statusless_failure(code: &str) -> bool {
    matches!(
        code,
        "policy_capacity_unavailable"
            | "server_is_overloaded"
            | "insufficient_quota"
            | "credit_balance_exhausted"
            | "usage_not_included"
            | "invalid_prompt"
            | "misalignment_policy_violation"
            | "api_key_spend_limit_exceeded"
            | "project_spend_limit_exceeded"
            | "organization_spend_limit_exceeded"
            | "inference_hook_denied"
            | "context_length_exceeded"
            | "invalid_access_program"
            | "unsupported_access_program"
            | "content_policy_violation"
            | "cyber_policy"
            | "bio_policy"
            | "access_program_not_enabled"
            | "budget_reached"
            | "audio_too_large"
            | "audio_too_short"
            | "invalid_audio"
            | "invalid_audio_data"
            | "invalid_audio_format"
            | "missing_audio_sample_rate"
            | "flex_unavailable"
            | "model_not_found"
    )
}

fn extract_response_error(value: Option<&Value>) -> ResponseErrorDetails {
    let Some(value) = value else {
        return ResponseErrorDetails::default();
    };
    let nested_error = value
        .get("error")
        .filter(|error| !error.is_null())
        .or_else(|| {
            value
                .get("response")
                .and_then(|response| response.get("error"))
                .filter(|error| !error.is_null())
        });
    let code = nested_error
        .and_then(|error| {
            error
                .get("code")
                .and_then(error_scalar)
                .or_else(|| error.get("type").and_then(error_scalar))
        })
        .or_else(|| value.get("code").and_then(error_scalar))
        .and_then(|code| sanitize_error_text(&code, MAX_ERROR_CODE_BYTES, false, false));
    let message = nested_error
        .and_then(|error| match error {
            Value::String(message) => Some(message.as_str()),
            Value::Object(_) => error.get("message").and_then(Value::as_str),
            _ => None,
        })
        .or_else(|| value.get("message").and_then(Value::as_str));
    let summary = render_error_summary(value, message);
    ResponseErrorDetails { code, summary }
}

fn render_error_summary(value: &Value, message: Option<&str>) -> Option<String> {
    if let Value::String(value) = value {
        return sanitize_error_text(value, MAX_ERROR_SUMMARY_BYTES, true, false);
    }

    let mut summary = message
        .and_then(|message| sanitize_error_text(message, MAX_ERROR_SUMMARY_BYTES, true, false))
        .unwrap_or_default();
    if summary.len() < MAX_ERROR_SUMMARY_BYTES && !summary.is_empty() {
        summary.push_str("\n\n");
    }
    let remaining = MAX_ERROR_SUMMARY_BYTES.saturating_sub(summary.len());
    let mut writer = BoundedJsonWriter::new(remaining);
    let result = serde_json::to_writer_pretty(&mut writer, value);
    summary.push_str(&String::from_utf8_lossy(&writer.bytes));
    sanitize_error_text(
        &summary,
        MAX_ERROR_SUMMARY_BYTES,
        true,
        result.is_err() || writer.truncated,
    )
}

struct BoundedJsonWriter {
    bytes: Vec<u8>,
    limit: usize,
    truncated: bool,
}

impl BoundedJsonWriter {
    fn new(limit: usize) -> Self {
        Self {
            bytes: Vec::with_capacity(limit.min(4 * 1_024)),
            limit,
            truncated: false,
        }
    }
}

impl Write for BoundedJsonWriter {
    fn write(&mut self, buffer: &[u8]) -> io::Result<usize> {
        let remaining = self.limit.saturating_sub(self.bytes.len());
        if remaining == 0 {
            self.truncated = !buffer.is_empty();
            return if buffer.is_empty() {
                Ok(0)
            } else {
                Err(io::Error::new(
                    io::ErrorKind::WriteZero,
                    "bounded error detail is full",
                ))
            };
        }
        let copied = remaining.min(buffer.len());
        self.bytes.extend_from_slice(&buffer[..copied]);
        if copied < buffer.len() {
            self.truncated = true;
        }
        Ok(copied)
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

fn error_scalar(value: &Value) -> Option<String> {
    match value {
        Value::String(value) => Some(value.clone()),
        Value::Number(value) => Some(value.to_string()),
        Value::Bool(value) => Some(value.to_string()),
        Value::Null | Value::Array(_) | Value::Object(_) => None,
    }
}

fn sanitize_error_text(
    value: &str,
    maximum_bytes: usize,
    multiline: bool,
    force_truncated: bool,
) -> Option<String> {
    let mut sanitized = String::new();
    let mut previous_was_cr = false;
    let mut truncated = force_truncated;
    for character in value.chars() {
        let character = match character {
            '\r' if multiline => {
                previous_was_cr = true;
                '\n'
            }
            '\n' if multiline && previous_was_cr => {
                previous_was_cr = false;
                continue;
            }
            '\n' | '\t' if multiline => {
                previous_was_cr = false;
                character
            }
            value if value.is_control() => {
                previous_was_cr = false;
                ' '
            }
            value => {
                previous_was_cr = false;
                value
            }
        };
        if sanitized.len().saturating_add(character.len_utf8()) > maximum_bytes {
            truncated = true;
            break;
        }
        sanitized.push(character);
    }
    let trimmed = sanitized.trim();
    if trimmed.is_empty() {
        return None;
    }
    let mut sanitized = trimmed.to_owned();
    if truncated {
        const ELLIPSIS: &str = "…";
        let target = maximum_bytes.saturating_sub(ELLIPSIS.len());
        let mut end = sanitized.len().min(target);
        while !sanitized.is_char_boundary(end) {
            end = end.saturating_sub(1);
        }
        sanitized.truncate(end);
        sanitized.push_str(ELLIPSIS);
    }
    Some(sanitized)
}

fn next_sse_line<'a>(bytes: &'a [u8], cursor: &mut usize) -> Option<&'a [u8]> {
    if *cursor == bytes.len() {
        return None;
    }
    let start = *cursor;
    let mut index = start;
    while index < bytes.len() {
        match bytes[index] {
            b'\r' => {
                *cursor = if bytes.get(index + 1) == Some(&b'\n') {
                    index + 2
                } else {
                    index + 1
                };
                return Some(&bytes[start..index]);
            }
            b'\n' => {
                *cursor = index + 1;
                return Some(&bytes[start..index]);
            }
            _ => index += 1,
        }
    }
    *cursor = bytes.len();
    Some(&bytes[start..])
}

fn sse_field(line: &[u8]) -> Option<(&[u8], &[u8])> {
    if line.first() == Some(&b':') {
        return None;
    }
    let (field, value) = match line.iter().position(|byte| *byte == b':') {
        Some(position) => (&line[..position], &line[position + 1..]),
        None => (line, &[][..]),
    };
    Some((field, value.strip_prefix(b" ").unwrap_or(value)))
}

#[cfg(test)]
mod tests {
    use axum::body::Bytes;

    use super::{ResponseUsage, SseTerminalOutcome, UsageCollector, UsageParserConfig, Value};
    use crate::domain::ApiFormat;
    use ai_gateway_connector_sdk::UsageFormat;

    fn structured_error_detail(summary: &str) -> Value {
        let json = summary
            .split_once("\n\n")
            .map_or(summary, |(_, detail)| detail);
        serde_json::from_str(json)
            .expect("the complete error summary must retain structured detail")
    }

    #[test]
    fn extracts_chat_usage_from_split_nonstreaming_json_without_buffering_body() {
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, false);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, false);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, true);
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
    fn extracts_codex_responses_usage_from_completed_sse_event() {
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, false);
        let terminal = collector.observe_websocket_event(&Bytes::from_static(
            br#"{"type":"response.completed","response":{"usage":{"input_tokens":9,"output_tokens":2,"input_tokens_details":{"cached_tokens":1},"output_tokens_details":{"reasoning_tokens":1}}}}"#,
        ), false);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiImages, false);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, false);
        assert_eq!(
            collector.observe_websocket_event(&Bytes::from_static(
                br#"{"type":"error","status":404,"error":{"code":"previous_response_not_found","message":"Previous response was not found. Retrying the full request."}}"#,
            ), false),
            Some(SseTerminalOutcome::Failed)
        );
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
    fn codex_sse_and_websocket_distinguish_notifications_from_terminals() {
        use crate::domain::{ApiOperation, ConnectorKind};
        for websocket in [false, true] {
            let operation = if websocket {
                ApiOperation::ResponsesWebSocket
            } else {
                ApiOperation::Responses
            };
            for (kind, error, reason, expected) in [
                ("response.failed", None, None, SseTerminalOutcome::Failed),
                (
                    "response.incomplete",
                    None,
                    Some("content_filter"),
                    SseTerminalOutcome::Failed,
                ),
                (
                    "response.incomplete",
                    None,
                    Some("max_output_tokens"),
                    SseTerminalOutcome::Failed,
                ),
                (
                    "response.incomplete",
                    None,
                    Some("interrupted"),
                    SseTerminalOutcome::Completed,
                ),
                (
                    "response.completed",
                    None,
                    None,
                    SseTerminalOutcome::Completed,
                ),
                (
                    "error",
                    Some("api_key_spend_limit_exceeded"),
                    None,
                    SseTerminalOutcome::Failed,
                ),
                (
                    "error",
                    Some("policy_capacity_unavailable"),
                    None,
                    SseTerminalOutcome::Failed,
                ),
            ] {
                let mut usage = UsageCollector::for_route(operation, ConnectorKind::CodexOauth);
                usage.set_parser(UsageParserConfig::for_operation(operation));
                usage.reset(!websocket);
                let mut observe = |value: Value| {
                    if websocket {
                        usage.observe_websocket_event(&Bytes::from(value.to_string()), false)
                    } else {
                        usage.observe(&Bytes::from(format!("data: {value}\n\n")));
                        usage.sse_terminal_outcome()
                    }
                };
                assert_eq!(
                    observe(
                        serde_json::json!({"type":"error","error":{"code":"new_notification"}})
                    ),
                    None
                );
                assert_eq!(
                    observe(serde_json::json!({"type":"response.cancelled"})),
                    None
                );
                let mut event = serde_json::json!({"type":kind,"response":{"id":"r","incomplete_details":{"reason":reason},"usage":{"input_tokens":4,"output_tokens":3,"total_tokens":7}}});
                if let Some(code) = error {
                    event["error"] = serde_json::json!({"code":code});
                }
                assert_eq!(observe(event), Some(expected));
                assert_eq!(usage.latest().unwrap().input_tokens, 4);
                assert_eq!(
                    usage.error_details().is_some(),
                    expected == SseTerminalOutcome::Failed
                );
            }
        }
    }

    #[test]
    fn codex_wrapped_websocket_failures_remain_terminal_without_known_provider_code() {
        use crate::domain::{ApiOperation, ConnectorKind};
        for fields in [
            r#""status":429"#,
            r#""status_code":404"#,
            r#""error":{"code":"websocket_connection_limit_reached"}"#,
            r#""error":{"code":"previous_response_not_found"}"#,
        ] {
            let mut collector = UsageCollector::for_route(
                ApiOperation::ResponsesWebSocket,
                ConnectorKind::CodexOauth,
            );
            assert_eq!(
                collector.observe_websocket_event(
                    &Bytes::from(format!(r#"{{"type":"error",{fields}}}"#)),
                    false
                ),
                Some(SseTerminalOutcome::Failed)
            );
        }
    }

    #[test]
    fn general_websocket_completes_interrupted_response_only_for_matching_interrupt() {
        let event = Bytes::from_static(br#"{"type":"response.incomplete","response":{"id":"r","incomplete_details":{"reason":"interrupted"}}}"#);
        for (matching_interrupt, expected) in [
            (false, SseTerminalOutcome::Failed),
            (true, SseTerminalOutcome::Completed),
        ] {
            let mut usage = UsageCollector::new(ApiFormat::OpenAiResponses, false);
            assert_eq!(
                usage.observe_websocket_event(&event, matching_interrupt),
                Some(expected)
            );
        }
    }

    #[test]
    fn codex_completion_requires_a_response_with_an_id() {
        use crate::domain::{ApiOperation, ConnectorKind};
        for (event, expected) in [
            (r#"{"type":"response.completed"}"#, None),
            (
                r#"{"type":"response.completed","response":{}}"#,
                Some(SseTerminalOutcome::Failed),
            ),
            (
                r#"{"type":"response.incomplete","response":{"incomplete_details":{"reason":"interrupted"}}}"#,
                Some(SseTerminalOutcome::Failed),
            ),
            (
                r#"{"type":"response.completed","response":{"id":"r"}}"#,
                Some(SseTerminalOutcome::Completed),
            ),
        ] {
            let mut collector =
                UsageCollector::for_route(ApiOperation::Responses, ConnectorKind::CodexOauth);
            collector.reset(true);
            collector.observe(&Bytes::from(format!("data: {event}\n\n")));
            assert_eq!(collector.sse_terminal_outcome(), expected);
            assert!(collector.latest().is_none());
        }
    }

    #[test]
    fn codex_terminal_validates_completion_fields_independently_of_metering() {
        use serde_json::json;
        let usage = json!({"input_tokens":3,"output_tokens":1,"total_tokens":4});
        for kind in ["response.completed", "response.incomplete"] {
            for (fields, expected) in [
                (
                    json!({"usage":null,"end_turn":null}),
                    SseTerminalOutcome::Completed,
                ),
                (
                    json!({"usage":usage,"end_turn":false,"usage_metadata":{"amount":"0.1","metadata":[2]}}),
                    SseTerminalOutcome::Completed,
                ),
                (
                    json!({"usage":{"input_tokens":3,"output_tokens":1}}),
                    SseTerminalOutcome::Completed,
                ),
                (
                    json!({"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":null,"input_tokens_details":{"cached_tokens":null,"cache_write_tokens":null},"output_tokens_details":{"reasoning_tokens":null}}}),
                    SseTerminalOutcome::Completed,
                ),
                (
                    json!({"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":"4"}}),
                    SseTerminalOutcome::Failed,
                ),
                (
                    json!({"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4,"input_tokens_details":{}}}),
                    SseTerminalOutcome::Completed,
                ),
                (
                    json!({"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4,"output_tokens_details":{"reasoning_tokens":false}}}),
                    SseTerminalOutcome::Failed,
                ),
                (
                    json!({"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4,"codex_rollout_budget_units":"1"}}),
                    SseTerminalOutcome::Failed,
                ),
                (json!({"end_turn":"false"}), SseTerminalOutcome::Failed),
                (
                    json!({"usage_metadata":{"amount":0.1}}),
                    SseTerminalOutcome::Failed,
                ),
            ] {
                let mut response = fields;
                response["id"] = json!("r");
                response["incomplete_details"] = json!({"reason":"interrupted"});
                let event = json!({"type":kind,"response":response});
                let observation =
                    super::observe_responses_json(event.clone(), true, super::EventTransport::Sse);
                assert_eq!(observation.terminal_outcome, Some(expected), "{event}");
                assert_eq!(
                    observation.value.is_some(),
                    expected == SseTerminalOutcome::Completed
                );
            }
        }
    }

    #[test]
    fn ignored_codex_notifications_never_supply_billable_usage() {
        use crate::domain::{ApiOperation, ConnectorKind};
        for websocket in [false, true] {
            let mut collector = UsageCollector::for_route(
                if websocket {
                    ApiOperation::ResponsesWebSocket
                } else {
                    ApiOperation::Responses
                },
                ConnectorKind::CodexOauth,
            );
            collector.reset(!websocket);
            for event in [
                r#"{"type":"response.cancelled","response":{"usage":{"input_tokens":88,"output_tokens":11,"total_tokens":99}}}"#,
                r#"{"type":"error","error":{"code":"future_notification"},"usage":{"input_tokens":88,"output_tokens":11,"total_tokens":99}}"#,
                r#"{"type":"response.completed","response":{"id":"final"}}"#,
            ] {
                if websocket {
                    collector.observe_websocket_event(&Bytes::from_static(event.as_bytes()), false);
                } else {
                    collector.observe(&Bytes::from(format!("data: {event}\n\n")));
                }
                assert_eq!(collector.latest(), None);
            }
            assert_eq!(
                collector.sse_terminal_outcome(),
                Some(SseTerminalOutcome::Completed)
            );
        }
    }

    #[test]
    fn malformed_oversized_sse_frame_is_skipped_until_its_blank_line() {
        let oversized = Bytes::from(format!(
            "data: {{\"delta\":\"{}",
            "x".repeat(super::MAX_SSE_FRAME_BYTES)
        ));
        let terminal = br#"data: {"type":"response.completed","response":{"id":"r","usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}}"#;
        for ending in [b"\r\n".as_slice(), b"\r", b"\n"] {
            let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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
    fn done_sentinel_is_not_a_codex_responses_terminal() {
        use crate::domain::{ApiOperation, ConnectorKind};
        for (connector, outcome) in [
            (ConnectorKind::CodexOauth, None),
            (
                ConnectorKind::OpenAiCompatible,
                Some(SseTerminalOutcome::Completed),
            ),
        ] {
            let mut usage = UsageCollector::for_route(ApiOperation::Responses, connector);
            usage.reset(true);
            usage.observe(&Bytes::from_static(b"data: [DONE]\n\n"));
            assert_eq!(usage.sse_terminal_outcome(), outcome);
        }
    }

    #[test]
    fn recognizes_done_sentinel_split_across_chunks() {
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, true);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
        collector.observe(&Bytes::from_static(b"event: err"));
        assert_eq!(collector.sse_terminal_outcome(), None);
        collector.observe(&Bytes::from_static(
            b"or\r\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"failed\",\"param\":null,\"sequence_number\":3}\r\n\r\n",
        ));
        assert_eq!(
            collector.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Failed)
        );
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, true);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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
        assert!(error.summary.as_ref().unwrap().len() <= super::MAX_ERROR_SUMMARY_BYTES);
    }

    #[test]
    fn captures_complete_nonstreaming_json_error_details() {
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, false);
        collector.capture_error_body();
        collector.observe(&Bytes::from_static(
            br#"{"error":{"message":"quota exhausted","type":"rate_limit_error","#,
        ));
        collector.observe(&Bytes::from_static(
            br#""param":"organization","code":"insufficient_quota"},"request_id":"req_123"}"#,
        ));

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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, false);
        collector.capture_error_body();
        collector.observe(&Bytes::from("failure ".repeat(4_096)));

        let error = collector.error_details().unwrap();
        assert_eq!(error.code, None);
        let summary = error.summary.unwrap();
        assert!(summary.starts_with("failure failure"));
        assert!(summary.ends_with('…'));
        assert!(summary.len() <= super::MAX_ERROR_SUMMARY_BYTES);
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
            ResponseUsage::from_value(ApiFormat::OpenAiChatCompletions, &value),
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, true);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, true);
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
            ResponseUsage::from_value(ApiFormat::OpenAiResponses, &value),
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
        let mut response_collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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

        let mut message_collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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
                let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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
            let mut usage = UsageCollector::with_parser(
                format,
                false,
                UsageParserConfig::General(UsageFormat::AnthropicMessages),
            );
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
        let parser = UsageParserConfig::General(UsageFormat::AnthropicMessages);
        let mut first =
            UsageCollector::with_parser(ApiFormat::OpenAiResponses, true, parser.clone());
        let mut second = UsageCollector::with_parser(ApiFormat::OpenAiResponses, true, parser);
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
        first.reset(false);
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
        let mut usage = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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
            let mut usage = UsageCollector::new(ApiFormat::OpenAiResponses, true);
            usage.observe(&Bytes::from_static(
                b"data: {\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}\n\n",
            ));
            usage.observe(&Bytes::from(format!(
                "event: response.completed\ndata: {{\"response\":{{\"usage\":{invalid}}}}}\n\n"
            )));
            assert!(usage.latest().is_none(), "{invalid:.20}");
            let mut usage = UsageCollector::new(ApiFormat::OpenAiResponses, false);
            usage.observe(&Bytes::from_static(
                br#"{"usage":{"input_tokens":5,"output_tokens":2},"#,
            ));
            usage.observe(&Bytes::from(format!("\"usage\":{invalid}}}")));
            assert!(usage.latest().is_none(), "{invalid:.20}");
        }
        // Non-streaming JSON TopLevelUsageScanner still drops usage objects above 2 MiB.
        let oversized = format!(
            "{{\"input_tokens\":5,\"output_tokens\":2,\"padding\":\"{}\"}}",
            "x".repeat(super::MAX_USAGE_OBJECT_BYTES)
        );
        let mut usage = UsageCollector::new(ApiFormat::OpenAiResponses, false);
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
        let mut json_collector = UsageCollector::new(ApiFormat::OpenAiResponses, false);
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
        let mut sse_collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
        sse_collector.observe(&Bytes::from(format!(
            "event: response.completed\ndata: {sse_payload}\n\n"
        )));
        assert_eq!(sse_collector.latest(), Some(expected));

        // WebSocket
        let mut ws_collector = UsageCollector::new(ApiFormat::OpenAiResponses, false);
        ws_collector.observe_websocket_event(&Bytes::from(sse_payload), false);
        assert_eq!(ws_collector.latest(), Some(expected));
    }

    #[test]
    fn malformed_or_truncated_usage_cannot_reuse_earlier_counts() {
        for invalid in [r#"{"input_tokens":}"#, r#"{"input_tokens":5"#] {
            let mut usage = UsageCollector::new(ApiFormat::OpenAiResponses, false);
            usage.observe(&Bytes::from_static(
                br#"{"usage":{"input_tokens":5,"output_tokens":2},"#,
            ));
            usage.observe(&Bytes::from(format!("\"usage\":{invalid}")));
            usage.finalize();
            assert!(usage.latest().is_none());
        }
        for data in [b"{invalid".as_slice(), b"[]", br#""invalid""#] {
            let mut usage = UsageCollector::new(ApiFormat::OpenAiResponses, true);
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
        let mut usage = UsageCollector::new(ApiFormat::OpenAiChatCompletions, true);
        usage.observe(&Bytes::from_static(b"data: {\"choices\":[{\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\n"));
        assert!(usage.latest().is_some());
        usage.observe(&Bytes::from_static(b"data: {\"usage\":null}\n\n"));
        usage.observe(&Bytes::from_static(b"data: [DONE]\n\n"));
        assert!(usage.latest().is_none());
    }

    #[test]
    fn malformed_anthropic_components_remain_unknown_until_replaced() {
        let mut usage = UsageCollector::with_parser(
            ApiFormat::OpenAiResponses,
            true,
            UsageParserConfig::General(UsageFormat::AnthropicMessages),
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
                "x".repeat(super::MAX_USAGE_OBJECT_BYTES)
            ),
        ] {
            let mut usage = UsageCollector::with_parser(
                ApiFormat::OpenAiResponses,
                true,
                UsageParserConfig::General(UsageFormat::AnthropicMessages),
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

        let mut json_collector = UsageCollector::with_parser(
            ApiFormat::OpenAiResponses,
            false,
            UsageParserConfig::General(UsageFormat::AnthropicMessages),
        );
        json_collector.observe(&Bytes::from(
            serde_json::json!({ "usage": usage_json }).to_string(),
        ));
        assert_eq!(json_collector.latest(), Some(expected));

        let mut sse_collector = UsageCollector::with_parser(
            ApiFormat::OpenAiResponses,
            true,
            UsageParserConfig::General(UsageFormat::AnthropicMessages),
        );
        sse_collector.observe(&Bytes::from(format!(
            "data: {}\n\n",
            serde_json::json!({ "usage": usage_json })
        )));
        assert_eq!(sse_collector.latest(), Some(expected));
    }

    #[test]
    fn oversized_responses_event_projects_the_model_after_output() {
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
        collector.observe(&Bytes::from_static(
            br#"data: {"type":"response.completed","response":{"output":[{"text":""#,
        ));
        collector.observe(&Bytes::from(vec![b'x'; super::MAX_SSE_FRAME_BYTES]));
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, true);
        collector.observe(&Bytes::from_static(
            b"data: {\"id\":\"cmpl_1\",\"choices\":[],\"usage\":{\"prompt_tokens\":42,\"completion_tokens\":17}}\n\n",
        ));
        assert_eq!(collector.latest().unwrap().input_tokens, 42);
        assert_eq!(collector.latest().unwrap().output_tokens, 17);

        let oversized = Bytes::from(format!(
            "data: {{\"id\":\"cmpl_1\",\"choices\":[{{\"delta\":{{\"content\":\"{}\"}}}}],\"model\":\"chat-snapshot\",\"service_tier\":\"priority\",\"usage\":null}}\n\n",
            "x".repeat(super::MAX_SSE_FRAME_BYTES)
        ));
        collector.observe(&oversized);
        assert!(collector.oversized_sse_frame());
        assert_eq!(collector.observed_response_model(), Some("chat-snapshot"));
        assert_eq!(collector.observed_service_tier(), None);
        assert_eq!(collector.latest().unwrap().input_tokens, 42);
        assert_eq!(collector.latest().unwrap().output_tokens, 17);
    }

    #[cfg(target_os = "linux")]
    fn usage_plugin(
        result: &str,
        output_body: bool,
    ) -> (
        tempfile::TempDir,
        std::sync::Arc<ai_gateway_connector_host::Plugin>,
    ) {
        use sha2::{Digest, Sha256};
        use std::os::unix::fs::PermissionsExt;
        let root = std::path::PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let target_dir = std::env::current_exe()
            .unwrap()
            .parent()
            .unwrap()
            .to_path_buf();
        let directory = tempfile::tempdir_in(&target_dir).unwrap();
        let path = directory.path().join("usage.so");
        let descriptor = r#","usage":{"parser":"plugin","interface":"fixture.anthropic/v1"}"#;
        let mut command = std::process::Command::new("cc");
        command.args([
            "-shared",
            "-fPIC",
            "-Wall",
            "-Wextra",
            "-Werror",
            "-DFIXTURE_RESPONSE_ADAPTER",
            "-DFIXTURE_DESCRIPTOR_MODE=10",
            "-DFIXTURE_USAGE_PARSE",
        ]);
        command.arg(format!("-DFIXTURE_USAGE_DESCRIPTOR={descriptor:?}"));
        command.arg(format!("-DFIXTURE_USAGE_RESULT={result:?}"));
        if output_body {
            command.arg("-DFIXTURE_USAGE_OUTPUT_BODY");
        }
        let output = command
            .arg(root.join("crates/connector-sdk/tests/fixture.c"))
            .arg("-o")
            .arg(&path)
            .output()
            .unwrap();
        assert!(
            output.status.success(),
            "{}",
            String::from_utf8_lossy(&output.stderr)
        );
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o444)).unwrap();
        let digest = Sha256::digest(std::fs::read(&path).unwrap())
            .iter()
            .map(|byte| format!("{byte:02x}"))
            .collect::<String>();
        let plugin = ai_gateway_connector_host::Plugin::load(&path, &digest, "fixture").unwrap();
        (directory, plugin)
    }

    #[test]
    #[cfg(target_os = "linux")]
    fn native_usage_parser_receives_only_bounded_raw_usage_in_every_protocol() {
        let (_directory, plugin) = usage_plugin(
            r#"{"usage":{"input_tokens":5,"cached_input_tokens":3,"cache_write_tokens":0,"output_tokens":2,"reasoning_tokens":0}}"#,
            false,
        );
        let parser = UsageParserConfig::for_plugin(&plugin, crate::domain::ApiOperation::Responses);
        let raw = r#"{"id":"must-not-reach-parser","output":[{"text":"must-not-reach-parser"}],"usage":{"input_tokens":2,"cache_read_input_tokens":3,"output_tokens":2}}"#;
        for sse in [false, true] {
            let mut usage =
                UsageCollector::with_parser(ApiFormat::OpenAiResponses, sse, parser.clone());
            let bytes = if sse {
                format!("event: response.completed\ndata: {{\"response\":{raw}}}\n\n")
            } else {
                raw.into()
            };
            usage.observe(&Bytes::from(bytes));
            assert_eq!(usage.latest().unwrap().input_tokens, 5);
            assert_eq!(usage.latest().unwrap().cached_input_tokens, 3);
        }
        let mut usage =
            UsageCollector::with_parser(ApiFormat::OpenAiResponses, false, parser.clone());
        usage.observe_websocket_event(
            &Bytes::from(format!(
                "{{\"type\":\"response.completed\",\"response\":{raw}}}"
            )),
            false,
        );
        assert_eq!(usage.latest().unwrap().input_tokens, 5);
        usage.reset(true);
        usage.observe(&Bytes::from(format!(
            "data: {{\"usage\":{{\"input_tokens\":2,\"output_tokens\":2,\"padding\":\"{}\"}}}}\n\n",
            "x".repeat(super::MAX_USAGE_OBJECT_BYTES)
        )));
        assert!(usage.latest().is_none());
    }

    #[test]
    #[cfg(target_os = "linux")]
    fn native_usage_parser_errors_never_fall_back_to_openai_usage() {
        for (result, output_body) in [
            (r#"{"usage":null}"#, false),
            (r#"{}"#, false),
            (
                r#"{"usage":{"input_tokens":1,"cached_input_tokens":9,"cache_write_tokens":0,"output_tokens":2,"reasoning_tokens":0}}"#,
                false,
            ),
            (
                r#"{"usage":{"input_tokens":5,"cached_input_tokens":3,"cache_write_tokens":0,"output_tokens":2,"reasoning_tokens":0},"cost_amount":0}"#,
                false,
            ),
            (
                r#"{"usage":{"input_tokens":5,"cached_input_tokens":3,"cache_write_tokens":0,"output_tokens":2,"reasoning_tokens":0}}"#,
                true,
            ),
        ] {
            let (_directory, plugin) = usage_plugin(result, output_body);
            let mut usage = UsageCollector::with_parser(
                ApiFormat::OpenAiResponses,
                false,
                UsageParserConfig::for_plugin(&plugin, crate::domain::ApiOperation::Responses),
            );
            usage.observe(&Bytes::from_static(br#"{"usage":{"input_tokens":5,"output_tokens":2,"input_tokens_details":{"cached_tokens":3}}}"#));
            assert!(usage.latest().is_none(), "{result}");
        }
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
            let mut collector = UsageCollector::new(format, false);
            for byte in json.as_bytes().chunks(1) {
                collector.observe(&Bytes::copy_from_slice(byte));
            }
            collector.finalize();
            assert_eq!(collector.observed_response_model(), Some(expected));
            collector.reset(false);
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
                let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, sse);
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
        let mut collector = UsageCollector::new(ApiFormat::OpenAiResponses, false);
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
        let mut chat = UsageCollector::new(ApiFormat::OpenAiChatCompletions, true);
        chat.observe(&Bytes::from_static(b"data: {\"model\":\"provider-1\"}\n\ndata: {\"model\":null}\n\ndata: [DONE]\n\ndata: {\"model\":\"late\"}\n\n"));
        assert_eq!(chat.observed_response_model(), Some("provider-1"));
        let mut messages = UsageCollector::new(ApiFormat::OpenAiResponses, true);
        messages.observe(&Bytes::from_static(
            br#"data: {"type":"message_start","message":{"model":"msg-1"}}"#,
        ));
        messages.finalize();
        assert_eq!(messages.observed_response_model(), Some("msg-1"));
    }

    #[test]
    fn observes_service_tier_across_json_sse_and_websocket_events() {
        let mut json_collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, false);
        json_collector.observe(&Bytes::from_static(
            br#"{"id":"cmpl_1","service_tier":"  Priority ","usage":{"prompt_tokens":4,"completion_tokens":2}}"#,
        ));
        assert_eq!(json_collector.observed_service_tier(), Some("priority"));
        assert_eq!(json_collector.latest().unwrap().input_tokens, 4);

        let mut sse_collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
        sse_collector.observe(&Bytes::from_static(
            b"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"resp-model\",\"service_tier\":\"default\",\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\n",
        ));
        assert_eq!(sse_collector.observed_response_model(), Some("resp-model"));
        assert_eq!(sse_collector.observed_service_tier(), Some("default"));
        assert_eq!(sse_collector.latest().unwrap().input_tokens, 5);

        let mut ws_collector = UsageCollector::new(ApiFormat::OpenAiResponses, false);
        let outcome = ws_collector.observe_websocket_event(
            &Bytes::from_static(
                br#"{"type":"response.completed","response":{"id":"resp_2","service_tier":"ultrafast","usage":{"input_tokens":7,"output_tokens":4}}}"#,
            ),
            false,
        );
        assert_eq!(outcome, Some(SseTerminalOutcome::Completed));
        assert_eq!(ws_collector.observed_service_tier(), Some("ultrafast"));
        assert_eq!(ws_collector.latest().unwrap().output_tokens, 4);
    }

    #[test]
    fn ignores_auto_service_tier_across_json_sse_websocket_and_codex_sse() {
        use crate::domain::{ApiOperation, ConnectorKind};

        let mut json_collector = UsageCollector::new(ApiFormat::OpenAiChatCompletions, false);
        json_collector.observe(&Bytes::from_static(
            br#"{"id":"cmpl_auto","service_tier":"auto","usage":{"prompt_tokens":4,"completion_tokens":2}}"#,
        ));
        assert_eq!(json_collector.observed_service_tier(), None);

        let mut sse_collector = UsageCollector::new(ApiFormat::OpenAiResponses, true);
        sse_collector.observe(&Bytes::from_static(
            b"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_auto\",\"service_tier\":\" AUTO \",\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\n",
        ));
        assert_eq!(sse_collector.observed_service_tier(), None);

        let mut ws_collector = UsageCollector::new(ApiFormat::OpenAiResponses, false);
        assert_eq!(
            ws_collector.observe_websocket_event(
                &Bytes::from_static(
                    br#"{"type":"response.completed","response":{"id":"resp_ws_auto","service_tier":"auto","usage":{"input_tokens":7,"output_tokens":4}}}"#,
                ),
                false,
            ),
            Some(SseTerminalOutcome::Completed)
        );
        assert_eq!(ws_collector.observed_service_tier(), None);

        let mut codex_sse =
            UsageCollector::for_route(ApiOperation::Responses, ConnectorKind::CodexOauth);
        codex_sse.reset(true);
        codex_sse.observe(&Bytes::from_static(
            b"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_codex\",\"service_tier\":\"auto\"}}\n\n",
        ));
        codex_sse.observe(&Bytes::from_static(
            b"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_codex\",\"service_tier\":\"auto\",\"usage\":{\"input_tokens\":6,\"output_tokens\":2,\"total_tokens\":8}}}\n\n",
        ));
        assert_eq!(
            codex_sse.sse_terminal_outcome(),
            Some(SseTerminalOutcome::Completed)
        );
        assert_eq!(codex_sse.observed_service_tier(), None);
    }

    #[test]
    fn codex_sse_and_websocket_extract_early_metadata_and_allow_terminal_override() {
        use crate::domain::{ApiOperation, ConnectorKind};

        for (websocket, nonterminal_kind, completed_tier, expected_tier, final_model) in [
            (false, "response.created", None, "priority", None),
            (
                false,
                "response.in_progress",
                Some("auto"),
                "priority",
                Some("snapshot-A"),
            ),
            (false, "response.created", Some("default"), "default", None),
            (
                true,
                "response.created",
                None,
                "priority",
                Some("snapshot-B"),
            ),
            (true, "response.in_progress", Some("auto"), "priority", None),
            (
                true,
                "response.created",
                Some("ultrafast"),
                "ultrafast",
                None,
            ),
        ] {
            let operation = if websocket {
                ApiOperation::ResponsesWebSocket
            } else {
                ApiOperation::Responses
            };
            let mut collector = UsageCollector::for_route(operation, ConnectorKind::CodexOauth);
            collector.reset(!websocket);

            let nonterminal = serde_json::json!({
                "type": nonterminal_kind,
                "response": {
                    "id": "resp_1",
                    "model": "created-model",
                    "service_tier": "priority",
                    "usage": {"input_tokens": 999, "output_tokens": 999}
                }
            });
            if websocket {
                assert_eq!(
                    collector.observe_websocket_event(&Bytes::from(nonterminal.to_string()), false),
                    None
                );
            } else {
                collector.observe(&Bytes::from(format!("data: {nonterminal}\n\n")));
                assert_eq!(collector.sse_terminal_outcome(), None);
            }
            assert_eq!(collector.observed_service_tier(), Some("priority"));
            assert_eq!(collector.observed_response_model(), Some("created-model"));
            assert_eq!(collector.latest(), None);
            assert_eq!(collector.error_details(), None);

            let mut completed_response = serde_json::json!({
                "id": "resp_1",
                "usage": {"input_tokens": 10, "output_tokens": 4, "total_tokens": 14}
            });
            if let Some(tier) = completed_tier {
                completed_response["service_tier"] = serde_json::json!(tier);
            }
            if let Some(model) = final_model {
                completed_response["model"] = serde_json::json!(model);
            }
            let completed = serde_json::json!({
                "type": "response.completed",
                "response": completed_response,
            });
            if websocket {
                assert_eq!(
                    collector.observe_websocket_event(&Bytes::from(completed.to_string()), false),
                    Some(SseTerminalOutcome::Completed)
                );
            } else {
                collector.observe(&Bytes::from(format!("data: {completed}\n\n")));
                assert_eq!(
                    collector.sse_terminal_outcome(),
                    Some(SseTerminalOutcome::Completed)
                );
            }
            assert_eq!(collector.observed_service_tier(), Some(expected_tier));
            assert_eq!(
                collector.observed_response_model(),
                Some(final_model.unwrap_or("created-model"))
            );
            assert_eq!(collector.latest().unwrap().input_tokens, 10);
            assert_eq!(collector.latest().unwrap().output_tokens, 4);
        }
    }

    #[test]
    fn extracts_anthropic_usage_and_message_usage_service_tier_in_json_and_sse() {
        let parser = UsageParserConfig::General(UsageFormat::AnthropicMessages);

        // Non-streaming JSON: /usage/service_tier
        let mut json_collector =
            UsageCollector::with_parser(ApiFormat::OpenAiResponses, false, parser.clone());
        json_collector.observe(&Bytes::from_static(
            br#"{"id":"msg_1","usage":{"input_tokens":12,"output_tokens":5,"service_tier":"priority"}}"#,
        ));
        assert_eq!(json_collector.observed_service_tier(), Some("priority"));
        assert_eq!(json_collector.latest().unwrap().input_tokens, 12);

        // Non-streaming JSON: top-level service_tier takes precedence over /usage/service_tier
        let mut top_precedence =
            UsageCollector::with_parser(ApiFormat::OpenAiResponses, false, parser.clone());
        top_precedence.observe(&Bytes::from_static(
            br#"{"id":"msg_2","service_tier":"ultrafast","usage":{"input_tokens":12,"output_tokens":5,"service_tier":"standard"}}"#,
        ));
        assert_eq!(top_precedence.observed_service_tier(), Some("ultrafast"));

        // SSE: /message/usage/service_tier on message_start, then /usage/service_tier on message_delta
        let mut sse_collector =
            UsageCollector::with_parser(ApiFormat::OpenAiResponses, true, parser);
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
