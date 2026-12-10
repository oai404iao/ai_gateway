//! Host validation of plugin output before transport and request accounting.

use axum::http::{HeaderMap, HeaderName, HeaderValue};
use reqwest::Url;
use serde_json::Value;

use crate::request_policy::{connection_header_names, connector_header_is_forbidden};

use super::ConnectorAttemptError;

pub(super) fn validate_plugin_body(
    before: &[u8],
    after: &[u8],
) -> Result<Value, ConnectorAttemptError> {
    let before: Value =
        serde_json::from_slice(before).map_err(|_| ConnectorAttemptError::InvalidTarget)?;
    let after: Value =
        serde_json::from_slice(after).map_err(|_| ConnectorAttemptError::InvalidTarget)?;
    // Plugins cannot replace the selected wire model or mutate service_tier.
    if !after.is_object()
        || before.get("model") != after.get("model")
        || before.get("service_tier") != after.get("service_tier")
    {
        return Err(ConnectorAttemptError::InvalidTarget);
    }
    Ok(after)
}

pub(super) fn apply_plugin_headers(
    headers: &HeaderMap,
    plan: &Value,
) -> Result<HeaderMap, ConnectorAttemptError> {
    let remove = plan["remove"]
        .as_array()
        .ok_or(ConnectorAttemptError::InvalidCredentials)?;
    let set = plan["set"]
        .as_object()
        .ok_or(ConnectorAttemptError::InvalidCredentials)?;
    let mut updated = headers.clone();
    let mut names = std::collections::HashSet::new();
    for name in remove {
        let name = name
            .as_str()
            .ok_or(ConnectorAttemptError::InvalidCredentials)?;
        let name = HeaderName::from_bytes(name.as_bytes())
            .map_err(|_| ConnectorAttemptError::InvalidCredentials)?;
        updated.remove(name);
    }
    for (name, value) in set {
        let name = HeaderName::from_bytes(name.as_bytes())
            .map_err(|_| ConnectorAttemptError::InvalidCredentials)?;
        if !names.insert(name.clone()) || connector_header_is_forbidden(&name) {
            return Err(ConnectorAttemptError::InvalidCredentials);
        }
        let value = HeaderValue::from_str(
            value
                .as_str()
                .ok_or(ConnectorAttemptError::InvalidCredentials)?,
        )
        .map_err(|_| ConnectorAttemptError::InvalidCredentials)?;
        updated.insert(name, value);
    }
    Ok(updated)
}

pub(super) fn validate_plugin_target(
    base: &Url,
    value: &str,
) -> Result<Url, ConnectorAttemptError> {
    let target = Url::parse(value).map_err(|_| ConnectorAttemptError::InvalidTarget)?;
    let base_path = base.path().trim_end_matches('/');
    if target.origin() != base.origin()
        || target.username() != base.username()
        || target.password() != base.password()
        || target.fragment().is_some()
        || !(target.path() == base_path || target.path().starts_with(&format!("{base_path}/")))
    {
        return Err(ConnectorAttemptError::InvalidTarget);
    }
    Ok(target)
}

/// Run after connector authentication, before host compression or handshake headers.
pub(crate) fn sanitize_outbound_request_headers(headers: &mut HeaderMap) {
    let connection_names = connection_header_names(headers);
    let removed = headers
        .keys()
        .filter(|name| {
            // Ingress, transforms and plugins cannot supply Cookie; explicit host credentials can.
            (**name != axum::http::header::COOKIE && connector_header_is_forbidden(name))
                || (**name != axum::http::header::AUTHORIZATION && connection_names.contains(*name))
        })
        .cloned()
        .collect::<Vec<_>>();
    for name in removed {
        headers.remove(name);
    }
}

#[cfg(test)]
mod tests {
    use axum::http::header::CONNECTION;
    use serde_json::json;

    use crate::request_policy::request_header_is_protected;

    use super::*;

    #[test]
    fn plugin_body_cannot_change_routing_or_mutate_service_tier() {
        let before = br#"{"model":"selected","input":"hello"}"#;
        assert!(validate_plugin_body(before, br#"{"model":"selected","input":"adapted"}"#).is_ok());
        assert!(validate_plugin_body(before, br#"{"model":"other","input":"hello"}"#).is_err());
        assert!(
            validate_plugin_body(before, br#"{"model":"selected","service_tier":"priority"}"#)
                .is_err()
        );
        assert!(
            validate_plugin_body(before, br#"{"model":"selected","service_tier":null}"#).is_err()
        );
        let with_tier = br#"{"model":"selected","service_tier":"default"}"#;
        assert!(validate_plugin_body(with_tier, before).is_err());
    }

    #[test]
    fn plugin_header_plan_rejects_transport_metadata_atomically() {
        for name in [
            "host",
            "content-length",
            "connection",
            "transfer-encoding",
            "forwarded",
            "x-forwarded-for",
            "sec-websocket-key",
            "cookie",
        ] {
            let mut headers = HeaderMap::new();
            headers.insert("x-existing", HeaderValue::from_static("keep"));
            let plan = json!({"remove":["x-existing"],"set":{name:"injected"}});
            assert!(apply_plugin_headers(&headers, &plan).is_err(), "{name}");
            assert_eq!(headers["x-existing"], "keep");
            assert_eq!(headers.len(), 1);
        }
        let headers = HeaderMap::new();
        assert!(
            apply_plugin_headers(
                &headers,
                &json!({"remove":[],"set":{"x-provider":"bad\r\nheader"}})
            )
            .is_err()
        );
        assert!(headers.is_empty());
        for set in [
            json!({"Authorization":"Bearer other", "authorization":"Bearer expected"}),
            json!({"ChatGPT-Account-ID":"other", "chatgpt-account-id":"expected"}),
            json!({"X-OpenAI-Fedramp":"false", "x-openai-fedramp":"true"}),
        ] {
            assert!(apply_plugin_headers(&headers, &json!({"remove":[],"set":set})).is_err());
            assert!(headers.is_empty());
        }
    }

    #[test]
    fn plugin_target_stays_inside_the_configured_base() {
        let base = Url::parse("https://upstream.test/base").unwrap();
        let valid = "https://upstream.test/base/responses?trace=1";
        assert_eq!(
            validate_plugin_target(&base, valid).unwrap().as_str(),
            valid
        );
        for invalid in [
            "https://attacker.test/base/responses",
            "https://upstream.test/elsewhere",
            "https://upstream.test/base-other/responses",
            "https://upstream.test/base/../elsewhere",
            "https://upstream.test/base/responses#fragment",
            "https://user:password@upstream.test/base/responses",
        ] {
            assert!(validate_plugin_target(&base, invalid).is_err(), "{invalid}");
        }
    }

    #[test]
    fn final_connector_cleanup_preserves_auth_but_not_transport_or_connection_headers() {
        let mut headers = HeaderMap::new();
        for name in [
            "host",
            "content-length",
            "content-encoding",
            "accept-encoding",
            "keep-alive",
            "proxy-authenticate",
            "proxy-authorization",
            "proxy-connection",
            "te",
            "trailer",
            "transfer-encoding",
            "upgrade",
            "sec-websocket-key",
            "sec-websocket-extensions",
            "forwarded",
            "x-forwarded-for",
            "cf-connecting-ip",
        ] {
            let name = HeaderName::from_static(name);
            assert!(connector_header_is_forbidden(&name));
            headers.insert(name, HeaderValue::from_static("discard"));
        }
        headers.append(
            CONNECTION,
            HeaderValue::from_static("x-private-hop, Authorization"),
        );
        assert!(connector_header_is_forbidden(&HeaderName::from_static(
            "cookie"
        )));
        headers.insert("cookie", HeaderValue::from_static("host-credential"));
        headers.append(CONNECTION, HeaderValue::from_static("X-Other-Hop"));
        for name in ["x-private-hop", "x-other-hop"] {
            headers.insert(name, HeaderValue::from_static("discard"));
        }
        headers.insert(
            "authorization",
            HeaderValue::from_static("Bearer upstream-secret"),
        );
        headers.insert("x-api-key", HeaderValue::from_static("upstream-secret"));
        headers.insert("content-type", HeaderValue::from_static("application/json"));
        headers.insert("x-forwarded-custom", HeaderValue::from_static("preserve"));
        sanitize_outbound_request_headers(&mut headers);
        assert_eq!(headers.len(), 5);
        assert_eq!(headers["x-forwarded-custom"], "preserve");
        assert_eq!(headers["cookie"], "host-credential");
        assert_eq!(headers["authorization"], "Bearer upstream-secret");
        assert_eq!(headers["x-api-key"], "upstream-secret");
        assert_eq!(headers["content-type"], "application/json");
        assert!(!connector_header_is_forbidden(&HeaderName::from_static(
            "authorization"
        )));
        assert!(request_header_is_protected("authorization"));
        headers.insert(CONNECTION, HeaderValue::from_static("cookie"));
        sanitize_outbound_request_headers(&mut headers);
        assert!(!headers.contains_key("cookie"));
    }
}
