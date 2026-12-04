use super::*;

/// Format-specific, precompiled SSE event patch entries. Phase 3 selects these
/// typed selectors and never interprets a configured event name at runtime.
#[derive(Clone)]
pub enum SseEventPatchPlan {
    OpenAiChatCompletions {
        entries: Arc<[ChatCompletionsSsePatchEntry]>,
    },
    OpenAiResponses {
        entries: Arc<[ResponsesSsePatchEntry]>,
    },
    OpenAiImages,
}
impl fmt::Debug for SseEventPatchPlan {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::OpenAiChatCompletions { entries } => formatter
                .debug_struct("SseEventPatchPlan::OpenAiChatCompletions")
                .field("entry_count", &entries.len())
                .finish(),
            Self::OpenAiResponses { entries } => formatter
                .debug_struct("SseEventPatchPlan::OpenAiResponses")
                .field("entry_count", &entries.len())
                .finish(),
            Self::OpenAiImages => formatter.write_str("SseEventPatchPlan::OpenAiImages"),
        }
    }
}
impl SseEventPatchPlan {
    pub(crate) fn empty(api_format: ApiFormat) -> Self {
        match api_format {
            ApiFormat::OpenAiChatCompletions => Self::OpenAiChatCompletions {
                entries: Arc::default(),
            },
            ApiFormat::OpenAiResponses => Self::OpenAiResponses {
                entries: Arc::default(),
            },
            ApiFormat::OpenAiImages => Self::OpenAiImages,
        }
    }

    #[cfg(test)]
    #[must_use]
    pub fn responses_entries(&self) -> Option<&[ResponsesSsePatchEntry]> {
        match self {
            Self::OpenAiChatCompletions { .. } | Self::OpenAiImages => None,
            Self::OpenAiResponses { entries } => Some(entries),
        }
    }

    /// Empty entries are semantic no-ops and must not activate SSE handling.
    #[must_use]
    pub fn is_empty(&self) -> bool {
        !self.has_operations()
    }

    #[must_use]
    pub fn has_operations(&self) -> bool {
        match self {
            Self::OpenAiChatCompletions { entries } => {
                entries.iter().any(|entry| !entry.json.is_empty())
            }
            Self::OpenAiResponses { entries } => entries.iter().any(|entry| !entry.json.is_empty()),
            Self::OpenAiImages => false,
        }
    }

    pub(super) fn append(&self, other: &Self) -> Self {
        match (self, other) {
            (
                Self::OpenAiChatCompletions { entries: left },
                Self::OpenAiChatCompletions { entries: right },
            ) => Self::OpenAiChatCompletions {
                entries: append_entries(left, right),
            },
            (Self::OpenAiResponses { entries: left }, Self::OpenAiResponses { entries: right }) => {
                Self::OpenAiResponses {
                    entries: append_entries(left, right),
                }
            }
            (Self::OpenAiImages, Self::OpenAiImages) => Self::OpenAiImages,
            _ => unreachable!("transform plans were format-checked before composition"),
        }
    }
}

/// Pull-driven SSE frame transformer. It holds at most one original upstream
/// chunk plus the current unfinished frame, and yields at most one frame per
/// call to [`Self::next_frame`].
pub struct SseTransformer {
    pub(super) plan: SseEventPatchPlan,
    pub(super) frame: BytesMut,
    pub(super) source: Option<Bytes>,
    pub(super) source_offset: usize,
    pub(super) line_has_content: bool,
    pub(super) pending_cr: bool,
    pub(super) passthrough_oversized: bool,
    pub(super) dropping_oversized_frame: bool,
}

impl SseTransformer {
    pub const MAX_FRAME_BYTES: usize = 8 * 1024 * 1024;

    #[must_use]
    pub fn new(plan: SseEventPatchPlan) -> Self {
        Self {
            plan,
            frame: BytesMut::new(),
            source: None,
            source_offset: 0,
            line_has_content: false,
            pending_cr: false,
            passthrough_oversized: false,
            dropping_oversized_frame: false,
        }
    }

    /// Creates a framing-only transformer that streams frames exceeding
    /// [`Self::MAX_FRAME_BYTES`] through in bounded chunks rather than failing
    /// the stream.
    #[must_use]
    pub fn new_passthrough_oversized(plan: SseEventPatchPlan) -> Self {
        let mut transformer = Self::new(plan);
        transformer.passthrough_oversized = true;
        transformer
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.plan.is_empty()
    }

    #[must_use]
    pub fn has_operations(&self) -> bool {
        self.plan.has_operations()
    }

    /// Supplies one upstream chunk. Call [`Self::next_frame`] until it returns
    /// `Ok(None)` before supplying the next chunk.
    pub fn push(&mut self, bytes: Bytes) {
        assert!(
            self.source.is_none(),
            "source chunk must be drained before push"
        );
        self.source = Some(bytes);
        self.source_offset = 0;
    }

    /// Scans the supplied source incrementally and yields at most one complete
    /// frame. Frame bytes are retained only after the 8 MiB ceiling check.
    pub fn next_frame(&mut self) -> Result<Option<Bytes>, TransformApplyError> {
        loop {
            let Some(source_len) = self.source.as_ref().map(Bytes::len) else {
                return Ok(None);
            };
            if self.source_offset == source_len {
                self.source = None;
                self.source_offset = 0;
                if self.dropping_oversized_frame && !self.frame.is_empty() {
                    return Ok(Some(self.take_frame()));
                }
                return Ok(None);
            }
            if self.passthrough_oversized && self.frame.len() == Self::MAX_FRAME_BYTES {
                self.dropping_oversized_frame = true;
                return Ok(Some(self.take_frame()));
            }

            // A CR is ambiguous until its successor is available. Resolve it
            // before consuming that successor so a completed frame never skips
            // a byte from the following frame.
            if self.pending_cr {
                let byte = self.source.as_ref().expect("source checked above")[self.source_offset];
                self.pending_cr = false;
                if byte == b'\n' {
                    self.append(byte)?;
                    self.source_offset += 1;
                }
                if self.finish_line() {
                    if self.dropping_oversized_frame {
                        self.dropping_oversized_frame = false;
                        return Ok(Some(self.take_frame()));
                    }
                    return transform_sse_frame(self.take_frame(), &self.plan).map(Some);
                }
                if byte == b'\n' {
                    continue;
                }
            }

            if self.passthrough_oversized && self.frame.len() == Self::MAX_FRAME_BYTES {
                self.dropping_oversized_frame = true;
                return Ok(Some(self.take_frame()));
            }
            let byte = self.source.as_ref().expect("source checked above")[self.source_offset];
            self.append(byte)?;
            self.source_offset += 1;
            match byte {
                b'\n' => {
                    if self.finish_line() {
                        if self.dropping_oversized_frame {
                            self.dropping_oversized_frame = false;
                            return Ok(Some(self.take_frame()));
                        }
                        return transform_sse_frame(self.take_frame(), &self.plan).map(Some);
                    }
                }
                b'\r' => self.pending_cr = true,
                _ => self.line_has_content = true,
            }
        }
    }

    pub(super) fn append(&mut self, byte: u8) -> Result<(), TransformApplyError> {
        if self.frame.len() == Self::MAX_FRAME_BYTES {
            return Err(TransformApplyError::SseFrameTooLarge);
        }
        self.frame.extend_from_slice(&[byte]);
        Ok(())
    }

    pub(super) fn finish_line(&mut self) -> bool {
        let complete_frame = !self.line_has_content;
        self.line_has_content = false;
        complete_frame
    }

    pub(super) fn take_frame(&mut self) -> Bytes {
        self.frame.split().freeze()
    }

    /// A clean EOF preserves an unfinished frame exactly as received. A final
    /// CR remains residual because it may have been the first half of CRLF.
    pub fn finish(&mut self) -> Option<Bytes> {
        (!self.frame.is_empty()).then(|| self.frame.split().freeze())
    }
}

/// Applies Responses SSE event rules to one Responses WebSocket JSON message.
///
/// WebSocket transport carries the same typed event objects as SSE but without
/// the `event:`/`data:` envelope, so the compiled selector and JSON patch plan
/// can be reused without reconstructing an SSE frame.
pub fn apply_websocket_event_plan(
    payload: Bytes,
    plan: &SseEventPatchPlan,
) -> Result<Bytes, TransformApplyError> {
    if !plan.has_operations() {
        return Ok(payload);
    }
    if payload.len() > crate::upstream::MAX_UPSTREAM_MESSAGE_BYTES {
        return Err(TransformApplyError::SseFrameTooLarge);
    }
    let SseEventPatchPlan::OpenAiResponses { entries } = plan else {
        return Ok(payload);
    };
    let Ok(value) = serde_json::from_slice::<Value>(&payload) else {
        return Ok(payload);
    };
    if !value.is_object() {
        return Ok(payload);
    }
    let Some(selector) = value
        .get("type")
        .and_then(Value::as_str)
        .and_then(response_selector)
    else {
        return Ok(payload);
    };
    let (value, changed) = apply_matching_response_entries(value, entries, selector)?;
    if !changed {
        return Ok(payload);
    }
    serde_json::to_vec(&value)
        .map(Bytes::from)
        .map_err(|_| TransformApplyError::SerializationFailed)
}

pub(super) struct SseLine {
    pub(super) start: usize,
    pub(super) content_end: usize,
    pub(super) end: usize,
}

const ATTRIBUTION_KEY: &[u8] = b"\"attribution\"";

fn contains_attribution_key(bytes: &[u8]) -> bool {
    bytes
        .windows(ATTRIBUTION_KEY.len())
        .any(|window| window == ATTRIBUTION_KEY)
}

fn strip_usage_attribution_from_value(value: &mut Value) -> bool {
    let mut removed = false;
    if let Some(usage) = value.get_mut("usage").and_then(Value::as_object_mut) {
        removed |= usage.remove("attribution").is_some();
    }
    if let Some(usage) = value
        .get_mut("response")
        .and_then(Value::as_object_mut)
        .and_then(|response| response.get_mut("usage"))
        .and_then(Value::as_object_mut)
    {
        removed |= usage.remove("attribution").is_some();
    }
    removed
}

/// Strips `usage.attribution` and `response.usage.attribution` from a Responses
/// JSON body or WebSocket event payload. Returns the original `Bytes` untouched
/// without JSON parsing when `"attribution"` is absent.
#[must_use]
pub fn strip_responses_json_usage_attribution(payload: Bytes) -> (Bytes, bool) {
    if !contains_attribution_key(&payload) {
        return (payload, false);
    }
    let Ok(mut value) = serde_json::from_slice::<Value>(&payload) else {
        return (payload, false);
    };
    if !value.is_object() || !strip_usage_attribution_from_value(&mut value) {
        return (payload, false);
    }
    match serde_json::to_vec(&value) {
        Ok(bytes) => (Bytes::from(bytes), true),
        Err(_) => (payload, false),
    }
}

/// Strips `usage.attribution` and `response.usage.attribution` from a complete
/// Responses SSE frame. Returns the original `Bytes` untouched without JSON
/// parsing when `"attribution"` is absent.
#[must_use]
pub fn strip_responses_sse_frame_usage_attribution(frame: Bytes) -> Bytes {
    if !contains_attribution_key(&frame) {
        return frame;
    }
    let mut data = Vec::new();
    let mut has_data = false;
    let mut cursor = 0;
    while let Some(line) = next_sse_line(&frame, &mut cursor) {
        if line.start == line.content_end {
            break;
        }
        let content = &frame[line.start..line.content_end];
        if let Some((b"data", value)) = sse_field(content) {
            if has_data {
                data.push(b'\n');
            }
            data.extend_from_slice(value);
            has_data = true;
        }
    }
    if !has_data {
        return frame;
    }
    let Ok(mut value) = serde_json::from_slice::<Value>(&data) else {
        return frame;
    };
    if !value.is_object() || !strip_usage_attribution_from_value(&mut value) {
        return frame;
    }
    let Ok(json) = serde_json::to_vec(&value) else {
        return frame;
    };
    Bytes::from(rewrite_sse_data_lines(&frame, &json))
}

pub(crate) fn transform_sse_frame(
    frame: Bytes,
    plan: &SseEventPatchPlan,
) -> Result<Bytes, TransformApplyError> {
    if !plan.has_operations() {
        return Ok(frame);
    }
    let mut event = None;
    let mut data = Vec::new();
    let mut has_data = false;
    let mut cursor = 0;
    while let Some(line) = next_sse_line(&frame, &mut cursor) {
        if line.start == line.content_end {
            break;
        }
        let content = &frame[line.start..line.content_end];
        let Some((field, value)) = sse_field(content) else {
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
    if !has_data {
        return Ok(frame);
    }
    let Ok(value) = serde_json::from_slice::<Value>(&data) else {
        return Ok(frame);
    };
    if !value.is_object() {
        return Ok(frame);
    }

    let (value, changed) = match plan {
        SseEventPatchPlan::OpenAiChatCompletions { entries } => {
            let chat_chunk =
                value.get("object").and_then(Value::as_str) == Some("chat.completion.chunk");
            if !chat_chunk || event.is_some_and(|name| !name.is_empty()) {
                (value, false)
            } else {
                apply_matching_chat_entries(value, entries)?
            }
        }
        SseEventPatchPlan::OpenAiResponses { entries } => {
            let Some((selector, event_mismatch)) = value
                .get("type")
                .and_then(Value::as_str)
                .and_then(|event_type| {
                    response_selector(event_type).map(|selector| {
                        (
                            selector,
                            event.is_some_and(|name| name != event_type.as_bytes()),
                        )
                    })
                })
            else {
                return Ok(frame);
            };
            if event_mismatch {
                (value, false)
            } else {
                apply_matching_response_entries(value, entries, selector)?
            }
        }
        SseEventPatchPlan::OpenAiImages => (value, false),
    };
    if !changed {
        return Ok(frame);
    }

    let json = serde_json::to_vec(&value).map_err(|_| TransformApplyError::SerializationFailed)?;
    let rewritten = rewrite_sse_data_lines(&frame, &json);
    Ok(Bytes::from(rewritten))
}

pub(super) fn next_sse_line(frame: &[u8], cursor: &mut usize) -> Option<SseLine> {
    let start = *cursor;
    let mut index = start;
    while index < frame.len() {
        let end = match frame[index] {
            b'\n' => index + 1,
            b'\r' if index + 1 < frame.len() && frame[index + 1] == b'\n' => index + 2,
            b'\r' => index + 1,
            _ => {
                index += 1;
                continue;
            }
        };
        *cursor = end;
        return Some(SseLine {
            start,
            content_end: index,
            end,
        });
    }
    None
}

pub(super) fn rewrite_sse_data_lines(frame: &[u8], json: &[u8]) -> Vec<u8> {
    let mut rewritten = Vec::with_capacity(frame.len() + json.len());
    let mut frame_cursor = 0;
    let mut scan_cursor = 0;
    let mut replaced = false;
    while let Some(line) = next_sse_line(frame, &mut scan_cursor) {
        if line.start == line.content_end {
            break;
        }
        if sse_field(&frame[line.start..line.content_end])
            .is_some_and(|(field, _)| field == b"data")
        {
            rewritten.extend_from_slice(&frame[frame_cursor..line.start]);
            if !replaced {
                rewritten.extend_from_slice(b"data: ");
                rewritten.extend_from_slice(json);
                rewritten.extend_from_slice(&frame[line.content_end..line.end]);
                replaced = true;
            }
            frame_cursor = line.end;
        }
    }
    rewritten.extend_from_slice(&frame[frame_cursor..]);
    rewritten
}

pub(super) fn sse_field(line: &[u8]) -> Option<(&[u8], &[u8])> {
    if line.first() == Some(&b':') {
        return None;
    }
    let (field, value) = match line.iter().position(|byte| *byte == b':') {
        Some(position) => (&line[..position], &line[position + 1..]),
        None => (line, &[][..]),
    };
    Some((field, value.strip_prefix(b" ").unwrap_or(value)))
}

pub(super) fn apply_matching_chat_entries(
    mut value: Value,
    entries: &[ChatCompletionsSsePatchEntry],
) -> Result<(Value, bool), TransformApplyError> {
    let mut changed = false;
    for entry in entries {
        if entry.event == ChatCompletionsSseEvent::ChatCompletionChunk && !entry.json.is_empty() {
            value = apply_json_patch_value_owned(value, &entry.json)?;
            changed = true;
        }
    }
    Ok((value, changed))
}

pub(super) fn apply_matching_response_entries(
    mut value: Value,
    entries: &[ResponsesSsePatchEntry],
    selector: ResponsesSseEvent,
) -> Result<(Value, bool), TransformApplyError> {
    let mut changed = false;
    for entry in entries {
        if entry.event == selector && !entry.json.is_empty() {
            value = apply_json_patch_value_owned(value, &entry.json)?;
            changed = true;
        }
    }
    Ok((value, changed))
}

pub(super) fn response_selector(event: &str) -> Option<ResponsesSseEvent> {
    match event {
        "response.output_text.delta" => Some(ResponsesSseEvent::ResponseOutputTextDelta),
        "response.refusal.delta" => Some(ResponsesSseEvent::ResponseRefusalDelta),
        "response.function_call_arguments.delta" => {
            Some(ResponsesSseEvent::ResponseFunctionCallArgumentsDelta)
        }
        "response.output_text.done" => Some(ResponsesSseEvent::ResponseOutputTextDone),
        "response.completed" => Some(ResponsesSseEvent::ResponseCompleted),
        _ => None,
    }
}

pub(super) fn append_entries<T: Clone>(left: &[T], right: &[T]) -> Arc<[T]> {
    let mut entries = Vec::with_capacity(left.len() + right.len());
    entries.extend_from_slice(left);
    entries.extend_from_slice(right);
    entries.into()
}

pub(super) fn reject_sse_removed_ancestors(
    defaults: &SseEventPatchPlan,
    override_plan: &SseEventPatchPlan,
) -> Result<(), TransformCompileError> {
    match (defaults, override_plan) {
        (
            SseEventPatchPlan::OpenAiChatCompletions { entries: defaults },
            SseEventPatchPlan::OpenAiChatCompletions {
                entries: override_plan,
            },
        ) => {
            for default in defaults.iter() {
                if let Some(override_entry) = override_plan
                    .iter()
                    .find(|entry| entry.event == default.event)
                {
                    reject_removed_ancestors(&default.json, &override_entry.json)?;
                }
            }
        }
        (
            SseEventPatchPlan::OpenAiResponses { entries: defaults },
            SseEventPatchPlan::OpenAiResponses {
                entries: override_plan,
            },
        ) => {
            for default in defaults.iter() {
                if let Some(override_entry) = override_plan
                    .iter()
                    .find(|entry| entry.event == default.event)
                {
                    reject_removed_ancestors(&default.json, &override_entry.json)?;
                }
            }
        }
        (SseEventPatchPlan::OpenAiImages, SseEventPatchPlan::OpenAiImages) => {}
        _ => unreachable!("transform plans were format-checked before composition"),
    }
    Ok(())
}

pub(super) fn reject_removed_ancestors(
    defaults: &JsonPatchPlan,
    override_plan: &JsonPatchPlan,
) -> Result<(), TransformCompileError> {
    for operation in defaults.operations() {
        let Some(removed) = operation_removed_path(operation) else {
            continue;
        };
        if override_plan
            .operations()
            .iter()
            .any(|operation| removed_path_invalidates_operation(removed, operation))
        {
            return Err(TransformCompileError::IncompatibleJsonPatchLayers);
        }
    }
    Ok(())
}

pub(super) fn operation_path(operation: &JsonPatchOperation) -> &JsonPointer {
    match operation {
        JsonPatchOperation::Add { path, .. }
        | JsonPatchOperation::Replace { path, .. }
        | JsonPatchOperation::Remove { path } => path,
        JsonPatchOperation::Advanced(operation) => operation.path(),
    }
}

pub(super) fn operation_removed_path(operation: &JsonPatchOperation) -> Option<&JsonPointer> {
    match operation {
        JsonPatchOperation::Remove { path } => Some(path),
        JsonPatchOperation::Advanced(operation) if operation.is_remove() => Some(operation.path()),
        _ => None,
    }
}

pub(super) fn operation_can_create_target(operation: &JsonPatchOperation) -> bool {
    matches!(operation, JsonPatchOperation::Add { .. })
        || matches!(operation, JsonPatchOperation::Advanced(operation) if operation.can_create_target())
}

pub(super) fn removed_path_invalidates_operation(
    removed: &JsonPointer,
    operation: &JsonPatchOperation,
) -> bool {
    let path = operation_path(operation);
    let removed_is_prefix = removed.tokens.len() <= path.tokens.len()
        && removed
            .tokens
            .iter()
            .zip(path.tokens.iter())
            .all(|(left, right)| left == right);
    if !removed_is_prefix {
        return false;
    }
    removed.tokens.len() < path.tokens.len() || !operation_can_create_target(operation)
}

/// The sole Chat selector. It matches ordinary unnamed `data:` frames, whose
/// payloads are Chat Completion chunks, when SSE execution is introduced.
#[derive(Clone, Copy, Eq, Hash, PartialEq)]
pub enum ChatCompletionsSseEvent {
    ChatCompletionChunk,
}
impl fmt::Debug for ChatCompletionsSseEvent {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("ChatCompletionsSseEvent(<redacted>)")
    }
}

#[derive(Clone)]
pub struct ChatCompletionsSsePatchEntry {
    pub(super) event: ChatCompletionsSseEvent,
    pub(super) json: JsonPatchPlan,
}
impl fmt::Debug for ChatCompletionsSsePatchEntry {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("ChatCompletionsSsePatchEntry")
            .field("json_operations", &self.json.operations.len())
            .finish()
    }
}
impl ChatCompletionsSsePatchEntry {
    #[must_use]
    pub fn event(&self) -> ChatCompletionsSseEvent {
        self.event
    }

    #[must_use]
    pub fn json(&self) -> &JsonPatchPlan {
        &self.json
    }
}

#[derive(Clone, Copy, Eq, Hash, PartialEq)]
pub enum ResponsesSseEvent {
    ResponseOutputTextDelta,
    ResponseRefusalDelta,
    ResponseFunctionCallArgumentsDelta,
    ResponseOutputTextDone,
    ResponseCompleted,
}
impl fmt::Debug for ResponsesSseEvent {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("ResponsesSseEvent(<redacted>)")
    }
}

#[derive(Clone)]
pub struct ResponsesSsePatchEntry {
    pub(super) event: ResponsesSseEvent,
    pub(super) json: JsonPatchPlan,
}
impl fmt::Debug for ResponsesSsePatchEntry {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("ResponsesSsePatchEntry")
            .field("json_operations", &self.json.operations.len())
            .finish()
    }
}
impl ResponsesSsePatchEntry {
    #[must_use]
    pub fn event(&self) -> ResponsesSseEvent {
        self.event
    }

    #[must_use]
    pub fn json(&self) -> &JsonPatchPlan {
        &self.json
    }
}
