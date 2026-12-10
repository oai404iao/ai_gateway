//! Credential-bound host context for externally implemented Codex attempts.

use std::sync::{Arc, OnceLock};

use ai_gateway_connector_host::PluginError;
use axum::http::HeaderMap;
use serde_json::{Value, json};
use uuid::Uuid;

use crate::{application::oauth::HostOauthCredential, domain::ApiOperation};

use super::{CodexConnectorService, CodexCredentialContext};

pub(crate) struct CodexAttempt {
    credential: Arc<HostOauthCredential<CodexCredentialContext>>,
    service: CodexConnectorService,
    routing_inputs: OnceLock<(Value, Value)>,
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
        credential: Arc<HostOauthCredential<CodexCredentialContext>>,
        service: CodexConnectorService,
    ) -> Self {
        Self {
            credential,
            service,
            routing_inputs: OnceLock::new(),
        }
    }

    pub(crate) fn bind_response_routing(
        &self,
        operation: ApiOperation,
        mut validated_body: Value,
    ) -> Result<(), CodexAttemptError> {
        if matches!(
            operation,
            ApiOperation::Responses | ApiOperation::ResponsesWebSocket
        ) {
            self.routing_inputs
                .set((
                    validated_body["model"].take(),
                    validated_body["service_tier"].take(),
                ))
                .map_err(|_| CodexAttemptError::InvalidRequestBody)?;
        }
        Ok(())
    }

    pub(crate) fn add_header_metadata(&self, metadata: &mut Value) {
        metadata["access_token"] = json!(self.credential.access_token());
        metadata["account_id"] = json!(self.credential.context().account_id.as_deref());
        metadata["is_fedramp"] = json!(self.credential.context().is_fedramp);
        if let Some((model, tier)) = self.routing_inputs.get() {
            metadata["model"] = model.clone();
            metadata["service_tier"] = tier.clone();
        }
    }

    pub(crate) fn validate_headers(&self, headers: &HeaderMap) -> Result<(), CodexAttemptError> {
        if !super::credential_headers_match(
            headers,
            Some(self.credential.access_token()),
            self.credential.context().account_id.as_deref(),
            self.credential.context().is_fedramp,
        ) {
            return Err(CodexAttemptError::InvalidCredentials);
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
