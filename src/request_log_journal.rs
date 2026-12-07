//! Versioned request-log encoding shared by the local spool and DB ingress.

use thiserror::Error;
use uuid::Uuid;

use crate::domain::RequestLogEvent;

pub(crate) const REQUEST_LOG_SCHEMA_VERSION: i16 = 11;
pub(crate) const LEGACY_COMPATIBLE_REQUEST_LOG_SCHEMA_VERSION: i16 = 10;

pub(crate) fn is_supported_request_log_schema_version(version: i16) -> bool {
    matches!(
        version,
        LEGACY_COMPATIBLE_REQUEST_LOG_SCHEMA_VERSION | REQUEST_LOG_SCHEMA_VERSION
    )
}

#[derive(Clone, Debug)]
pub(crate) struct EncodedRequestLog {
    pub request_log_id: Uuid,
    pub schema_version: i16,
    pub payload: Vec<u8>,
}

impl EncodedRequestLog {
    pub(crate) fn encode(event: &RequestLogEvent) -> Result<Self, JournalCodecError> {
        Ok(Self {
            request_log_id: event.id,
            schema_version: REQUEST_LOG_SCHEMA_VERSION,
            payload: serde_json::to_vec(event).map_err(JournalCodecError::Serialize)?,
        })
    }

    pub(crate) fn decode(&self) -> Result<RequestLogEvent, JournalCodecError> {
        if !is_supported_request_log_schema_version(self.schema_version) {
            return Err(JournalCodecError::UnsupportedVersion {
                version: self.schema_version,
            });
        }
        let event: RequestLogEvent =
            serde_json::from_slice(&self.payload).map_err(JournalCodecError::Deserialize)?;
        if event.id != self.request_log_id {
            return Err(JournalCodecError::IdentifierMismatch);
        }
        Ok(event)
    }
}

#[derive(Debug, Error)]
pub(crate) enum JournalCodecError {
    #[error("request-log journal serialization failed")]
    Serialize(#[source] serde_json::Error),
    #[error("request-log journal deserialization failed")]
    Deserialize(#[source] serde_json::Error),
    #[error("request-log journal schema version {version} is unsupported")]
    UnsupportedVersion { version: i16 },
    #[error("request-log journal identifier does not match its payload")]
    IdentifierMismatch,
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::{Value, json};

    #[test]
    fn journal_accepts_only_current_complete_terminal_records() {
        let id = Uuid::new_v4();
        let credential_id = Uuid::new_v4();
        let payload = json!({
            "id":id, "started_at":"2026-07-22T00:00:00Z", "completed_at":"2026-07-22T00:00:01Z",
            "user_id":Uuid::new_v4(), "api_key_id":Uuid::new_v4(), "request_source":"client",
            "api_format":"open_ai_responses", "api_operation":"responses-ws", "request_protocol":"websocket",
            "client_model":"model", "upstream_credential_id":credential_id,
            "requested_service_tier":"priority", "service_tier":"priority",
            "outcome":"succeeded", "response_status_code":200, "total_duration_ms":42, "error_summary":null
        });
        let record = EncodedRequestLog {
            schema_version: REQUEST_LOG_SCHEMA_VERSION,
            request_log_id: id,
            payload: serde_json::to_vec(&payload).unwrap(),
        };
        let event = record.decode().unwrap();
        assert_eq!(event.upstream_credential_id, Some(credential_id));
        assert_eq!(event.requested_service_tier.as_deref(), Some("priority"));
        assert_eq!(event.service_tier.as_deref(), Some("priority"));
        let round_trip = EncodedRequestLog::encode(&event).unwrap();
        assert_eq!(round_trip.schema_version, REQUEST_LOG_SCHEMA_VERSION);
        let decoded_round_trip = round_trip.decode().unwrap();
        assert_eq!(
            decoded_round_trip.request_protocol,
            crate::domain::RequestProtocol::WebSocket
        );
        assert_eq!(
            decoded_round_trip.requested_service_tier.as_deref(),
            Some("priority")
        );
        assert_eq!(decoded_round_trip.service_tier.as_deref(), Some("priority"));

        // v10 compatibility: legacy fast_mode is ignored and new service_tier fields default to None.
        let legacy_v10_payload = json!({
            "id":id, "started_at":"2026-07-22T00:00:00Z", "completed_at":"2026-07-22T00:00:01Z",
            "user_id":Uuid::new_v4(), "api_key_id":Uuid::new_v4(), "request_source":"client",
            "api_format":"open_ai_responses", "api_operation":"responses-ws", "request_protocol":"websocket",
            "client_model":"model", "upstream_credential_id":credential_id, "fast_mode":true,
            "outcome":"succeeded", "response_status_code":200, "total_duration_ms":42, "error_summary":null
        });
        let legacy_event = EncodedRequestLog {
            schema_version: LEGACY_COMPATIBLE_REQUEST_LOG_SCHEMA_VERSION,
            request_log_id: id,
            payload: serde_json::to_vec(&legacy_v10_payload).unwrap(),
        }
        .decode()
        .unwrap();
        assert_eq!(legacy_event.requested_service_tier, None);
        assert_eq!(legacy_event.service_tier, None);

        assert!(matches!(
            EncodedRequestLog {
                request_log_id: Uuid::new_v4(),
                ..record.clone()
            }
            .decode(),
            Err(JournalCodecError::IdentifierMismatch)
        ));
        for version in [1, 9, 12] {
            assert!(matches!(
                EncodedRequestLog {
                    schema_version: version,
                    ..record.clone()
                }
                .decode(),
                Err(JournalCodecError::UnsupportedVersion { .. })
            ));
        }
        for required in [
            "request_protocol",
            "api_operation",
            "upstream_credential_id",
            "error_summary",
        ] {
            let mut missing: Value = payload.clone();
            missing.as_object_mut().unwrap().remove(required);
            assert!(matches!(
                EncodedRequestLog {
                    payload: serde_json::to_vec(&missing).unwrap(),
                    ..record.clone()
                }
                .decode(),
                Err(JournalCodecError::Deserialize(_))
            ));
        }
    }
}
