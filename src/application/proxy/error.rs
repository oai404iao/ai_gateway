use std::error::Error;

use axum::{
    Json,
    http::{HeaderValue, StatusCode},
    response::{IntoResponse, Response as AxumResponse},
};
use serde_json::json;

use crate::{
    application::{
        ConnectorAttemptError, ConnectorUnavailable, request_body::ImageEditBodyError,
        usage::ResponseErrorDetails,
    },
    request_policy::RequestPolicyError,
};

#[derive(Debug)]
pub struct ProxyError {
    pub(super) status: StatusCode,
    pub(super) message: String,
    pub(super) error_type: &'static str,
    pub(super) param: Option<&'static str>,
    pub(super) code: Option<&'static str>,
    pub(super) authenticate: bool,
    pub(super) retry_after: Option<u64>,
}

impl ProxyError {
    pub(super) fn request_log_unavailable() -> Self {
        Self {
            status: StatusCode::SERVICE_UNAVAILABLE,
            message: "Request logging is temporarily unavailable.".to_owned(),
            error_type: "api_error",
            param: None,
            code: Some("request_log_unavailable"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn invalid_api_key() -> Self {
        Self {
            status: StatusCode::UNAUTHORIZED,
            message: "Invalid or missing API key.".to_owned(),
            error_type: "authentication_error",
            param: None,
            code: "invalid_api_key".into(),
            authenticate: true,
            retry_after: None,
        }
    }

    pub(super) fn forbidden(message: &'static str) -> Self {
        Self {
            status: StatusCode::FORBIDDEN,
            message: message.to_owned(),
            error_type: "permission_error",
            param: None,
            code: "permission_denied".into(),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn websocket_unavailable() -> Self {
        Self {
            status: StatusCode::UPGRADE_REQUIRED,
            message:
                "No available upstream WebSocket route. Use POST /v1/responses over HTTP instead."
                    .to_owned(),
            error_type: "invalid_request_error",
            param: None,
            code: Some("websocket_unavailable"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn payload_too_large() -> Self {
        Self {
            status: StatusCode::PAYLOAD_TOO_LARGE,
            message: "Request body exceeds the configured size limit.".to_owned(),
            error_type: "invalid_request_error",
            param: None,
            code: "request_too_large".into(),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn request_content_encoding_unsupported() -> Self {
        Self {
            status: StatusCode::UNSUPPORTED_MEDIA_TYPE,
            message: "Request body content encoding is unsupported. POST /v1/responses accepts \
                      identity or zstd; other JSON endpoints accept identity only."
                .to_owned(),
            error_type: "invalid_request_error",
            param: Some("content_encoding"),
            code: Some("request_content_encoding_unsupported"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn request_content_encoding_invalid() -> Self {
        Self {
            status: StatusCode::BAD_REQUEST,
            message: "The zstd-compressed Responses request body could not be decoded.".to_owned(),
            error_type: "invalid_request_error",
            param: Some("body"),
            code: Some("request_content_encoding_invalid"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn upstream_request_encoding_failed() -> Self {
        Self {
            status: StatusCode::BAD_GATEWAY,
            message: "The selected upstream request body could not be compressed.".to_owned(),
            error_type: "api_error",
            param: None,
            code: Some("upstream_request_encoding_failed"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn image_edit_body(error: ImageEditBodyError) -> Self {
        let (status, message, param, code) = match error {
            ImageEditBodyError::RequestPolicy(error) => return Self::request_policy(error),
            ImageEditBodyError::BodyTooLarge => (
                StatusCode::PAYLOAD_TOO_LARGE,
                "Images edit request body exceeds the configured size limit.",
                "body",
                "request_too_large",
            ),
            ImageEditBodyError::FileTooLarge => (
                StatusCode::PAYLOAD_TOO_LARGE,
                "An Images edit file exceeds the configured size limit.",
                "image",
                "image_edit_file_too_large",
            ),
            ImageEditBodyError::TextFieldTooLarge => (
                StatusCode::PAYLOAD_TOO_LARGE,
                "Images edit text fields exceed the supported size limits.",
                "body",
                "image_edit_field_too_large",
            ),
            ImageEditBodyError::UnsupportedContentType => (
                StatusCode::UNSUPPORTED_MEDIA_TYPE,
                "Images edits require multipart/form-data with a valid boundary.",
                "content_type",
                "image_edit_content_type_unsupported",
            ),
            ImageEditBodyError::UnsupportedContentEncoding => (
                StatusCode::UNSUPPORTED_MEDIA_TYPE,
                "Images edits do not support encoded request bodies.",
                "content_encoding",
                "image_edit_content_encoding_unsupported",
            ),
            ImageEditBodyError::TooManyFields => (
                StatusCode::BAD_REQUEST,
                "Images edit multipart body contains too many fields.",
                "body",
                "image_edit_too_many_fields",
            ),
            ImageEditBodyError::FieldNameTooLong => (
                StatusCode::BAD_REQUEST,
                "Images edit multipart field name is too long.",
                "body",
                "image_edit_field_name_too_long",
            ),
            ImageEditBodyError::FileNameTooLong => (
                StatusCode::BAD_REQUEST,
                "Images edit multipart file name is too long.",
                "image",
                "image_edit_file_name_too_long",
            ),
            ImageEditBodyError::UnexpectedFileField => (
                StatusCode::BAD_REQUEST,
                "Images edit file fields must be named image, image[], or mask.",
                "body",
                "image_edit_file_field_unsupported",
            ),
            ImageEditBodyError::TooManyImages => (
                StatusCode::BAD_REQUEST,
                "Images edits support at most 16 input images.",
                "image",
                "image_edit_too_many_images",
            ),
            ImageEditBodyError::TooManyMasks => (
                StatusCode::BAD_REQUEST,
                "Images edits support at most one mask.",
                "mask",
                "image_edit_too_many_masks",
            ),
            ImageEditBodyError::MissingImage => (
                StatusCode::BAD_REQUEST,
                "Images edit request must contain at least one image.",
                "image",
                "image_edit_image_required",
            ),
            ImageEditBodyError::MissingModel
            | ImageEditBodyError::InvalidModel
            | ImageEditBodyError::InvalidJson => (
                StatusCode::BAD_REQUEST,
                "Request body must contain a string model.",
                "model",
                "invalid_request",
            ),
            ImageEditBodyError::DuplicateModel => (
                StatusCode::BAD_REQUEST,
                "Images edit request must contain exactly one model field.",
                "model",
                "image_edit_duplicate_model",
            ),
            ImageEditBodyError::EmptyModel => (
                StatusCode::BAD_REQUEST,
                "Request body must contain a non-empty model.",
                "model",
                "invalid_request",
            ),
            ImageEditBodyError::ModelTooLong => (
                StatusCode::BAD_REQUEST,
                "Request model exceeds the supported length.",
                "model",
                "invalid_request",
            ),
            ImageEditBodyError::StreamingUnsupported => (
                StatusCode::BAD_REQUEST,
                "Image API streaming is not supported yet.",
                "stream",
                "image_streaming_unsupported",
            ),
            ImageEditBodyError::JsonTransformUnsupported => (
                StatusCode::BAD_REQUEST,
                "Images edit multipart bodies do not support request JSON transforms.",
                "body",
                "image_edit_json_transform_unsupported",
            ),
            ImageEditBodyError::ConnectorRejectedInput => (
                StatusCode::BAD_REQUEST,
                "This connector does not support the supplied Images edit input.",
                "body",
                "image_edit_input_unsupported",
            ),
            ImageEditBodyError::CodexTooManyImages => (
                StatusCode::BAD_REQUEST,
                "Codex OAuth Images edits support at most five input images.",
                "image",
                "codex_image_edit_too_many_images",
            ),
            ImageEditBodyError::CodexMissingField => (
                StatusCode::BAD_REQUEST,
                "Codex OAuth Images edit request is missing a required field.",
                "body",
                "codex_image_edit_field_required",
            ),
            ImageEditBodyError::CodexDuplicateField => (
                StatusCode::BAD_REQUEST,
                "Codex OAuth Images edit request contains a duplicate field.",
                "body",
                "codex_image_edit_duplicate_field",
            ),
            ImageEditBodyError::CodexInvalidField => (
                StatusCode::BAD_REQUEST,
                "Codex OAuth Images edit request contains an invalid field value.",
                "body",
                "codex_image_edit_field_invalid",
            ),
            ImageEditBodyError::CodexImageContentType => (
                StatusCode::BAD_REQUEST,
                "Codex OAuth Images edit inputs require a recognized image content type.",
                "image",
                "codex_image_edit_content_type_required",
            ),
            ImageEditBodyError::Unreadable | ImageEditBodyError::MalformedMultipart => (
                StatusCode::BAD_REQUEST,
                "Images edit multipart body could not be read.",
                "body",
                "image_edit_multipart_invalid",
            ),
            ImageEditBodyError::StorageUnavailable => (
                StatusCode::SERVICE_UNAVAILABLE,
                "Images edit request storage is temporarily unavailable.",
                "body",
                "image_body_spool_unavailable",
            ),
        };
        Self {
            status,
            message: message.to_owned(),
            error_type: if status.is_server_error() {
                "api_error"
            } else {
                "invalid_request_error"
            },
            param: Some(param),
            code: Some(code),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn invalid_request(message: &'static str, param: &'static str) -> Self {
        Self::invalid_request_with_code(message, param, "invalid_request")
    }

    pub(super) fn invalid_request_with_code(
        message: &'static str,
        param: &'static str,
        code: &'static str,
    ) -> Self {
        Self {
            status: StatusCode::BAD_REQUEST,
            message: message.to_owned(),
            error_type: "invalid_request_error",
            param: Some(param),
            code: Some(code),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn request_policy(error: RequestPolicyError) -> Self {
        Self {
            status: StatusCode::BAD_REQUEST,
            message: error.message(),
            error_type: "invalid_request_error",
            param: Some(error.param()),
            code: Some(error.code()),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn transform_failed() -> Self {
        Self::invalid_request("Request transform could not be applied.", "body")
    }

    pub(super) fn response_transform_failed() -> Self {
        Self {
            status: StatusCode::BAD_GATEWAY,
            message: "Upstream response transform could not be applied.".to_owned(),
            error_type: "api_error",
            param: None,
            code: Some("response_transform_failed"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn unsupported_upstream_content_encoding() -> Self {
        Self {
            status: StatusCode::BAD_GATEWAY,
            message: "The upstream response used an unsupported content encoding.".to_owned(),
            error_type: "api_error",
            param: None,
            code: Some("upstream_content_encoding_unsupported"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn unknown_model(model: &str) -> Self {
        Self {
            status: StatusCode::NOT_FOUND,
            message: format!("The model `{model}` does not exist or is unavailable."),
            error_type: "invalid_request_error",
            param: Some("model"),
            code: "model_not_found".into(),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn unsupported_service_tier(
        model: &str,
        requested: &str,
        supported: &[String],
    ) -> Self {
        let supported_list = if supported.is_empty() {
            "none".to_owned()
        } else {
            supported.join(", ")
        };
        Self {
            status: StatusCode::BAD_REQUEST,
            message: format!(
                "Service tier `{requested}` is not supported for model `{model}`. Supported service tiers: {supported_list}."
            ),
            error_type: "invalid_request_error",
            param: Some("service_tier"),
            code: Some("unsupported_service_tier"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn upstream_unavailable() -> Self {
        Self {
            status: StatusCode::BAD_GATEWAY,
            message: "The selected upstream channel could not be reached.".to_owned(),
            error_type: "api_error",
            param: None,
            code: "upstream_unavailable".into(),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn connector_attempt(error: ConnectorAttemptError) -> Self {
        match error {
            ConnectorAttemptError::ClientRequest {
                message,
                param,
                code,
            } => Self {
                status: StatusCode::BAD_REQUEST,
                message: message.to_owned(),
                error_type: "invalid_request_error",
                param: Some(param),
                code: Some(code),
                authenticate: false,
                retry_after: None,
            },
            ConnectorAttemptError::RequestBody(error) => Self::image_edit_body(error),
            ConnectorAttemptError::InvalidTarget => Self {
                status: StatusCode::BAD_GATEWAY,
                message: "The selected upstream channel has an invalid target URL.".to_owned(),
                error_type: "api_error",
                param: None,
                code: Some("invalid_upstream_url"),
                authenticate: false,
                retry_after: None,
            },
            ConnectorAttemptError::InvalidCredentials => Self {
                status: StatusCode::BAD_GATEWAY,
                message: "The selected upstream connector has invalid credentials.".to_owned(),
                error_type: "api_error",
                param: None,
                code: Some("invalid_upstream_credentials"),
                authenticate: false,
                retry_after: None,
            },
        }
    }

    pub(super) fn connector_unavailable(reason: ConnectorUnavailable) -> Self {
        Self {
            status: StatusCode::SERVICE_UNAVAILABLE,
            message: "The selected upstream connector is currently unavailable.".to_owned(),
            error_type: "api_error",
            param: None,
            code: Some(reason.code()),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn sticky_connector_unavailable(reason: ConnectorUnavailable) -> Self {
        let mut error = Self::connector_unavailable(reason);
        error.message =
            "The upstream connector pinned to this session is currently unavailable.".to_owned();
        error.code = Some(reason.sticky_code());
        error
    }

    pub(super) fn response_header_timeout() -> Self {
        Self {
            status: StatusCode::GATEWAY_TIMEOUT,
            message: "The selected upstream channel did not return response headers in time."
                .to_owned(),
            error_type: "api_error",
            param: None,
            code: "response_header_timeout".into(),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn connect_timeout() -> Self {
        Self {
            status: StatusCode::GATEWAY_TIMEOUT,
            message: "The selected upstream channel could not be connected in time.".to_owned(),
            error_type: "api_error",
            param: None,
            code: "connect_timeout".into(),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn no_healthy_channel() -> Self {
        Self {
            status: StatusCode::SERVICE_UNAVAILABLE,
            message: "No healthy upstream channel is currently available for this model."
                .to_owned(),
            error_type: "api_error",
            param: None,
            code: Some("no_healthy_channel"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn shutting_down() -> Self {
        Self {
            status: StatusCode::SERVICE_UNAVAILABLE,
            message: "The gateway is shutting down and cannot accept a new WebSocket.".to_owned(),
            error_type: "api_error",
            param: None,
            code: Some("server_shutting_down"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn rate_limited(retry_after: u64) -> Self {
        Self {
            status: StatusCode::TOO_MANY_REQUESTS,
            message: "Request rate limit exceeded.".to_owned(),
            error_type: "rate_limit_error",
            param: None,
            code: Some("rate_limit_exceeded"),
            authenticate: false,
            retry_after: Some(retry_after),
        }
    }
    pub(super) fn concurrent_limited() -> Self {
        Self {
            status: StatusCode::TOO_MANY_REQUESTS,
            message: "Concurrent request limit exceeded.".to_owned(),
            error_type: "rate_limit_error",
            param: None,
            code: Some("concurrent_limit_exceeded"),
            authenticate: false,
            retry_after: None,
        }
    }
    pub(super) fn insufficient_quota() -> Self {
        Self {
            status: StatusCode::TOO_MANY_REQUESTS,
            message: "Quota has been exhausted.".to_owned(),
            error_type: "insufficient_quota",
            param: None,
            code: Some("insufficient_quota"),
            authenticate: false,
            retry_after: None,
        }
    }

    pub(super) fn request_log_details(&self) -> ResponseErrorDetails {
        ResponseErrorDetails::from_json(&json!({
            "error": {
                "message": self.message,
                "type": self.error_type,
                "param": self.param,
                "code": self.code,
            }
        }))
    }
}

impl IntoResponse for ProxyError {
    fn into_response(self) -> AxumResponse {
        let mut response = (
            self.status,
            Json(json!({
                "error": {
                    "message": self.message,
                    "type": self.error_type,
                    "param": self.param,
                    "code": self.code,
                }
            })),
        )
            .into_response();
        if self.authenticate {
            response
                .headers_mut()
                .insert("www-authenticate", HeaderValue::from_static("Bearer"));
        }
        if let Some(retry_after) = self.retry_after
            && let Ok(value) = HeaderValue::from_str(&retry_after.to_string())
        {
            response.headers_mut().insert("retry-after", value);
        }
        response
    }
}

pub(super) fn proxy_error_with_source(
    error: &ProxyError,
    source: &dyn Error,
) -> ResponseErrorDetails {
    let base = error
        .request_log_details()
        .summary
        .unwrap_or_else(|| error.message.clone());
    ResponseErrorDetails::from_message(
        error.code,
        &format!(
            "{base}\n\nSource error chain:\n{}",
            format_error_chain(source)
        ),
    )
}

pub(super) fn format_error_chain(error: &dyn Error) -> String {
    let mut rendered = error.to_string();
    let mut source = error.source();
    while let Some(next) = source {
        rendered.push_str("\nCaused by: ");
        rendered.push_str(&next.to_string());
        source = next.source();
    }
    rendered
}
