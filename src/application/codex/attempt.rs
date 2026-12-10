//! Credential-bound host context for externally implemented Codex attempts.

use std::sync::{Arc, OnceLock};

use ai_gateway_connector_host::PluginError;
use axum::http::{HeaderMap, HeaderValue};
use serde_json::{Value, json};
use uuid::Uuid;

use crate::domain::ApiOperation;

use super::{CodexConnectorService, CompiledCodexCredential};

enum BoundResponseRouting {
    Invalid,
    Valid {
        model: String,
        body_service_tier: Option<String>,
    },
}

pub(crate) const LEGACY_CODEX_CONTEXT_HEADERS: &[&str] =
    &["session-id", "thread-id", "x-codex-window-id"];

pub(crate) struct CodexAttempt {
    credential: Arc<CompiledCodexCredential>,
    service: CodexConnectorService,
    routing_state: OnceLock<BoundResponseRouting>,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum CodexAttemptError {
    StreamingRequired,
    SearchStreamingUnsupported,
    ImageStreamingUnsupported,
    UnsupportedOperation,
    InvalidRequestBody,
    InvalidTarget,
    InvalidCredentials,
    PolicyRejected {
        code: &'static str,
        param: &'static str,
    },
}

impl CodexAttempt {
    pub(crate) fn new(
        credential: Arc<CompiledCodexCredential>,
        service: CodexConnectorService,
    ) -> Self {
        Self {
            credential,
            service,
            routing_state: OnceLock::new(),
        }
    }

    pub(crate) fn bind_response_routing(
        &self,
        operation: ApiOperation,
        body: &Value,
    ) -> Result<(), CodexAttemptError> {
        if matches!(
            operation,
            ApiOperation::Responses | ApiOperation::ResponsesWebSocket
        ) {
            self.routing_state
                .set(parse_response_routing_state(body))
                .map_err(|_| CodexAttemptError::InvalidRequestBody)?;
        }
        Ok(())
    }

    pub(crate) fn add_credentials(&self, metadata: &mut Value) {
        metadata["access_token"] = json!(self.credential.access_token());
        metadata["account_id"] = json!(self.credential.account_id());
        metadata["is_fedramp"] = json!(self.credential.is_fedramp());
    }

    pub(crate) fn validate_headers(
        &self,
        headers: &mut HeaderMap,
    ) -> Result<(), CodexAttemptError> {
        if !super::credential_headers_match(
            headers,
            Some(self.credential.access_token()),
            self.credential.account_id(),
            self.credential.is_fedramp(),
        ) {
            return Err(CodexAttemptError::InvalidCredentials);
        }
        // The pinned plugin relies on the host to generate the hint from the validated request.
        headers.remove("x-codex-routing-hint");
        if let Some(state) = self.routing_state.get()
            && let Some(hint) = build_response_routing_hint(state, headers)
        {
            headers.insert("x-codex-routing-hint", hint);
        }
        Ok(())
    }

    pub(crate) fn credential_id(&self) -> Uuid {
        self.credential.credential_id()
    }

    pub(crate) fn report_unauthorized(&self) {
        let service = self.service.clone();
        let credential_id = self.credential_id();
        let refresh_generation = self.credential.refresh_generation();
        tokio::spawn(async move {
            service
                .report_unauthorized(credential_id, refresh_generation)
                .await;
        });
    }
}

fn is_valid_routing_hint_component(s: &str) -> bool {
    !s.is_empty()
        && s.bytes()
            .all(|b| b.is_ascii_graphic() && !matches!(b, b';' | b'='))
}

fn parse_response_routing_state(body: &Value) -> BoundResponseRouting {
    let Some(model) = body["model"]
        .as_str()
        .filter(|s| is_valid_routing_hint_component(s))
    else {
        return BoundResponseRouting::Invalid;
    };
    let body_service_tier = match &body["service_tier"] {
        Value::Null => None,
        tier => match tier.as_str().filter(|s| is_valid_routing_hint_component(s)) {
            Some(valid) => Some(valid.to_owned()),
            None => return BoundResponseRouting::Invalid,
        },
    };
    BoundResponseRouting::Valid {
        model: model.to_owned(),
        body_service_tier,
    }
}

fn build_response_routing_hint(
    state: &BoundResponseRouting,
    headers: &HeaderMap,
) -> Option<HeaderValue> {
    let BoundResponseRouting::Valid {
        model,
        body_service_tier,
    } = state
    else {
        return None;
    };
    let hint = if let Some(tier) = body_service_tier {
        format!("model={model};tier={tier}")
    } else if let Some(header_value) = headers.get("openai-service-tier") {
        let trimmed = header_value.to_str().ok()?.trim();
        if !is_valid_routing_hint_component(trimmed) {
            return None;
        }
        format!("model={model};tier={trimmed}")
    } else {
        format!("model={model}")
    };
    HeaderValue::from_str(&hint).ok()
}

pub(crate) fn plugin_error(error: PluginError) -> CodexAttemptError {
    match error.code() {
        Some("streaming_required") => CodexAttemptError::StreamingRequired,
        Some("search_streaming_unsupported") => CodexAttemptError::SearchStreamingUnsupported,
        Some("image_streaming_unsupported") => CodexAttemptError::ImageStreamingUnsupported,
        Some("invalid_request_body") => CodexAttemptError::InvalidRequestBody,
        Some("invalid_credentials") => CodexAttemptError::InvalidCredentials,
        Some("unsupported_operation") => CodexAttemptError::UnsupportedOperation,
        Some("codex_request_body_field_unsupported") => CodexAttemptError::PolicyRejected {
            code: "codex_request_body_field_unsupported",
            param: "body",
        },
        Some("codex_request_body_field_value_unsupported") => CodexAttemptError::PolicyRejected {
            code: "codex_request_body_field_value_unsupported",
            param: "body",
        },
        Some("codex_request_header_unsupported") => CodexAttemptError::PolicyRejected {
            code: "codex_request_header_unsupported",
            param: "headers",
        },
        Some("codex_request_header_value_unsupported") => CodexAttemptError::PolicyRejected {
            code: "codex_request_header_value_unsupported",
            param: "headers",
        },
        _ => CodexAttemptError::InvalidTarget,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hint_uses_only_unambiguous_wire_model_and_tier() {
        let empty_headers = HeaderMap::new();
        for (body, expected) in [
            (json!({"model":"wire"}), Some("model=wire")),
            (
                json!({"model":"wire","service_tier":"priority"}),
                Some("model=wire;tier=priority"),
            ),
            (json!({"model":"wire;tier=priority"}), None),
            (json!({"model":"wire","service_tier":"x\r\ny"}), None),
            (json!({"model":"wire","service_tier":123}), None),
        ] {
            let state = parse_response_routing_state(&body);
            assert_eq!(
                build_response_routing_hint(&state, &empty_headers)
                    .as_ref()
                    .and_then(|h| h.to_str().ok()),
                expected
            );
        }

        // Header-only OpenAI-Service-Tier contributes tier= when body omits service_tier.
        let mut tier_headers = HeaderMap::new();
        tier_headers.insert("openai-service-tier", HeaderValue::from_static("priority"));
        let omitted_state = parse_response_routing_state(&json!({"model":"wire"}));
        assert_eq!(
            build_response_routing_hint(&omitted_state, &tier_headers)
                .as_ref()
                .and_then(|h| h.to_str().ok()),
            Some("model=wire;tier=priority")
        );

        // Body service_tier takes precedence over header.
        let body_state =
            parse_response_routing_state(&json!({"model":"wire","service_tier":"ultrafast"}));
        assert_eq!(
            build_response_routing_hint(&body_state, &tier_headers)
                .as_ref()
                .and_then(|h| h.to_str().ok()),
            Some("model=wire;tier=ultrafast")
        );

        // Invalid header value suppresses routing hint.
        let mut bad_headers = HeaderMap::new();
        bad_headers.insert(
            "openai-service-tier",
            HeaderValue::from_static("priority;evil=1"),
        );
        assert_eq!(
            build_response_routing_hint(&omitted_state, &bad_headers),
            None
        );
    }
}
