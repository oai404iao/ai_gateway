//! Incremental projection of common JSON responses. This is not a JSON validator.

use crate::MAX_USAGE_BYTES;
use serde_json::Value;

pub const MAX_MODEL_CHARS: usize = 300;
const MAX_SERVICE_TIER_JSON_STRING_BYTES: usize = 64;

#[derive(Debug, PartialEq)]
pub enum JsonField {
    Model(String),
    ServiceTier(String),
    Usage(Value),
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
pub struct GeneralJsonScanner {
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

impl GeneralJsonScanner {
    /// Advances the input slice up to the next field. Drain until `None` before
    /// supplying another chunk. No input reference survives the call.
    pub fn next_field(&mut self, bytes: &mut &[u8]) -> Option<JsonField> {
        if self.disabled {
            *bytes = &[];
            return None;
        }
        while let Some((byte, rest)) = bytes.split_first() {
            *bytes = rest;
            if let Some(capture) = &mut self.capture {
                if capture.bytes.len() == MAX_USAGE_BYTES {
                    self.capture = None;
                    self.disabled = true;
                    return Some(JsonField::Usage(Value::Null));
                }
                if let Some(value) = capture.push(*byte) {
                    self.capture = None;
                    return Some(JsonField::Usage(
                        serde_json::from_slice(&value).unwrap_or(Value::Null),
                    ));
                }
                continue;
            }
            if let Some(string_capture) = &mut self.string_capture {
                match string_capture.push(*byte) {
                    StringCaptureStep::InProgress => continue,
                    StringCaptureStep::Complete(raw) => {
                        let field = string_capture.field;
                        self.string_capture = None;
                        if let Ok(value) = serde_json::from_slice(&raw) {
                            return Some(match field {
                                StringField::Model => JsonField::Model(value),
                                StringField::ServiceTier => JsonField::ServiceTier(value),
                            });
                        }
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
            let mut invalid_usage = false;
            if self.expecting_value {
                if byte.is_ascii_whitespace() {
                    continue;
                }
                self.expecting_value = false;
                match self.pending_field.take() {
                    Some(TopLevelField::Usage) => {
                        if *byte == b'{' {
                            self.capture = Some(JsonObjectCapture::new(*byte));
                            continue;
                        }
                        invalid_usage = true;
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
            if invalid_usage {
                return Some(JsonField::Usage(Value::Null));
            }
        }
        None
    }

    fn push_key(&mut self, byte: u8) {
        if self.key.len() < b"service_tier".len() {
            self.key.push(byte);
        } else {
            self.reading_key = false;
        }
    }

    pub fn finish(&mut self) -> Option<JsonField> {
        let pending_usage = self.capture.is_some()
            || (self.pending_field == Some(TopLevelField::Usage)
                && (self.expecting_value || self.expecting_colon));
        if !self.disabled && pending_usage {
            self.capture = None;
            self.disabled = true;
            Some(JsonField::Usage(Value::Null))
        } else {
            None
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
    fn new(first: u8) -> Self {
        Self {
            bytes: vec![first],
            depth: 1,
            in_string: false,
            escaped: false,
        }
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

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn project(chunks: &[&[u8]]) -> Vec<JsonField> {
        let mut scanner = GeneralJsonScanner::default();
        let mut fields = Vec::new();
        for mut input in chunks.iter().copied() {
            while let Some(field) = scanner.next_field(&mut input) {
                fields.push(field);
            }
            assert!(input.is_empty());
        }
        fields.extend(scanner.finish());
        assert_eq!(scanner.finish(), None);
        fields
    }

    #[test]
    fn every_split_preserves_metadata_and_skips_payload_decoys() {
        let body = r#"{"output":[{"model":"decoy","usage":{}}],"model":"小\"模型","usage":{"input_tokens":0,"output_tokens":1},"service_tier":"priority"}"#.as_bytes();
        for split in 0..=body.len() {
            let (a, b) = body.split_at(split);
            assert_eq!(
                project(&[a, b]),
                [
                    JsonField::Model("小\"模型".into()),
                    JsonField::Usage(json!({"input_tokens":0,"output_tokens":1})),
                    JsonField::ServiceTier("priority".into())
                ],
                "split {split}"
            );
        }
    }

    #[test]
    fn malformed_and_unfinished_usage_invalidate_previous_counters() {
        assert_eq!(
            project(&[br#"{"usage":{},"usage":[{"model":"decoy"}],"model":"real","usage":{"#]),
            [
                JsonField::Usage(json!({})),
                JsonField::Usage(Value::Null),
                JsonField::Model("real".into()),
                JsonField::Usage(Value::Null)
            ]
        );
    }
}
