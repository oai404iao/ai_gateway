//! Response identity and control signals. Connection ownership stays with the host.

use std::borrow::Cow;

use serde::{Deserialize, Serialize};
use serde_json::Value;

pub const RESPONSES_MESSAGE_LIMIT_HEADER: &str = "x-codex-websocket-max-message-bytes";

#[derive(Clone, Copy, Debug, Serialize, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
pub enum InterruptControl {
    Accepted,
    Rejected,
    Metadata,
}

#[derive(Clone, Copy, Debug, Default, Serialize, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
pub enum WebSocketStateError {
    #[default]
    None,
    ConnectionLimitReached,
    PreviousResponseNotFound,
}

#[derive(Clone, Debug, Default, Eq, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct WebSocketEvent {
    pub parsed: bool,
    pub created: bool,
    pub metadata_only: bool,
    pub completion: bool,
    pub cancelled: bool,
    pub control: Option<InterruptControl>,
    pub status: Option<u16>,
    pub state_error: WebSocketStateError,
    pub response_id: Option<String>,
}

impl WebSocketEvent {
    #[must_use]
    pub fn validate(&self) -> bool {
        if !self.parsed {
            return self == &Self::default();
        }
        let roles = [
            self.created || self.metadata_only,
            self.completion,
            self.cancelled,
            self.control.is_some(),
            self.state_error != WebSocketStateError::None,
        ];
        roles.into_iter().filter(|role| *role).count() <= 1
            && self
                .status
                .is_none_or(|status| (100..600).contains(&status))
            && self.response_id.as_ref().is_none_or(|id| {
                !id.is_empty() && id.len() <= 1024 && !id.chars().any(char::is_control)
            })
    }

    #[must_use]
    pub fn from_value(value: &Value) -> Self {
        EventProbe::deserialize(value)
            .map(Self::from)
            .unwrap_or_default()
    }
}

#[derive(Deserialize)]
struct EventProbe<'a> {
    #[serde(borrow, rename = "type")]
    kind: Option<&'a str>,
    #[serde(borrow)]
    response_id: Option<Cow<'a, str>>,
    #[serde(alias = "status_code")]
    status: Option<u16>,
    #[serde(borrow)]
    error: Option<ErrorProbe<'a>>,
    #[serde(borrow)]
    response: Option<ResponseProbe<'a>>,
}

#[derive(Deserialize)]
struct ResponseProbe<'a> {
    #[serde(borrow)]
    id: Option<Cow<'a, str>>,
}

#[derive(Deserialize)]
struct ErrorProbe<'a> {
    #[serde(borrow)]
    code: Option<&'a str>,
}

impl From<EventProbe<'_>> for WebSocketEvent {
    fn from(probe: EventProbe<'_>) -> Self {
        let state_error = match (probe.kind, probe.error.and_then(|error| error.code)) {
            (Some("error"), Some("websocket_connection_limit_reached")) => {
                WebSocketStateError::ConnectionLimitReached
            }
            (Some("error"), Some("previous_response_not_found")) => {
                WebSocketStateError::PreviousResponseNotFound
            }
            _ => WebSocketStateError::None,
        };
        let control = match probe.kind {
            Some("response.interrupt.accepted") => Some(InterruptControl::Accepted),
            Some("response.interrupt.failed") => Some(InterruptControl::Rejected),
            Some("response.metadata" | "responsesapi.websocket_timing") => {
                Some(InterruptControl::Metadata)
            }
            _ => None,
        };
        let completion = matches!(
            probe.kind,
            Some("response.completed" | "response.incomplete" | "response.failed")
        );
        let response_id = if control.is_none() && (completion || probe.response.is_some()) {
            probe.response.and_then(|response| response.id)
        } else {
            probe.response_id
        };
        Self {
            parsed: true,
            created: probe.kind == Some("response.created"),
            metadata_only: matches!(
                probe.kind,
                Some("response.created" | "response.in_progress")
            ),
            completion,
            cancelled: probe.kind == Some("response.cancelled"),
            control,
            status: probe.status,
            state_error,
            response_id: response_id.filter(|id| !id.is_empty()).map(Cow::into_owned),
        }
    }
}

#[must_use]
pub fn inspect_websocket_event(bytes: &[u8]) -> WebSocketEvent {
    serde_json::from_slice::<EventProbe<'_>>(bytes)
        .map(WebSocketEvent::from)
        .unwrap_or_default()
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn inspect(value: Value) -> WebSocketEvent {
        let from_bytes = inspect_websocket_event(&serde_json::to_vec(&value).unwrap());
        assert_eq!(from_bytes, WebSocketEvent::from_value(&value));
        from_bytes
    }

    #[test]
    fn response_ownership_and_controls_use_different_ids() {
        for (kind, id, control) in [
            ("response.created", "nested", None),
            ("response.in_progress", "nested", None),
            ("response.completed", "nested", None),
            ("response.incomplete", "nested", None),
            ("response.failed", "nested", None),
            (
                "response.interrupt.accepted",
                "top",
                Some(InterruptControl::Accepted),
            ),
            (
                "response.interrupt.failed",
                "top",
                Some(InterruptControl::Rejected),
            ),
            ("response.metadata", "top", Some(InterruptControl::Metadata)),
            (
                "responsesapi.websocket_timing",
                "top",
                Some(InterruptControl::Metadata),
            ),
        ] {
            let event =
                inspect(json!({"type":kind,"response_id":"top","response":{"id":"nested"}}));
            assert!(event.validate());
            assert_eq!(event.response_id.as_deref(), Some(id));
            assert_eq!(event.control, control);
            assert_eq!(event.created, kind == "response.created");
            assert_eq!(
                event.metadata_only,
                matches!(kind, "response.created" | "response.in_progress")
            );
        }
        let terminal = inspect(json!({"type":"response.completed","response_id":"decoy"}));
        assert!(terminal.completion);
        assert_eq!(terminal.response_id, None);
    }

    #[test]
    fn state_errors_require_an_error_event() {
        let event = inspect(
            json!({"type":"error", "status_code":404, "error":{"code":"previous_response_not_found"}}),
        );
        assert_eq!(event.status, Some(404));
        assert_eq!(
            event.state_error,
            WebSocketStateError::PreviousResponseNotFound
        );
        let event =
            inspect(json!({"type":"error", "error":{"code":"websocket_connection_limit_reached"}}));
        assert_eq!(
            event.state_error,
            WebSocketStateError::ConnectionLimitReached
        );
        let event =
            inspect(json!({"type":"notice", "error":{"code":"previous_response_not_found"}}));
        assert_eq!(event.state_error, WebSocketStateError::None);
    }

    #[test]
    fn ambiguous_or_unbounded_plugin_events_are_invalid() {
        let mut event = WebSocketEvent {
            parsed: true,
            response_id: Some("x".repeat(1024)),
            completion: true,
            ..Default::default()
        };
        assert!(event.validate());
        event.response_id = Some("x".repeat(1025));
        assert!(!event.validate());
        event.response_id = Some("x\ny".into());
        assert!(!event.validate());
        event.response_id = None;
        event.control = Some(InterruptControl::Metadata);
        assert!(!event.validate());
        event.control = None;
        event.status = Some(600);
        assert!(!event.validate());
        event.status = None;
        event.parsed = false;
        assert!(!event.validate());
    }
}
