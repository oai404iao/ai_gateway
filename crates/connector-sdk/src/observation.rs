//! Per-attempt upstream facts. Observers cannot change the bytes being forwarded.
use crate::{
    CanonicalUsage, GeneralJsonScanner, GeneralUsageObserver, InterruptControl, JsonField,
    MAX_MODEL_CHARS, MAX_USAGE_BYTES, UsageFormat, WebSocketEvent, is_terminal_usage_event,
    take_general_usage,
};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::io::{self, Write};
mod oversized_sse;
use oversized_sse::SseProjection;

#[derive(Clone, Copy, Debug, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum ObservationWire {
    Json,
    Sse,
    WebSocket,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ObserverStart {
    pub operation: String,
    pub interface: String,
    pub wire: ObservationWire,
    pub status: u16,
    pub capture_diagnostics: bool,
}

#[derive(Clone, Copy, Debug)]
pub enum ObservationInput<'a> {
    Bytes(&'a [u8]),
    WebSocket(&'a [u8]),
    Eof,
}

pub trait ResponseObserver: Send + 'static {
    /// Return a snapshot, or `None` if unchanged. For WS, `None` also means
    /// a parsed message with no identity, controls or terminal signal.
    fn push(&mut self, input: ObservationInput<'_>) -> Option<&Observation>;
}

#[derive(Clone, Copy, Debug, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum TerminalOutcome {
    Completed,
    Failed,
    Interrupted,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct Observation {
    pub model: Option<String>,
    pub service_tier: Option<String>,
    pub usage: Option<CanonicalUsage>,
    pub usage_clamped: bool,
    pub usage_invalid: bool,
    pub oversized_sse_frame: bool,
    pub error: Option<ResponseErrorDetails>,
    pub terminal: Option<TerminalOutcome>,
    pub websocket: Option<WebSocketEvent>,
    pub missing_terminal: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub raw_usage: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub terminal_frame: Option<String>,
}

impl Observation {
    #[must_use]
    pub fn validate(&self) -> bool {
        self.model
            .as_deref()
            .is_none_or(|v| valid_response_model(v) == Some(v))
            && self
                .service_tier
                .as_deref()
                .is_none_or(|v| normalize_observed_service_tier(v).as_deref() == Some(v))
            && self
                .usage
                .as_ref()
                .is_none_or(|usage| !self.usage_invalid && usage.validate())
            && self.error.as_ref().is_none_or(|e| {
                e.code.as_deref().is_none_or(|s| {
                    s.len() <= MAX_ERROR_CODE_BYTES && !s.chars().any(char::is_control)
                }) && e.summary.as_deref().is_none_or(|s| {
                    s.len() <= MAX_ERROR_SUMMARY_BYTES
                        && !s
                            .chars()
                            .any(|c| c.is_control() && !matches!(c, '\t' | '\n'))
                })
            })
            && self.websocket.as_ref().is_none_or(|e| {
                e.validate()
                    && (self.terminal.is_none()
                        || (e.parsed && !e.created && !e.metadata_only && e.control.is_none()))
            })
            && self
                .terminal_frame
                .as_ref()
                .is_none_or(|s| s.len() <= 64 * 1024)
            && !(self.missing_terminal && self.terminal.is_some())
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum EventDisposition {
    Ignore,
    Metadata,
    Progress,
    Complete,
    Failed,
    Invalid,
    Interrupted,
}
type Classifier = fn(&Value, ObservationWire) -> EventDisposition;
type ProjectionKeys = &'static [(&'static str, &'static str)];
const MAX_SSE_FRAME_BYTES: usize = 8 * 1024 * 1024;
const MAX_ERROR_CODE_BYTES: usize = 100;
const MAX_ERROR_SUMMARY_BYTES: usize = 16 * 1024;

// Unknown keys must go through classification. A delta can carry accounting
// fields or a response identity in addition to its text.
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct TextDelta<'a> {
    #[serde(rename = "type")]
    kind: &'a str,
    #[serde(rename = "delta", borrow)]
    _delta: std::borrow::Cow<'a, str>,
    #[serde(rename = "item_id")]
    _item_id: Option<&'a str>,
    #[serde(rename = "output_index")]
    _output_index: Option<u64>,
    #[serde(rename = "content_index")]
    _content_index: Option<u64>,
    #[serde(rename = "sequence_number")]
    _sequence_number: Option<u64>,
    #[serde(rename = "obfuscation")]
    _obfuscation: Option<&'a str>,
}

fn is_text_delta(bytes: &[u8]) -> bool {
    serde_json::from_slice::<TextDelta<'_>>(bytes)
        .is_ok_and(|v| v.kind == "response.output_text.delta")
}

pub struct GeneralObserver {
    format: UsageFormat,
    wire: ObservationWire,
    require_terminal: bool,
    classifier: Option<Classifier>,
    text_deltas: bool,
    controls: Option<fn(&str) -> Option<InterruptControl>>,
    parser: GeneralUsageObserver,
    mode: CollectorMode,
    facts: Observation,
    terminal_usage_seen: bool,
    capture_diagnostics: bool,
    error_body: Option<ErrorBodyCapture>,
    changed: bool,
}

enum CollectorMode {
    Json(GeneralJsonScanner),
    WebSocket(ProjectionKeys),
    Sse(SseUsageScanner),
}

impl GeneralObserver {
    pub fn new(format: UsageFormat, start: ObserverStart) -> Self {
        let sse = start.wire == ObservationWire::Sse;
        let success = (200..300).contains(&start.status);
        Self {
            format,
            wire: start.wire,
            require_terminal: success
                && sse
                && matches!(
                    format,
                    UsageFormat::OpenAiResponses | UsageFormat::AnthropicMessages
                ),
            classifier: None,
            controls: None,
            text_deltas: format == UsageFormat::OpenAiResponses,
            parser: GeneralUsageObserver::new(format),
            mode: if sse {
                CollectorMode::Sse(SseUsageScanner {
                    text_deltas: format == UsageFormat::OpenAiResponses,
                    capture_terminal: start.capture_diagnostics,
                    ..Default::default()
                })
            } else if start.wire == ObservationWire::WebSocket {
                CollectorMode::WebSocket(&[])
            } else {
                CollectorMode::Json(GeneralJsonScanner::default())
            },
            facts: Observation::default(),
            terminal_usage_seen: false,
            capture_diagnostics: start.capture_diagnostics,
            error_body: (!success && start.wire == ObservationWire::Json)
                .then(ErrorBodyCapture::default),
            changed: false,
        }
    }
    #[must_use]
    pub fn with_classifier(mut self, classify: Classifier) -> Self {
        self.classifier = Some(classify);
        self.text_deltas = false;
        if let CollectorMode::Sse(scanner) = &mut self.mode {
            scanner.text_deltas = false;
        }
        self
    }
    /// Opt a custom classifier into ignoring plain Responses text updates.
    #[must_use]
    pub fn with_text_deltas(mut self) -> Self {
        self.text_deltas = true;
        if let CollectorMode::Sse(scanner) = &mut self.mode {
            scanner.text_deltas = true;
        }
        self
    }
    #[must_use]
    pub fn with_projection_keys(mut self, keys: ProjectionKeys) -> Self {
        match &mut self.mode {
            CollectorMode::Sse(scanner) => scanner.extra = keys,
            CollectorMode::WebSocket(extra) => *extra = keys,
            CollectorMode::Json(_) => {}
        }
        self
    }
    #[must_use]
    pub fn with_websocket_controls(
        mut self,
        control: fn(&str) -> Option<InterruptControl>,
    ) -> Self {
        self.controls = Some(control);
        self
    }
    #[must_use]
    pub fn snapshot(&self) -> &Observation {
        &self.facts
    }
    pub fn take_terminal_frame(&mut self) -> Option<String> {
        self.facts.terminal_frame.take()
    }

    fn websocket(&mut self, bytes: &[u8]) {
        if self.text_deltas && is_text_delta(bytes) {
            self.facts.websocket = Some(WebSocketEvent {
                parsed: true,
                ..Default::default()
            });
            return;
        }
        let CollectorMode::WebSocket(extra) = self.mode else {
            return;
        };
        let value = if bytes.len() > MAX_SSE_FRAME_BYTES {
            SseProjection::project_message(bytes, extra)
        } else {
            serde_json::from_slice(bytes).ok()
        }
        .unwrap_or(Value::Null);
        let mut event = WebSocketEvent::from_value(&value);
        let kind = value.get("type").and_then(Value::as_str);
        if let Some(control) = self.controls.and_then(|classify| kind.and_then(classify)) {
            event.control = Some(control);
            event.response_id = value
                .get("response_id")
                .and_then(Value::as_str)
                .map(str::to_owned);
        }
        let disposition = if let Some(classify) = self.classifier {
            classify(&value, ObservationWire::WebSocket)
        } else {
            match kind {
                Some("response.created" | "response.in_progress") => EventDisposition::Metadata,
                Some("response.completed") => EventDisposition::Complete,
                Some("response.incomplete")
                    if value
                        .pointer("/response/incomplete_details/reason")
                        .and_then(Value::as_str)
                        == Some("interrupted") =>
                {
                    EventDisposition::Interrupted
                }
                Some(
                    "response.incomplete" | "response.failed" | "response.cancelled" | "error",
                ) => EventDisposition::Failed,
                _ => EventDisposition::Ignore,
            }
        };
        if disposition == EventDisposition::Ignore {
            event.cancelled = false;
        }
        self.changed = disposition != EventDisposition::Ignore
            || event
                != (WebSocketEvent {
                    parsed: true,
                    ..Default::default()
                });
        self.facts.websocket = Some(event);
        let mut observed = classified(value, disposition);
        if self.capture_diagnostics && observed.terminal_outcome.is_some() {
            observed.raw_frame = diagnostic_frame(bytes);
        }
        self.record_sse(observed);
    }
    fn observe(&mut self, bytes: &[u8]) {
        if self.facts.terminal.is_some() {
            return;
        }
        if let Some(error_body) = &mut self.error_body {
            error_body.push(bytes);
        }
        if self.wire == ObservationWire::Json {
            let mut input = bytes;
            while let CollectorMode::Json(scanner) = &mut self.mode {
                let Some(field) = scanner.next_field(&mut input) else {
                    break;
                };
                self.record_json(field);
            }
            return;
        }
        for part in bytes.split_inclusive(|byte| matches!(byte, b'\r' | b'\n')) {
            let CollectorMode::Sse(scanner) = &mut self.mode else {
                unreachable!()
            };
            if let Some(observation) = scanner.push_line_part(part, self.format, self.classifier) {
                self.record_sse(observation);
                if self.facts.terminal.is_some() {
                    break;
                }
            }
        }
    }

    fn finalize(&mut self) {
        if self.facts.terminal.is_some() {
            return;
        }
        let api_format = self.format;
        match &mut self.mode {
            CollectorMode::WebSocket(_) => {}
            CollectorMode::Json(scanner) => {
                if let Some(field) = scanner.finish() {
                    self.record_json(field);
                }
            }
            CollectorMode::Sse(scanner) => {
                let observation = scanner.finalize(api_format, self.classifier);
                self.record_sse(observation);
            }
        }
    }

    fn record_sse(&mut self, observation: SseFrameObservation) {
        self.changed |= observation.oversized_frame
            || observation.metadata_only.is_some()
            || observation.terminal_outcome.is_some();
        self.facts.oversized_sse_frame |= observation.oversized_frame;
        if let Some(value) = observation.metadata_only {
            self.facts.observe_event(&value);
        }
        self.facts.terminal = observation.terminal_outcome;
        self.facts.error = observation.error;
        self.facts.terminal_frame = observation.raw_frame;
        if let Some(value) = observation.value {
            self.record_event(value, observation.terminal_outcome.is_some());
        }
    }

    fn record_json(&mut self, field: JsonField) {
        self.changed = true;
        match field {
            JsonField::ServiceTier(raw) => {
                if let Some(tier) = normalize_observed_service_tier(&raw) {
                    self.facts.service_tier = Some(tier);
                }
            }
            JsonField::Model(raw) => {
                if let Some(model) = valid_response_model(&raw) {
                    self.facts.model = Some(model.to_owned());
                }
            }
            JsonField::Usage(value) => {
                if self.facts.service_tier.is_none() {
                    self.facts.service_tier = value
                        .get("service_tier")
                        .and_then(Value::as_str)
                        .and_then(normalize_observed_service_tier);
                }
                self.record_usage(value, false);
            }
        }
    }

    fn record_event(&mut self, value: Value, terminal: bool) {
        self.changed |= self.facts.observe_event(&value);
        let terminal = terminal || is_terminal_usage_event(self.format, &value);
        if let Some(source) = take_general_usage(value) {
            self.record_usage(source, terminal);
        }
    }

    fn record_usage(&mut self, source: Value, terminal: bool) {
        let parsed = self.parser.observe(&source);
        if self.capture_diagnostics {
            self.facts.raw_usage = diagnostic_usage(source);
        }
        self.changed = true;
        if terminal || !self.terminal_usage_seen || parsed.is_none() {
            self.facts.usage = parsed.map(|p| p.usage);
            self.facts.usage_invalid = parsed.is_none();
        }
        if terminal {
            self.terminal_usage_seen = true;
            self.facts.usage_clamped = false;
        }
        self.facts.usage_clamped |= parsed.is_some_and(|p| p.was_clamped);
    }
}

impl ResponseObserver for GeneralObserver {
    fn push(&mut self, input: ObservationInput<'_>) -> Option<&Observation> {
        if self.facts.terminal.is_some() {
            return None;
        }
        self.changed = false;
        match input {
            ObservationInput::Bytes(bytes) if self.wire != ObservationWire::WebSocket => {
                self.observe(bytes)
            }
            ObservationInput::WebSocket(bytes) if self.wire == ObservationWire::WebSocket => {
                self.websocket(bytes)
            }
            ObservationInput::WebSocket(_) | ObservationInput::Bytes(_) => return None,
            ObservationInput::Eof => {
                self.finalize();
                if let Some(body) = self.error_body.take() {
                    self.facts.error = body.details();
                }
                self.facts.missing_terminal =
                    self.require_terminal && self.facts.terminal.is_none();
                self.changed = true;
            }
        }
        self.changed.then_some(&self.facts)
    }
}

fn diagnostic_usage(source: Value) -> Option<Value> {
    let mut writer = BoundedJsonWriter::new(64 * 1024);
    serde_json::to_writer(&mut writer, &source)
        .ok()
        .map(|()| source)
}
fn diagnostic_frame(bytes: &[u8]) -> Option<String> {
    (bytes.len() <= 64 * 1024).then(|| String::from_utf8_lossy(bytes).into_owned())
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, Eq, PartialEq)]
#[serde(deny_unknown_fields)]
pub struct ResponseErrorDetails {
    pub code: Option<String>,
    pub summary: Option<String>,
}

impl ResponseErrorDetails {
    #[must_use]
    pub fn from_message(code: Option<&str>, message: &str) -> Self {
        Self {
            code: code
                .and_then(|code| sanitize_error_text(code, MAX_ERROR_CODE_BYTES, false, false)),
            summary: sanitize_error_text(message, MAX_ERROR_SUMMARY_BYTES, true, false),
        }
    }

    #[must_use]
    pub fn from_json(value: &Value) -> Self {
        extract_response_error(Some(value))
    }
}

#[derive(Default)]
struct ErrorBodyCapture {
    bytes: Vec<u8>,
    truncated: bool,
}

impl ErrorBodyCapture {
    fn push(&mut self, bytes: &[u8]) {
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

impl Observation {
    fn observe_event(&mut self, value: &Value) -> bool {
        let mut changed = false;
        if let Some(tier) = extract_observed_service_tier(value) {
            self.service_tier = Some(tier);
            changed = true;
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
            changed = true;
        }
        changed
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

pub fn normalize_observed_service_tier(raw: &str) -> Option<String> {
    let tier = raw.trim();
    if tier.len() > 32
        || tier.eq_ignore_ascii_case("auto")
        || !tier.as_bytes().first()?.is_ascii_alphabetic()
        || !tier
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-'))
    {
        return None;
    }
    Some(tier.to_ascii_lowercase())
}
#[derive(Default)]
struct SseUsageScanner {
    text_deltas: bool,
    extra: ProjectionKeys,
    capture_terminal: bool,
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
        api_format: UsageFormat,
        classifier: Option<Classifier>,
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
                let mut projection =
                    Box::new(SseProjection::new(api_format, self.extra, classifier));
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
                observation = Some(observe_sse_frame(
                    &self.bytes,
                    api_format,
                    classifier,
                    self.capture_terminal,
                    self.text_deltas,
                ));
            } else if let Some(projected) = self.projection.take().map(|p| p.finish()) {
                observation = Some(projected);
            }
            self.bytes.clear();
        }
        observation
    }

    fn finalize(
        &mut self,
        api_format: UsageFormat,
        classifier: Option<Classifier>,
    ) -> SseFrameObservation {
        self.line_has_data = false;
        self.after_cr = false;
        if std::mem::take(&mut self.oversized) {
            self.projection
                .take()
                .map(|p| p.finish())
                .unwrap_or_default()
        } else {
            let frame = std::mem::take(&mut self.bytes);
            observe_sse_frame(
                &frame,
                api_format,
                classifier,
                self.capture_terminal,
                self.text_deltas,
            )
        }
    }
}

#[derive(Default)]
struct SseFrameObservation {
    value: Option<Value>,
    terminal_outcome: Option<TerminalOutcome>,
    error: Option<ResponseErrorDetails>,
    raw_frame: Option<String>,
    oversized_frame: bool,
    metadata_only: Option<Value>,
}

fn observe_sse_frame(
    frame: &[u8],
    api_format: UsageFormat,
    classifier: Option<Classifier>,
    capture_terminal: bool,
    text_deltas: bool,
) -> SseFrameObservation {
    let decoded = crate::SseFrame::decode(frame);
    let data = decoded.data.as_deref().unwrap_or_default();
    if text_deltas
        && matches!(decoded.event, None | Some(b"response.output_text.delta"))
        && is_text_delta(data)
    {
        return SseFrameObservation::default();
    }
    let value = serde_json::from_slice(data).ok();
    let mut observation = observe_sse_payload(value, decoded.event, data, api_format, classifier);
    if capture_terminal && observation.terminal_outcome.is_some() && !frame.is_empty() {
        observation.raw_frame = diagnostic_frame(frame);
    }
    observation
}

fn observe_sse_payload(
    value: Option<Value>,
    event: Option<&[u8]>,
    data: &[u8],
    api_format: UsageFormat,
    classifier: Option<Classifier>,
) -> SseFrameObservation {
    if let Some(classify) = classifier {
        return value
            .map(|value| {
                let disposition = classify(&value, ObservationWire::Sse);
                classified(value, disposition)
            })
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
    let terminal_outcome =
        if error_envelope || event_name == Some("error") || event_type == Some("error") {
            Some(TerminalOutcome::Failed)
        } else if matches!(
            api_format,
            UsageFormat::OpenAiResponses | UsageFormat::AnthropicMessages
        ) {
            let terminals = [event_type, event_name].map(|name| match name {
                Some("response.completed") => Some(TerminalOutcome::Completed),
                Some("message_stop") if api_format == UsageFormat::AnthropicMessages => {
                    Some(TerminalOutcome::Completed)
                }
                Some("response.failed" | "response.incomplete" | "response.cancelled") => {
                    Some(TerminalOutcome::Failed)
                }
                _ => None,
            });
            if terminals.contains(&Some(TerminalOutcome::Failed)) {
                Some(TerminalOutcome::Failed)
            } else if data == b"[DONE]" || terminals.contains(&Some(TerminalOutcome::Completed)) {
                Some(TerminalOutcome::Completed)
            } else {
                None
            }
        } else if data == b"[DONE]" {
            Some(TerminalOutcome::Completed)
        } else {
            None
        };
    let error = (terminal_outcome == Some(TerminalOutcome::Failed)).then(|| {
        value.as_ref().map_or_else(
            || ResponseErrorDetails::from_message(None, &String::from_utf8_lossy(data)),
            |value| extract_response_error(Some(value)),
        )
    });
    let value = if terminal_outcome == Some(TerminalOutcome::Completed)
        && data != b"[DONE]"
        && !(api_format == UsageFormat::AnthropicMessages && event_name == Some("message_stop"))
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

fn classified(value: Value, disposition: EventDisposition) -> SseFrameObservation {
    use EventDisposition::*;
    let terminal_outcome = match disposition {
        Complete => Some(TerminalOutcome::Completed),
        Failed | Invalid => Some(TerminalOutcome::Failed),
        Interrupted => Some(TerminalOutcome::Interrupted),
        Ignore => return SseFrameObservation::default(),
        Metadata => {
            return SseFrameObservation {
                metadata_only: Some(value),
                ..Default::default()
            };
        }
        Progress => None,
    };
    SseFrameObservation {
        terminal_outcome,
        error: matches!(disposition, Failed | Invalid)
            .then(|| ResponseErrorDetails::from_json(&value)),
        value: (disposition != Invalid).then_some(value),
        ..Default::default()
    }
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

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn plain_text_deltas_never_hide_identity_or_accounting() {
        assert!(is_text_delta(
            br#"{"delta":"hello\nworld","obfuscation":"pad","type":"response.output_text.delta"}"#
        ));
        for key in [
            "response_id",
            "usage",
            "service_tier",
            "status",
            "error",
            "vendor_field",
        ] {
            let frame =
                format!(r#"{{"type":"response.output_text.delta","delta":"text","{key}":null}}"#);
            assert!(!is_text_delta(frame.as_bytes()), "{key}");
        }
    }
}
