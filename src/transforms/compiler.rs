use super::*;

/// Compiles the accepted document shape. `{}` is an explicit no-op; every
/// other object must carry a supported version and matching format.
pub fn compile_document(
    document: &Value,
    expected_format: ApiFormat,
) -> Result<TransformPlan, TransformCompileError> {
    let object = document
        .as_object()
        .ok_or(TransformCompileError::DocumentMustBeObject)?;
    if object.is_empty() {
        return Ok(TransformPlan::noop(expected_format));
    }
    reject_unknown(
        object,
        &[
            "version",
            "api_format",
            "request_headers",
            "response_headers",
            "request_json",
            "sse",
        ],
    )?;
    let version = parse_document_version(object.get("version"))?;
    let format = parse_format(object.get("api_format").and_then(Value::as_str))?;
    if format != expected_format {
        return Err(TransformCompileError::FormatMismatch);
    }
    Ok(TransformPlan {
        api_format: format,
        request_headers: compile_headers(object.get("request_headers"), HeaderScope::Request)?,
        response_headers: compile_headers(object.get("response_headers"), HeaderScope::Response)?,
        request_json: compile_patch(object.get("request_json"), PatchScope::Request, version)?,
        sse_event_patches: compile_sse_event_patches(object.get("sse"), format, version)?,
    })
}

/// Returns the declared format without exposing the document in an error. An
/// empty document is format-neutral and therefore returns `None`.
pub fn declared_api_format(document: &Value) -> Result<Option<ApiFormat>, TransformCompileError> {
    let object = document
        .as_object()
        .ok_or(TransformCompileError::DocumentMustBeObject)?;
    if object.is_empty() {
        Ok(None)
    } else {
        parse_format(object.get("api_format").and_then(Value::as_str)).map(Some)
    }
}

pub(super) fn compile_headers(
    value: Option<&Value>,
    scope: HeaderScope,
) -> Result<HeaderPlan, TransformCompileError> {
    let Some(value) = value else {
        return Ok(HeaderPlan::default());
    };
    let object = value
        .as_object()
        .ok_or(TransformCompileError::HeaderPlanMustBeObject)?;
    reject_unknown(object, &["set", "remove", "rename"])?;
    let mut seen = HashSet::new();
    let mut operations = Vec::new();
    if let Some(set) = object.get("set") {
        let set = set
            .as_object()
            .ok_or(TransformCompileError::HeaderSetMustBeObject)?;
        for (raw_name, raw_value) in set {
            let name = checked_header(raw_name, scope)?;
            if !seen.insert(name.clone()) {
                return Err(TransformCompileError::ConflictingHeaderOperation);
            }
            let value = raw_value
                .as_str()
                .ok_or(TransformCompileError::HeaderValueMustBeString)?;
            let value = HeaderValue::from_str(value)
                .map_err(|_| TransformCompileError::InvalidHeaderValue)?;
            operations.push(HeaderOperation::Set { name, value });
        }
    }
    if let Some(remove) = object.get("remove") {
        let remove = remove
            .as_array()
            .ok_or(TransformCompileError::HeaderRemoveMustBeArray)?;
        for raw_name in remove {
            let name = checked_header(
                raw_name
                    .as_str()
                    .ok_or(TransformCompileError::HeaderNameMustBeString)?,
                scope,
            )?;
            if !seen.insert(name.clone()) {
                return Err(TransformCompileError::ConflictingHeaderOperation);
            }
            operations.push(HeaderOperation::Remove { name });
        }
    }
    if let Some(rename) = object.get("rename") {
        let rename = rename
            .as_object()
            .ok_or(TransformCompileError::HeaderRenameMustBeObject)?;
        for (from, raw_to) in rename {
            let from = checked_header(from, scope)?;
            let to = checked_header(
                raw_to
                    .as_str()
                    .ok_or(TransformCompileError::HeaderNameMustBeString)?,
                scope,
            )?;
            if !seen.insert(from.clone()) || !seen.insert(to.clone()) {
                return Err(TransformCompileError::ConflictingHeaderOperation);
            }
            operations.push(HeaderOperation::Rename { from, to });
        }
    }
    Ok(HeaderPlan {
        operations: operations.into(),
    })
}

pub(super) fn compile_patch(
    value: Option<&Value>,
    scope: PatchScope,
    version: TransformDocumentVersion,
) -> Result<JsonPatchPlan, TransformCompileError> {
    let Some(value) = value else {
        return Ok(JsonPatchPlan::default());
    };
    let values = value
        .as_array()
        .ok_or(TransformCompileError::PatchMustBeArray)?;
    let mut operations = Vec::with_capacity(values.len());
    for value in values {
        let object = value
            .as_object()
            .ok_or(TransformCompileError::PatchOperationMustBeObject)?;
        let op = object
            .get("op")
            .and_then(Value::as_str)
            .ok_or(TransformCompileError::PatchOperationMissingField)?;
        let path = parse_pointer(
            object
                .get("path")
                .and_then(Value::as_str)
                .ok_or(TransformCompileError::PatchOperationMissingField)?,
        )?;
        validate_pointer(&path, scope)?;
        let operation = match version {
            TransformDocumentVersion::V1 => compile_v1_patch_operation(object, op, path)?,
            TransformDocumentVersion::V2 => compile_v2_patch_operation(object, op, path)?,
        };
        if operations
            .iter()
            .any(|other| json_operations_conflict(other, &operation))
        {
            return Err(TransformCompileError::ConflictingJsonOperation);
        }
        operations.push(operation);
    }
    Ok(JsonPatchPlan {
        operations: operations.into(),
    })
}

pub(super) fn compile_v1_patch_operation(
    object: &Map<String, Value>,
    op: &str,
    path: JsonPointer,
) -> Result<JsonPatchOperation, TransformCompileError> {
    reject_unknown(object, &["op", "path", "value"])?;
    match op {
        "add" => Ok(JsonPatchOperation::Add {
            path,
            value: object
                .get("value")
                .cloned()
                .ok_or(TransformCompileError::PatchValueRequired)?,
        }),
        "replace" => Ok(JsonPatchOperation::Replace {
            path,
            value: object
                .get("value")
                .cloned()
                .ok_or(TransformCompileError::PatchValueRequired)?,
        }),
        "remove" if !object.contains_key("value") => Ok(JsonPatchOperation::Remove { path }),
        "remove" => Err(TransformCompileError::PatchValueForbidden),
        _ => Err(TransformCompileError::UnsupportedPatchOperation),
    }
}

pub(super) fn compile_v2_patch_operation(
    object: &Map<String, Value>,
    op: &str,
    path: JsonPointer,
) -> Result<JsonPatchOperation, TransformCompileError> {
    reject_unknown(object, &["op", "path", "value", "index", "when"])?;
    let when = compile_patch_condition(object.get("when"))?;
    let value = |object: &Map<String, Value>| {
        object
            .get("value")
            .ok_or(TransformCompileError::PatchValueRequired)
            .and_then(|value| compile_value_expression(value, 0))
    };
    let forbid_value = |object: &Map<String, Value>| {
        if object.contains_key("value") {
            Err(TransformCompileError::PatchValueForbidden)
        } else {
            Ok(())
        }
    };
    let forbid_index = |object: &Map<String, Value>| {
        if object.contains_key("index") {
            Err(TransformCompileError::PatchIndexForbidden)
        } else {
            Ok(())
        }
    };
    let index = |object: &Map<String, Value>| {
        object
            .get("index")
            .and_then(Value::as_u64)
            .and_then(|index| usize::try_from(index).ok())
            .ok_or(TransformCompileError::PatchIndexRequired)
    };

    let operation = match op {
        "add" => {
            forbid_index(object)?;
            AdvancedJsonOperation::Add {
                path,
                value: value(object)?,
                when,
            }
        }
        "replace" => {
            forbid_index(object)?;
            AdvancedJsonOperation::Replace {
                path,
                value: value(object)?,
                when,
            }
        }
        "remove" => {
            forbid_value(object)?;
            forbid_index(object)?;
            AdvancedJsonOperation::Remove { path, when }
        }
        "array_append" => {
            forbid_index(object)?;
            AdvancedJsonOperation::ArrayAppend {
                path,
                value: value(object)?,
                when,
            }
        }
        "array_prepend" => {
            forbid_index(object)?;
            AdvancedJsonOperation::ArrayPrepend {
                path,
                value: value(object)?,
                when,
            }
        }
        "array_insert" => AdvancedJsonOperation::ArrayInsert {
            path,
            index: index(object)?,
            value: value(object)?,
            when,
        },
        "array_remove" => {
            forbid_value(object)?;
            AdvancedJsonOperation::ArrayRemove {
                path,
                index: index(object)?,
                when,
            }
        }
        "merge" => {
            forbid_index(object)?;
            AdvancedJsonOperation::Merge {
                path,
                value: value(object)?,
                when,
            }
        }
        _ => return Err(TransformCompileError::UnsupportedPatchOperation),
    };
    if operation.requires_existing_target()
        && matches!(operation.when(), Some(JsonCondition::Exists(false)))
    {
        return Err(TransformCompileError::IncompatiblePatchCondition);
    }
    Ok(JsonPatchOperation::Advanced(operation))
}

pub(super) fn compile_patch_condition(
    value: Option<&Value>,
) -> Result<Option<JsonCondition>, TransformCompileError> {
    let Some(value) = value else {
        return Ok(None);
    };
    let object = value
        .as_object()
        .ok_or(TransformCompileError::PatchConditionMustBeObject)?;
    reject_unknown(object, &["exists", "type", "equals"])?;
    if object.len() != 1 {
        return Err(TransformCompileError::PatchConditionMustHaveOnePredicate);
    }
    if let Some(exists) = object.get("exists") {
        return exists
            .as_bool()
            .map(JsonCondition::Exists)
            .ok_or(TransformCompileError::InvalidPatchCondition)
            .map(Some);
    }
    if let Some(kind) = object.get("type").and_then(Value::as_str) {
        return parse_json_value_type(kind)
            .map(JsonCondition::Type)
            .map(Some);
    }
    if let Some(expected) = object.get("equals") {
        return Ok(Some(JsonCondition::Equals(expected.clone())));
    }
    Err(TransformCompileError::PatchConditionMustHaveOnePredicate)
}

pub(super) fn parse_json_value_type(value: &str) -> Result<JsonValueType, TransformCompileError> {
    match value {
        "object" => Ok(JsonValueType::Object),
        "array" => Ok(JsonValueType::Array),
        "string" => Ok(JsonValueType::String),
        "number" => Ok(JsonValueType::Number),
        "boolean" => Ok(JsonValueType::Boolean),
        "null" => Ok(JsonValueType::Null),
        _ => Err(TransformCompileError::InvalidPatchCondition),
    }
}

pub(super) const MAX_VALUE_EXPRESSION_DEPTH: usize = 32;
pub(super) const MAX_TEMPLATE_BYTES: usize = 4 * 1024;

pub(super) fn compile_value_expression(
    value: &Value,
    depth: usize,
) -> Result<JsonValueExpression, TransformCompileError> {
    if depth > MAX_VALUE_EXPRESSION_DEPTH {
        return Err(TransformCompileError::ValueExpressionTooDeep);
    }
    match value {
        Value::Array(values) => values
            .iter()
            .map(|value| compile_value_expression(value, depth + 1))
            .collect::<Result<Vec<_>, _>>()
            .map(|values| JsonValueExpression::Array(values.into())),
        Value::Object(object) if object.len() == 1 && object.contains_key("$ref") => {
            match object.get("$ref").and_then(Value::as_str) {
                Some("current") => Ok(JsonValueExpression::Current),
                _ => Err(TransformCompileError::InvalidValueExpression),
            }
        }
        Value::Object(object) if object.len() == 1 && object.contains_key("$template") => {
            let template = object
                .get("$template")
                .and_then(Value::as_str)
                .ok_or(TransformCompileError::InvalidValueExpression)?;
            if template.len() > MAX_TEMPLATE_BYTES {
                return Err(TransformCompileError::TemplateTooLong);
            }
            Ok(JsonValueExpression::Template(Arc::from(template)))
        }
        Value::Object(object) if object.len() == 1 && object.contains_key("$literal") => {
            Ok(JsonValueExpression::Literal(
                object
                    .get("$literal")
                    .cloned()
                    .expect("$literal marker was checked"),
            ))
        }
        Value::Object(object) => {
            let mut entries = Vec::with_capacity(object.len());
            for (key, value) in object {
                entries.push((
                    Arc::from(key.as_str()),
                    compile_value_expression(value, depth + 1)?,
                ));
            }
            Ok(JsonValueExpression::Object(entries.into()))
        }
        value => Ok(JsonValueExpression::Literal(value.clone())),
    }
}

pub(super) fn json_operations_conflict(
    left: &JsonPatchOperation,
    right: &JsonPatchOperation,
) -> bool {
    let left_path = operation_path(left);
    let right_path = operation_path(right);
    if !pointers_conflict(left_path, right_path) {
        return false;
    }
    !(left_path == right_path && operation_is_array_only(left) && operation_is_array_only(right))
}

pub(super) fn operation_is_array_only(operation: &JsonPatchOperation) -> bool {
    matches!(operation, JsonPatchOperation::Advanced(operation) if operation.is_array_operation())
}

pub(super) fn compile_sse_event_patches(
    value: Option<&Value>,
    api_format: ApiFormat,
    version: TransformDocumentVersion,
) -> Result<SseEventPatchPlan, TransformCompileError> {
    let Some(value) = value else {
        return Ok(SseEventPatchPlan::empty(api_format));
    };
    let entries = value
        .as_array()
        .ok_or(TransformCompileError::SseEventPatchesMustBeArray)?;
    match api_format {
        ApiFormat::OpenAiChatCompletions => {
            let mut seen = HashSet::new();
            let mut compiled = Vec::with_capacity(entries.len());
            for entry in entries {
                let object = sse_entry_object(entry)?;
                let event = parse_chat_completions_sse_event(object)?;
                if !seen.insert(event) {
                    return Err(TransformCompileError::DuplicateSseEvent);
                }
                compiled.push(ChatCompletionsSsePatchEntry {
                    event,
                    json: compile_patch(object.get("json"), PatchScope::Sse(api_format), version)?,
                });
            }
            Ok(SseEventPatchPlan::OpenAiChatCompletions {
                entries: compiled.into(),
            })
        }
        ApiFormat::OpenAiResponses => {
            let mut seen = HashSet::new();
            let mut compiled = Vec::with_capacity(entries.len());
            for entry in entries {
                let object = sse_entry_object(entry)?;
                let event = parse_responses_sse_event(object)?;
                if !seen.insert(event) {
                    return Err(TransformCompileError::DuplicateSseEvent);
                }
                compiled.push(ResponsesSsePatchEntry {
                    event,
                    json: compile_patch(object.get("json"), PatchScope::Sse(api_format), version)?,
                });
            }
            Ok(SseEventPatchPlan::OpenAiResponses {
                entries: compiled.into(),
            })
        }
        ApiFormat::OpenAiImages if entries.is_empty() => Ok(SseEventPatchPlan::OpenAiImages),
        ApiFormat::OpenAiImages => Err(TransformCompileError::UnsupportedSseEvent),
    }
}

pub(super) fn sse_entry_object(
    value: &Value,
) -> Result<&Map<String, Value>, TransformCompileError> {
    let object = value
        .as_object()
        .ok_or(TransformCompileError::SsePatchEntryMustBeObject)?;
    reject_unknown(object, &["event", "json"])?;
    if !object.contains_key("json") {
        return Err(TransformCompileError::SsePatchEntryMissingField);
    }
    Ok(object)
}

pub(super) fn parse_chat_completions_sse_event(
    object: &Map<String, Value>,
) -> Result<ChatCompletionsSseEvent, TransformCompileError> {
    match sse_event_name(object)? {
        "chat.completion.chunk" => Ok(ChatCompletionsSseEvent::ChatCompletionChunk),
        _ => Err(TransformCompileError::UnsupportedSseEvent),
    }
}

pub(super) fn parse_responses_sse_event(
    object: &Map<String, Value>,
) -> Result<ResponsesSseEvent, TransformCompileError> {
    match sse_event_name(object)? {
        "response.output_text.delta" => Ok(ResponsesSseEvent::ResponseOutputTextDelta),
        "response.refusal.delta" => Ok(ResponsesSseEvent::ResponseRefusalDelta),
        "response.function_call_arguments.delta" => {
            Ok(ResponsesSseEvent::ResponseFunctionCallArgumentsDelta)
        }
        "response.output_text.done" => Ok(ResponsesSseEvent::ResponseOutputTextDone),
        "response.completed" => Ok(ResponsesSseEvent::ResponseCompleted),
        _ => Err(TransformCompileError::UnsupportedSseEvent),
    }
}

pub(super) fn sse_event_name(object: &Map<String, Value>) -> Result<&str, TransformCompileError> {
    object
        .get("event")
        .and_then(Value::as_str)
        .ok_or(TransformCompileError::SsePatchEntryMissingField)
}

pub(super) fn parse_pointer(raw: &str) -> Result<JsonPointer, TransformCompileError> {
    if !raw.is_empty() && !raw.starts_with('/') {
        return Err(TransformCompileError::InvalidJsonPointer);
    }
    let mut tokens = Vec::new();
    for token in raw.split('/').skip(1) {
        let mut decoded = String::with_capacity(token.len());
        let mut chars = token.chars();
        while let Some(character) = chars.next() {
            if character != '~' {
                decoded.push(character);
                continue;
            }
            match chars.next() {
                Some('0') => decoded.push('~'),
                Some('1') => decoded.push('/'),
                _ => return Err(TransformCompileError::InvalidJsonPointer),
            }
        }
        tokens.push(Arc::<str>::from(decoded));
    }
    Ok(JsonPointer {
        raw: Arc::from(raw),
        tokens: tokens.into(),
    })
}

pub(super) fn validate_pointer(
    pointer: &JsonPointer,
    scope: PatchScope,
) -> Result<(), TransformCompileError> {
    if pointer.tokens().is_empty() {
        return Err(TransformCompileError::RootJsonPointer);
    }
    match scope {
        PatchScope::Request
            if pointer
                .tokens()
                .iter()
                .any(|token| matches!(token.as_ref(), "model" | "stream")) =>
        {
            Err(TransformCompileError::ProtectedJsonPath)
        }
        PatchScope::Request => Ok(()),
        PatchScope::Sse(api_format) if is_immutable_sse_path(pointer, api_format) => {
            Err(TransformCompileError::ProtectedSseJsonPath)
        }
        PatchScope::Sse(_) => Ok(()),
    }
}

pub(super) fn is_immutable_sse_path(pointer: &JsonPointer, api_format: ApiFormat) -> bool {
    let tokens = pointer.tokens();
    let Some(first) = tokens.first().map(AsRef::as_ref) else {
        return true;
    };
    match api_format {
        ApiFormat::OpenAiChatCompletions => {
            matches!(
                first,
                "id" | "object" | "created" | "model" | "service_tier" | "usage"
            ) || is_array_item_or_its_index(tokens, "choices")
                || tokens
                    .iter()
                    .any(|token| matches!(token.as_ref(), "id" | "index" | "item_id"))
        }
        ApiFormat::OpenAiResponses => {
            matches!(first, "type" | "sequence_number" | "service_tier" | "usage")
                || matches!(tokens, [response] if response.as_ref() == "response")
                || matches!(tokens, [response, field, ..]
                    if response.as_ref() == "response"
                        && matches!(field.as_ref(), "id" | "status" | "service_tier" | "usage"))
                || is_array_item_or_its_index(tokens, "output")
                || tokens.iter().any(|token| {
                    matches!(
                        token.as_ref(),
                        "id" | "item_id"
                            | "call_id"
                            | "response_id"
                            | "index"
                            | "output_index"
                            | "content_index"
                            | "type"
                            | "sequence_number"
                    )
                })
        }
        ApiFormat::OpenAiImages => true,
    }
}

pub(super) fn is_array_item_or_its_index(tokens: &[Arc<str>], array: &str) -> bool {
    tokens
        .iter()
        .position(|token| token.as_ref() == array)
        .is_some_and(|position| tokens.len() <= position + 2)
}

pub(super) fn pointers_conflict(left: &JsonPointer, right: &JsonPointer) -> bool {
    left.tokens.len() <= right.tokens.len()
        && left
            .tokens
            .iter()
            .zip(right.tokens.iter())
            .all(|(a, b)| a == b)
        || right.tokens.len() <= left.tokens.len()
            && right
                .tokens
                .iter()
                .zip(left.tokens.iter())
                .all(|(a, b)| a == b)
}

pub(super) fn checked_header(
    raw: &str,
    scope: HeaderScope,
) -> Result<HeaderName, TransformCompileError> {
    let name = HeaderName::from_bytes(raw.as_bytes())
        .map_err(|_| TransformCompileError::InvalidHeaderName)?;
    if is_protected_header(name.as_str(), scope) {
        return Err(TransformCompileError::ProtectedHeader);
    }
    Ok(name)
}

pub(super) fn is_protected_header(name: &str, scope: HeaderScope) -> bool {
    if crate::request_policy::header_is_hop_by_hop(name) {
        return true;
    }
    match scope {
        HeaderScope::Request => crate::request_policy::request_header_is_protected(name),
        HeaderScope::Response => {
            matches!(
                name,
                "content-length" | "content-type" | "set-cookie" | "content-encoding"
            )
        }
    }
}

pub(super) fn parse_format(value: Option<&str>) -> Result<ApiFormat, TransformCompileError> {
    match value {
        Some("open_ai_chat_completions") => Ok(ApiFormat::OpenAiChatCompletions),
        Some("open_ai_responses") => Ok(ApiFormat::OpenAiResponses),
        Some("open_ai_images") => Ok(ApiFormat::OpenAiImages),
        _ => Err(TransformCompileError::InvalidApiFormat),
    }
}

#[derive(Clone, Copy)]
pub(super) enum TransformDocumentVersion {
    V1,
    V2,
}

pub(super) fn parse_document_version(
    value: Option<&Value>,
) -> Result<TransformDocumentVersion, TransformCompileError> {
    match value.and_then(Value::as_u64) {
        Some(1) => Ok(TransformDocumentVersion::V1),
        Some(2) => Ok(TransformDocumentVersion::V2),
        _ => Err(TransformCompileError::UnsupportedVersion),
    }
}

pub(super) fn reject_unknown(
    object: &Map<String, Value>,
    allowed: &[&str],
) -> Result<(), TransformCompileError> {
    if object.keys().any(|key| !allowed.contains(&key.as_str())) {
        Err(TransformCompileError::UnknownField)
    } else {
        Ok(())
    }
}

#[derive(Clone, Copy)]
pub(super) enum HeaderScope {
    Request,
    Response,
}

#[derive(Clone, Copy)]
pub(super) enum PatchScope {
    Request,
    Sse(ApiFormat),
}

#[derive(Debug, Error)]
pub enum TransformCompileError {
    #[error("transform document must be a JSON object")]
    DocumentMustBeObject,
    #[error("transform document contains an unknown field")]
    UnknownField,
    #[error("transform document must use version 1 or 2")]
    UnsupportedVersion,
    #[error("transform document has an invalid API format")]
    InvalidApiFormat,
    #[error("transform document API format does not match its channel")]
    FormatMismatch,
    #[error("header plan must be an object")]
    HeaderPlanMustBeObject,
    #[error("header set must be an object")]
    HeaderSetMustBeObject,
    #[error("header remove must be an array")]
    HeaderRemoveMustBeArray,
    #[error("header rename must be an object")]
    HeaderRenameMustBeObject,
    #[error("header name must be a string")]
    HeaderNameMustBeString,
    #[error("header value must be a string")]
    HeaderValueMustBeString,
    #[error("invalid header name")]
    InvalidHeaderName,
    #[error("invalid header value")]
    InvalidHeaderValue,
    #[error("transform operates on a protected header")]
    ProtectedHeader,
    #[error("duplicate or conflicting header operation")]
    ConflictingHeaderOperation,
    #[error("JSON patch must be an array")]
    PatchMustBeArray,
    #[error("JSON patch operation must be an object")]
    PatchOperationMustBeObject,
    #[error("JSON patch operation is missing a required field")]
    PatchOperationMissingField,
    #[error("unsupported JSON patch operation")]
    UnsupportedPatchOperation,
    #[error("JSON patch add and replace require a value")]
    PatchValueRequired,
    #[error("JSON patch remove cannot have a value")]
    PatchValueForbidden,
    #[error("JSON patch array operation has an invalid or missing index")]
    PatchIndexRequired,
    #[error("JSON patch operation must not have an index")]
    PatchIndexForbidden,
    #[error("JSON patch condition must be an object")]
    PatchConditionMustBeObject,
    #[error("JSON patch condition must contain exactly one supported predicate")]
    PatchConditionMustHaveOnePredicate,
    #[error("JSON patch condition is invalid")]
    InvalidPatchCondition,
    #[error("JSON patch condition cannot run this operation against a missing target")]
    IncompatiblePatchCondition,
    #[error("JSON patch value expression is invalid")]
    InvalidValueExpression,
    #[error("JSON patch value expression is too deeply nested")]
    ValueExpressionTooDeep,
    #[error("JSON patch template is too long")]
    TemplateTooLong,
    #[error("invalid JSON Pointer")]
    InvalidJsonPointer,
    #[error("JSON patch cannot target the document root")]
    RootJsonPointer,
    #[error("transform operates on protected model or stream JSON data")]
    ProtectedJsonPath,
    #[error("duplicate or conflicting JSON patch operation")]
    ConflictingJsonOperation,
    #[error("template and channel JSON patch layers are incompatible")]
    IncompatibleJsonPatchLayers,
    #[error("SSE event patches must be an array")]
    SseEventPatchesMustBeArray,
    #[error("SSE patch entry must be an object")]
    SsePatchEntryMustBeObject,
    #[error("SSE patch entry is missing a required field")]
    SsePatchEntryMissingField,
    #[error("SSE event is not allowed for this API format")]
    UnsupportedSseEvent,
    #[error("SSE patch document contains a duplicate event selector")]
    DuplicateSseEvent,
    #[error("SSE transform operates on an immutable event envelope field")]
    ProtectedSseJsonPath,
}
