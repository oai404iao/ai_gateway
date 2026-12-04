use super::*;

#[derive(Clone)]
pub struct TransformPlan {
    pub(super) api_format: ApiFormat,
    pub(super) request_headers: HeaderPlan,
    pub(super) response_headers: HeaderPlan,
    pub(super) request_json: JsonPatchPlan,
    pub(super) sse_event_patches: SseEventPatchPlan,
}

impl fmt::Debug for TransformPlan {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("TransformPlan")
            .field("api_format", &self.api_format)
            .field(
                "request_header_operations",
                &self.request_headers.operations.len(),
            )
            .field(
                "response_header_operations",
                &self.response_headers.operations.len(),
            )
            .field(
                "request_json_operations",
                &self.request_json.operations.len(),
            )
            .field("sse_event_patches", &self.sse_event_patches)
            .finish()
    }
}

impl TransformPlan {
    #[must_use]
    pub fn noop(api_format: ApiFormat) -> Self {
        Self {
            api_format,
            request_headers: HeaderPlan::default(),
            response_headers: HeaderPlan::default(),
            request_json: JsonPatchPlan::default(),
            sse_event_patches: SseEventPatchPlan::empty(api_format),
        }
    }

    #[must_use]
    pub fn api_format(&self) -> ApiFormat {
        self.api_format
    }

    #[must_use]
    pub fn request_headers(&self) -> &HeaderPlan {
        &self.request_headers
    }

    #[must_use]
    pub fn response_headers(&self) -> &HeaderPlan {
        &self.response_headers
    }

    #[must_use]
    pub fn request_json(&self) -> &JsonPatchPlan {
        &self.request_json
    }

    #[must_use]
    pub fn sse_event_patches(&self) -> &SseEventPatchPlan {
        &self.sse_event_patches
    }

    /// Combines layers in their execution order: `defaults` then `override`.
    pub fn compose(defaults: &Self, override_plan: &Self) -> Result<Self, TransformCompileError> {
        if defaults.api_format != override_plan.api_format {
            return Err(TransformCompileError::FormatMismatch);
        }
        reject_removed_ancestors(&defaults.request_json, &override_plan.request_json)?;
        reject_sse_removed_ancestors(
            &defaults.sse_event_patches,
            &override_plan.sse_event_patches,
        )?;
        Ok(Self {
            api_format: defaults.api_format,
            request_headers: defaults
                .request_headers
                .append(&override_plan.request_headers),
            response_headers: defaults
                .response_headers
                .append(&override_plan.response_headers),
            request_json: defaults.request_json.append(&override_plan.request_json),
            sse_event_patches: defaults
                .sse_event_patches
                .append(&override_plan.sse_event_patches),
        })
    }
}

#[derive(Clone, Default)]
pub struct HeaderPlan {
    pub(super) operations: Arc<[HeaderOperation]>,
}
impl fmt::Debug for HeaderPlan {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("HeaderPlan")
            .field("operation_count", &self.operations.len())
            .finish()
    }
}
impl HeaderPlan {
    #[must_use]
    pub fn operations(&self) -> &[HeaderOperation] {
        &self.operations
    }

    pub(super) fn append(&self, other: &Self) -> Self {
        let mut operations = Vec::with_capacity(self.operations.len() + other.operations.len());
        operations.extend_from_slice(&self.operations);
        operations.extend_from_slice(&other.operations);
        Self {
            operations: operations.into(),
        }
    }

    /// Applies the already compiled operations in their declared order.
    pub fn apply(&self, headers: &mut HeaderMap) -> Result<(), TransformApplyError> {
        apply_header_plan(headers, self)
    }

    /// Applies this plan to upstream response headers using response-specific
    /// protected-header rules.
    pub fn apply_to_response(&self, headers: &mut HeaderMap) -> Result<(), TransformApplyError> {
        apply_response_header_plan(headers, self)
    }
}

#[derive(Clone)]
pub enum HeaderOperation {
    Set {
        name: HeaderName,
        value: HeaderValue,
    },
    Remove {
        name: HeaderName,
    },
    Rename {
        from: HeaderName,
        to: HeaderName,
    },
}
impl fmt::Debug for HeaderOperation {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Set { .. } => formatter.write_str("HeaderOperation::Set(<redacted>)"),
            Self::Remove { .. } => formatter.write_str("HeaderOperation::Remove(<redacted>)"),
            Self::Rename { .. } => formatter.write_str("HeaderOperation::Rename(<redacted>)"),
        }
    }
}

#[derive(Clone, Default)]
pub struct JsonPatchPlan {
    pub(super) operations: Arc<[JsonPatchOperation]>,
}
impl fmt::Debug for JsonPatchPlan {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("JsonPatchPlan")
            .field("operation_count", &self.operations.len())
            .finish()
    }
}
impl JsonPatchPlan {
    #[must_use]
    pub fn operations(&self) -> &[JsonPatchOperation] {
        &self.operations
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.operations.is_empty()
    }

    pub(super) fn append(&self, other: &Self) -> Self {
        let mut operations = Vec::with_capacity(self.operations.len() + other.operations.len());
        operations.extend_from_slice(&self.operations);
        operations.extend_from_slice(&other.operations);
        Self {
            operations: operations.into(),
        }
    }

    /// Applies the already compiled patch operations, retaining exact bytes for
    /// an empty plan.
    pub fn apply(&self, body: Bytes) -> Result<Bytes, TransformApplyError> {
        apply_json_patch_plan(body, self)
    }
}

/// Applies a compiled request-header plan. Header names are revalidated here so
/// execution remains safe even if an invalid plan is constructed internally.
pub fn apply_header_plan(
    headers: &mut HeaderMap,
    plan: &HeaderPlan,
) -> Result<(), TransformApplyError> {
    apply_header_plan_in_scope(headers, plan, HeaderScope::Request)
}

/// Applies a compiled response-header plan before upstream hop-by-hop cleanup.
pub fn apply_response_header_plan(
    headers: &mut HeaderMap,
    plan: &HeaderPlan,
) -> Result<(), TransformApplyError> {
    apply_header_plan_in_scope(headers, plan, HeaderScope::Response)
}

pub(super) fn apply_header_plan_in_scope(
    headers: &mut HeaderMap,
    plan: &HeaderPlan,
    scope: HeaderScope,
) -> Result<(), TransformApplyError> {
    let connection_names = connection_header_names(headers);
    for operation in plan.operations() {
        match operation {
            HeaderOperation::Set { name, value } => {
                ensure_runtime_header_allowed(name, &connection_names, scope)?;
                headers.insert(name.clone(), value.clone());
            }
            HeaderOperation::Remove { name } => {
                ensure_runtime_header_allowed(name, &connection_names, scope)?;
                headers.remove(name);
            }
            HeaderOperation::Rename { from, to } => {
                ensure_runtime_header_allowed(from, &connection_names, scope)?;
                ensure_runtime_header_allowed(to, &connection_names, scope)?;
                let values = headers.get_all(from).iter().cloned().collect::<Vec<_>>();
                if values.is_empty() {
                    continue;
                }
                headers.remove(from);
                for value in values {
                    headers.append(to.clone(), value);
                }
            }
        }
    }
    Ok(())
}

/// Applies a compiled JSON Patch plan atomically. An empty plan returns the
/// original `Bytes` unchanged and does not parse or serialize it.
pub fn apply_json_patch_plan(
    body: Bytes,
    plan: &JsonPatchPlan,
) -> Result<Bytes, TransformApplyError> {
    if plan.is_empty() {
        return Ok(body);
    }

    let document =
        serde_json::from_slice(&body).map_err(|_| TransformApplyError::InvalidJsonBody)?;
    let document = apply_json_patch_value_owned(document, plan)?;
    serde_json::to_vec(&document)
        .map(Bytes::from)
        .map_err(|_| TransformApplyError::SerializationFailed)
}

/// Applies a compiled plan to a parsed document. SSE processing uses this to
/// parse an event once while applying matching entries in their stored order.
pub fn apply_json_patch_value(
    document: &mut Value,
    plan: &JsonPatchPlan,
) -> Result<(), TransformApplyError> {
    *document = apply_json_patch_value_owned(document.clone(), plan)?;
    Ok(())
}

/// Applies a compiled plan directly to an owned `Value` without cloning it.
pub(crate) fn apply_json_patch_value_owned(
    mut document: Value,
    plan: &JsonPatchPlan,
) -> Result<Value, TransformApplyError> {
    for operation in plan.operations() {
        apply_json_patch_operation(&mut document, operation)?;
    }
    Ok(document)
}

pub(super) fn apply_json_patch_operation(
    document: &mut Value,
    operation: &JsonPatchOperation,
) -> Result<(), TransformApplyError> {
    match operation {
        JsonPatchOperation::Add { path, value } => apply_static_patch(
            document,
            PatchOperation::Add(AddOperation {
                path: runtime_pointer(path)?,
                value: value.clone(),
            }),
        ),
        JsonPatchOperation::Replace { path, value } => apply_static_patch(
            document,
            PatchOperation::Replace(ReplaceOperation {
                path: runtime_pointer(path)?,
                value: value.clone(),
            }),
        ),
        JsonPatchOperation::Remove { path } => apply_static_patch(
            document,
            PatchOperation::Remove(RemoveOperation {
                path: runtime_pointer(path)?,
            }),
        ),
        JsonPatchOperation::Advanced(operation) => apply_advanced_patch(document, operation),
    }
}

pub(super) fn apply_static_patch(
    document: &mut Value,
    operation: PatchOperation,
) -> Result<(), TransformApplyError> {
    json_patch::patch(document, &[operation]).map_err(|_| TransformApplyError::PatchFailed)
}

pub(super) fn runtime_pointer(pointer: &JsonPointer) -> Result<PointerBuf, TransformApplyError> {
    PointerBuf::parse(pointer.as_str()).map_err(|_| TransformApplyError::InvalidJsonPointer)
}

/// Parses the header names declared by one `Connection` header field value.
///
/// Values are split and ASCII-trimmed as bytes so an opaque non-UTF-8 token
/// does not discard valid neighboring tokens.
pub(crate) fn parse_connection_header_names(
    value: &HeaderValue,
) -> impl Iterator<Item = HeaderName> + '_ {
    value
        .as_bytes()
        .split(|byte| *byte == b',')
        .map(trim_ascii_bytes)
        .filter_map(|name| HeaderName::from_bytes(name).ok())
}

pub(super) fn connection_header_names(headers: &HeaderMap) -> HashSet<HeaderName> {
    headers
        .get_all("connection")
        .iter()
        .flat_map(parse_connection_header_names)
        .collect()
}

pub(super) fn trim_ascii_bytes(bytes: &[u8]) -> &[u8] {
    let Some(start) = bytes.iter().position(|byte| !byte.is_ascii_whitespace()) else {
        return bytes;
    };
    let end = bytes
        .iter()
        .rposition(|byte| !byte.is_ascii_whitespace())
        .expect("a non-empty byte slice with a non-whitespace byte has an end");
    &bytes[start..=end]
}

pub(super) fn ensure_runtime_header_allowed(
    name: &HeaderName,
    connection_names: &HashSet<HeaderName>,
    scope: HeaderScope,
) -> Result<(), TransformApplyError> {
    if is_protected_header(name.as_str(), scope) || connection_names.contains(name) {
        Err(TransformApplyError::ProtectedHeader)
    } else {
        Ok(())
    }
}

/// Safe execution failures. Variants deliberately contain no configuration,
/// header, pointer, document, credential, or upstream data.
#[derive(Debug, Error)]
pub enum TransformApplyError {
    #[error("transform operates on a protected header")]
    ProtectedHeader,
    #[error("transform JSON body is invalid")]
    InvalidJsonBody,
    #[error("transform JSON pointer is invalid")]
    InvalidJsonPointer,
    #[error("transform JSON patch could not be applied")]
    PatchFailed,
    #[error("transform JSON body could not be serialized")]
    SerializationFailed,
    #[error("SSE event frame exceeds the configured limit")]
    SseFrameTooLarge,
}

#[derive(Clone)]
pub enum JsonPatchOperation {
    Add { path: JsonPointer, value: Value },
    Replace { path: JsonPointer, value: Value },
    Remove { path: JsonPointer },
    Advanced(AdvancedJsonOperation),
}
impl fmt::Debug for JsonPatchOperation {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Add { .. } => formatter.write_str("JsonPatchOperation::Add(<redacted>)"),
            Self::Replace { .. } => formatter.write_str("JsonPatchOperation::Replace(<redacted>)"),
            Self::Remove { .. } => formatter.write_str("JsonPatchOperation::Remove(<redacted>)"),
            Self::Advanced(..) => formatter.write_str("JsonPatchOperation::Advanced(<redacted>)"),
        }
    }
}

/// Version-two JSON rewrite operations. They remain deliberately bounded:
/// values can only reference the operation target, conditions can only inspect
/// the operation target, and there is no arbitrary expression evaluation.
#[derive(Clone)]
pub enum AdvancedJsonOperation {
    Add {
        path: JsonPointer,
        value: JsonValueExpression,
        when: Option<JsonCondition>,
    },
    Replace {
        path: JsonPointer,
        value: JsonValueExpression,
        when: Option<JsonCondition>,
    },
    Remove {
        path: JsonPointer,
        when: Option<JsonCondition>,
    },
    ArrayAppend {
        path: JsonPointer,
        value: JsonValueExpression,
        when: Option<JsonCondition>,
    },
    ArrayPrepend {
        path: JsonPointer,
        value: JsonValueExpression,
        when: Option<JsonCondition>,
    },
    ArrayInsert {
        path: JsonPointer,
        index: usize,
        value: JsonValueExpression,
        when: Option<JsonCondition>,
    },
    ArrayRemove {
        path: JsonPointer,
        index: usize,
        when: Option<JsonCondition>,
    },
    Merge {
        path: JsonPointer,
        value: JsonValueExpression,
        when: Option<JsonCondition>,
    },
}
impl fmt::Debug for AdvancedJsonOperation {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("AdvancedJsonOperation(<redacted>)")
    }
}
impl AdvancedJsonOperation {
    pub(super) fn path(&self) -> &JsonPointer {
        match self {
            Self::Add { path, .. }
            | Self::Replace { path, .. }
            | Self::Remove { path, .. }
            | Self::ArrayAppend { path, .. }
            | Self::ArrayPrepend { path, .. }
            | Self::ArrayInsert { path, .. }
            | Self::ArrayRemove { path, .. }
            | Self::Merge { path, .. } => path,
        }
    }

    pub(super) fn when(&self) -> Option<&JsonCondition> {
        match self {
            Self::Add { when, .. }
            | Self::Replace { when, .. }
            | Self::Remove { when, .. }
            | Self::ArrayAppend { when, .. }
            | Self::ArrayPrepend { when, .. }
            | Self::ArrayInsert { when, .. }
            | Self::ArrayRemove { when, .. }
            | Self::Merge { when, .. } => when.as_ref(),
        }
    }

    pub(super) fn value(&self) -> Option<&JsonValueExpression> {
        match self {
            Self::Add { value, .. }
            | Self::Replace { value, .. }
            | Self::ArrayAppend { value, .. }
            | Self::ArrayPrepend { value, .. }
            | Self::ArrayInsert { value, .. }
            | Self::Merge { value, .. } => Some(value),
            Self::Remove { .. } | Self::ArrayRemove { .. } => None,
        }
    }

    pub(super) fn is_array_operation(&self) -> bool {
        matches!(
            self,
            Self::ArrayAppend { .. }
                | Self::ArrayPrepend { .. }
                | Self::ArrayInsert { .. }
                | Self::ArrayRemove { .. }
        )
    }

    pub(super) fn is_remove(&self) -> bool {
        matches!(self, Self::Remove { .. })
    }

    pub(super) fn can_create_target(&self) -> bool {
        matches!(self, Self::Add { .. })
    }

    pub(super) fn requires_existing_target(&self) -> bool {
        !self.can_create_target()
    }
}

/// A bounded value expression used by version-two operations.
#[derive(Clone)]
pub enum JsonValueExpression {
    Literal(Value),
    Current,
    Template(Arc<str>),
    Array(Arc<[JsonValueExpression]>),
    Object(Arc<[(Arc<str>, JsonValueExpression)]>),
}
impl fmt::Debug for JsonValueExpression {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("JsonValueExpression(<redacted>)")
    }
}
impl JsonValueExpression {
    pub(super) fn resolve(&self, current: Option<&Value>) -> Result<Value, TransformApplyError> {
        match self {
            Self::Literal(value) => Ok(value.clone()),
            Self::Current => current.cloned().ok_or(TransformApplyError::PatchFailed),
            Self::Template(template) => {
                let replacement = if template.contains("{{value}}") {
                    render_template_value(current.ok_or(TransformApplyError::PatchFailed)?)?
                } else {
                    String::new()
                };
                Ok(Value::String(template.replace("{{value}}", &replacement)))
            }
            Self::Array(items) => items
                .iter()
                .map(|item| item.resolve(current))
                .collect::<Result<Vec<_>, _>>()
                .map(Value::Array),
            Self::Object(entries) => {
                let mut object = Map::with_capacity(entries.len());
                for (key, value) in entries.iter() {
                    object.insert(key.to_string(), value.resolve(current)?);
                }
                Ok(Value::Object(object))
            }
        }
    }
}

pub(super) fn render_template_value(value: &Value) -> Result<String, TransformApplyError> {
    match value {
        Value::String(value) => Ok(value.clone()),
        value => serde_json::to_string(value).map_err(|_| TransformApplyError::SerializationFailed),
    }
}

/// One condition over the existing value at an operation's target path.
#[derive(Clone)]
pub enum JsonCondition {
    Exists(bool),
    Type(JsonValueType),
    Equals(Value),
}
impl fmt::Debug for JsonCondition {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("JsonCondition(<redacted>)")
    }
}
impl JsonCondition {
    pub(super) fn matches(&self, current: Option<&Value>) -> bool {
        match self {
            Self::Exists(expected) => current.is_some() == *expected,
            Self::Type(expected) => current.is_some_and(|value| expected.matches(value)),
            Self::Equals(expected) => current == Some(expected),
        }
    }
}

#[derive(Clone, Copy)]
pub enum JsonValueType {
    Object,
    Array,
    String,
    Number,
    Boolean,
    Null,
}
impl fmt::Debug for JsonValueType {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("JsonValueType(<redacted>)")
    }
}
impl JsonValueType {
    pub(super) fn matches(self, value: &Value) -> bool {
        match self {
            Self::Object => value.is_object(),
            Self::Array => value.is_array(),
            Self::String => value.is_string(),
            Self::Number => value.is_number(),
            Self::Boolean => value.is_boolean(),
            Self::Null => value.is_null(),
        }
    }
}

pub(super) fn apply_advanced_patch(
    document: &mut Value,
    operation: &AdvancedJsonOperation,
) -> Result<(), TransformApplyError> {
    let path = operation.path();
    let current = document.pointer(path.as_str());
    if operation
        .when()
        .is_some_and(|condition| !condition.matches(current))
    {
        return Ok(());
    }
    let value = operation
        .value()
        .map(|expression| expression.resolve(current))
        .transpose()?;

    match operation {
        AdvancedJsonOperation::Add { .. } => apply_static_patch(
            document,
            PatchOperation::Add(AddOperation {
                path: runtime_pointer(path)?,
                value: value.expect("advanced add has a value expression"),
            }),
        ),
        AdvancedJsonOperation::Replace { .. } => apply_static_patch(
            document,
            PatchOperation::Replace(ReplaceOperation {
                path: runtime_pointer(path)?,
                value: value.expect("advanced replace has a value expression"),
            }),
        ),
        AdvancedJsonOperation::Remove { .. } => apply_static_patch(
            document,
            PatchOperation::Remove(RemoveOperation {
                path: runtime_pointer(path)?,
            }),
        ),
        AdvancedJsonOperation::ArrayAppend { .. } => {
            let array = target_array_mut(document, path)?;
            array.push(value.expect("advanced array append has a value expression"));
            Ok(())
        }
        AdvancedJsonOperation::ArrayPrepend { .. } => {
            let array = target_array_mut(document, path)?;
            array.insert(
                0,
                value.expect("advanced array prepend has a value expression"),
            );
            Ok(())
        }
        AdvancedJsonOperation::ArrayInsert { index, .. } => {
            let array = target_array_mut(document, path)?;
            if *index > array.len() {
                return Err(TransformApplyError::PatchFailed);
            }
            array.insert(
                *index,
                value.expect("advanced array insert has a value expression"),
            );
            Ok(())
        }
        AdvancedJsonOperation::ArrayRemove { index, .. } => {
            let array = target_array_mut(document, path)?;
            if *index >= array.len() {
                return Err(TransformApplyError::PatchFailed);
            }
            array.remove(*index);
            Ok(())
        }
        AdvancedJsonOperation::Merge { .. } => {
            let mut incoming = value
                .expect("advanced merge has a value expression")
                .as_object()
                .cloned()
                .ok_or(TransformApplyError::PatchFailed)?;
            let target = document
                .pointer_mut(path.as_str())
                .and_then(Value::as_object_mut)
                .ok_or(TransformApplyError::PatchFailed)?;
            target.append(&mut incoming);
            Ok(())
        }
    }
}

pub(super) fn target_array_mut<'a>(
    document: &'a mut Value,
    path: &JsonPointer,
) -> Result<&'a mut Vec<Value>, TransformApplyError> {
    document
        .pointer_mut(path.as_str())
        .and_then(Value::as_array_mut)
        .ok_or(TransformApplyError::PatchFailed)
}

#[derive(Clone, Eq, Hash, PartialEq)]
pub struct JsonPointer {
    pub(super) raw: Arc<str>,
    pub(super) tokens: Arc<[Arc<str>]>,
}
impl fmt::Debug for JsonPointer {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("JsonPointer(<redacted>)")
    }
}
impl JsonPointer {
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.raw
    }

    #[must_use]
    pub fn tokens(&self) -> &[Arc<str>] {
        &self.tokens
    }
}
