use std::time::Duration;

use ai_gateway_connector_host::Plugin;
use ai_gateway_connector_sdk::PluginManifest;
use chrono::{DateTime, Utc};
use reqwest::{Client, Method, Url};
use serde::Deserialize;
use serde_json::{Value, json};

use crate::{
    application::oauth::{
        HostOauthEndpoints, HostOauthError,
        protocol::{
            decode, decoded, execute_plan, parse_url, prepare_plan, protocol_status,
            validate_host_oauth_contract,
        },
    },
    persistence::{CodexQuotaResetOutcome, CodexQuotaUpdate},
};

use super::CodexConnectorError;

const MAX_MODELS_RESPONSE_BYTES: usize = 16 * 1024 * 1024;
const MAX_QUOTA_RESPONSE_BYTES: usize = 2 * 1024 * 1024;
const MAX_QUOTA_RESET_RESPONSE_BYTES: usize = 1024 * 1024;
const CONTROL_PLANE_COMMANDS: &[&str] = &[
    "settings.describe/v1",
    "settings.validate/v1",
    "settings.compile/v1",
    "attempt.context",
    "parse_identity",
    "parse_expiration",
    "models_plan",
    "models_parse",
    "quota_plan",
    "quota_parse",
    "quota_reset_plan",
    "quota_reset_parse",
];

pub fn validate_plugin_manifest(manifest: &PluginManifest) -> Result<(), CodexConnectorError> {
    if CONTROL_PLANE_COMMANDS
        .iter()
        .any(|required| !manifest.commands.iter().any(|command| command == required))
    {
        return Err(CodexConnectorError::PluginUnavailable);
    }
    Ok(())
}

pub fn validate_plugin(plugin: &Plugin) -> Result<(), &'static str> {
    validate_plugin_manifest(plugin.manifest()).map_err(|_| "incomplete_plugin_contract")?;
    validate_host_oauth_contract(plugin).map_err(|_| "invalid_capabilities")
}

#[derive(Clone, Debug)]
pub struct CodexEndpoints {
    pub oauth: HostOauthEndpoints,
    pub responses_base_url: Url,
}

impl CodexEndpoints {
    pub fn from_plugin(plugin: &Plugin) -> Result<Self, CodexConnectorError> {
        Self::from_oauth(HostOauthEndpoints::from_plugin(plugin)?)
    }

    #[cfg(test)]
    pub fn for_test(issuer: Url, responses_base_url: Url) -> Self {
        Self::from_oauth(
            HostOauthEndpoints::from_metadata(json!({
                "issuer":issuer.as_str(), "responses_base_url":responses_base_url.as_str(),
            }))
            .unwrap(),
        )
        .unwrap()
    }

    fn from_oauth(oauth: HostOauthEndpoints) -> Result<Self, CodexConnectorError> {
        Ok(Self {
            responses_base_url: parse_url(oauth.metadata(), "responses_base_url")?,
            oauth: oauth.with_token_header_policy(|headers| {
                super::credential_headers_match(headers, None, None, false)
            }),
        })
    }
}

#[derive(Clone, Debug, Deserialize)]
pub struct CodexIdentity {
    pub email: Option<String>,
    pub account_id: Option<String>,
    pub user_id: Option<String>,
    pub plan_type: Option<String>,
    pub is_fedramp: bool,
}

#[derive(Clone, Copy, Debug)]
pub struct CodexQuotaResetResult {
    pub outcome: CodexQuotaResetOutcome,
    pub windows_reset: i32,
}

pub fn parse_identity(plugin: &Plugin, token: &str) -> Result<CodexIdentity, CodexConnectorError> {
    Ok(decode(
        plugin,
        "parse_identity",
        &json!({"token":token}),
        &[],
    )?)
}
pub fn parse_jwt_expiration(
    plugin: &Plugin,
    token: &str,
) -> Result<Option<DateTime<Utc>>, CodexConnectorError> {
    Ok(decode(
        plugin,
        "parse_expiration",
        &json!({"token":token}),
        &[],
    )?)
}
fn prepare(
    client: &Client,
    plugin: &Plugin,
    command: &str,
    metadata: &Value,
    scope: &Url,
    method: Method,
    access_token: Option<&str>,
) -> Result<reqwest::Request, CodexConnectorError> {
    Ok(prepare_plan(
        client,
        plugin,
        command,
        metadata,
        scope,
        method,
        |headers| {
            super::credential_headers_match(
                headers,
                access_token,
                metadata["account_id"].as_str(),
                metadata["is_fedramp"].as_bool().unwrap_or(false),
            )
        },
    )?)
}

impl From<HostOauthError> for CodexConnectorError {
    fn from(error: HostOauthError) -> Self {
        match error {
            HostOauthError::PluginUnavailable => Self::PluginUnavailable,
            HostOauthError::InvalidEndpoint => Self::InvalidEndpoint,
            HostOauthError::InvalidCallback => Self::InvalidCallback,
            HostOauthError::OauthDenied => Self::OauthDenied,
            HostOauthError::OauthFlowExpired => Self::OauthFlowExpired,
            HostOauthError::OauthStateMismatch => Self::OauthStateMismatch,
            HostOauthError::InvalidCredential => Self::InvalidCredential,
            HostOauthError::InvalidTokenResponse => Self::InvalidTokenResponse,
            HostOauthError::TokenEndpointStatus(status) => Self::TokenEndpointStatus(status),
            HostOauthError::RetryableRefreshRejection(error) => Self::from(*error),
            HostOauthError::RefreshTokenInvalid => Self::RefreshTokenInvalid,
            HostOauthError::UpstreamTimeout => Self::UpstreamTimeout,
            HostOauthError::UpstreamUnavailable => Self::UpstreamUnavailable,
            HostOauthError::UpstreamResponseTooLarge => Self::UpstreamResponseTooLarge,
            HostOauthError::Protocol(error) => match error.as_str() {
                Some("InvalidJwt") => Self::InvalidJwt,
                Some("InvalidModelsResponse") => Self::InvalidModelsResponse,
                Some("NoModels") => Self::NoModels,
                Some("InvalidQuotaResponse") => Self::InvalidQuotaResponse,
                _ => protocol_status(&error, "CodexBackendStatus")
                    .map_or(Self::PluginUnavailable, Self::CodexBackendStatus),
            },
        }
    }
}

fn backend_metadata(
    endpoints: &CodexEndpoints,
    access_token: &str,
    account_id: Option<&str>,
    is_fedramp: bool,
) -> Value {
    json!({"endpoints":endpoints.oauth.metadata(),"access_token":access_token,"account_id":account_id,"is_fedramp":is_fedramp})
}
#[allow(clippy::too_many_arguments)]
pub async fn fetch_models(
    plugin: &Plugin,
    client: &Client,
    endpoints: &CodexEndpoints,
    access_token: &str,
    account_id: Option<&str>,
    is_fedramp: bool,
    response_header_timeout: Duration,
    stream_idle_timeout: Duration,
) -> Result<Vec<String>, CodexConnectorError> {
    let request = prepare(
        client,
        plugin,
        "models_plan",
        &backend_metadata(endpoints, access_token, account_id, is_fedramp),
        &endpoints.responses_base_url,
        Method::GET,
        Some(access_token),
    )?;
    Ok(decoded(
        execute_plan(
            client,
            plugin,
            request,
            "models_parse",
            response_header_timeout,
            stream_idle_timeout,
            MAX_MODELS_RESPONSE_BYTES,
        )
        .await?,
    )?)
}
#[derive(Deserialize)]
struct QuotaObservation {
    allowed: bool,
    limit_reached: bool,
    primary_used_percent: Option<i32>,
    primary_window_seconds: Option<i32>,
    primary_reset_at: Option<DateTime<Utc>>,
    secondary_used_percent: Option<i32>,
    secondary_window_seconds: Option<i32>,
    secondary_reset_at: Option<DateTime<Utc>>,
    reset_credits_available: Option<i64>,
}
#[allow(clippy::too_many_arguments)]
pub async fn fetch_quota(
    plugin: &Plugin,
    client: &Client,
    endpoints: &CodexEndpoints,
    access_token: &str,
    account_id: Option<&str>,
    is_fedramp: bool,
    response_header_timeout: Duration,
    stream_idle_timeout: Duration,
) -> Result<CodexQuotaUpdate, CodexConnectorError> {
    let checked_at = Utc::now();
    let request = prepare(
        client,
        plugin,
        "quota_plan",
        &backend_metadata(endpoints, access_token, account_id, is_fedramp),
        &endpoints.responses_base_url,
        Method::GET,
        Some(access_token),
    )?;
    let quota: QuotaObservation = decoded(
        execute_plan(
            client,
            plugin,
            request,
            "quota_parse",
            response_header_timeout,
            stream_idle_timeout,
            MAX_QUOTA_RESPONSE_BYTES,
        )
        .await?,
    )?;
    Ok(CodexQuotaUpdate {
        allowed: quota.allowed,
        limit_reached: quota.limit_reached,
        primary_used_percent: quota.primary_used_percent,
        primary_window_seconds: quota.primary_window_seconds,
        primary_reset_at: quota.primary_reset_at,
        secondary_used_percent: quota.secondary_used_percent,
        secondary_window_seconds: quota.secondary_window_seconds,
        secondary_reset_at: quota.secondary_reset_at,
        reset_credits_available: quota.reset_credits_available,
        checked_at,
    })
}
#[allow(clippy::too_many_arguments)]
pub fn prepare_quota_reset_request(
    plugin: &Plugin,
    client: &Client,
    endpoints: &CodexEndpoints,
    access_token: &str,
    account_id: Option<&str>,
    is_fedramp: bool,
    redeem_request_id: &str,
) -> Result<reqwest::Request, CodexConnectorError> {
    let mut metadata = backend_metadata(endpoints, access_token, account_id, is_fedramp);
    metadata["redeem_request_id"] = json!(redeem_request_id);
    prepare(
        client,
        plugin,
        "quota_reset_plan",
        &metadata,
        &endpoints.responses_base_url,
        Method::POST,
        Some(access_token),
    )
}
pub async fn consume_quota_reset_credit(
    plugin: &Plugin,
    client: &Client,
    request: reqwest::Request,
    response_header_timeout: Duration,
    stream_idle_timeout: Duration,
) -> Result<CodexQuotaResetResult, CodexConnectorError> {
    let value = execute_plan(
        client,
        plugin,
        request,
        "quota_reset_parse",
        response_header_timeout,
        stream_idle_timeout,
        MAX_QUOTA_RESET_RESPONSE_BYTES,
    )
    .await?;
    let outcome = match value["outcome"].as_str() {
        Some("reset") => CodexQuotaResetOutcome::Reset,
        Some("nothing_to_reset") => CodexQuotaResetOutcome::NothingToReset,
        Some("no_credit") => CodexQuotaResetOutcome::NoCredit,
        Some("already_redeemed") => CodexQuotaResetOutcome::AlreadyRedeemed,
        _ => return Err(CodexConnectorError::InvalidQuotaResponse),
    };
    let windows_reset = value["windows_reset"]
        .as_i64()
        .and_then(|v| i32::try_from(v).ok())
        .filter(|v| (0..=2).contains(v))
        .ok_or(CodexConnectorError::InvalidQuotaResponse)?;
    Ok(CodexQuotaResetResult {
        outcome,
        windows_reset,
    })
}
#[cfg(test)]
mod tests {
    use reqwest::header::USER_AGENT;
    use std::sync::Arc;

    use super::*;
    use crate::application::oauth::protocol::{
        read_body, validate_plan_headers as validate_headers,
    };
    use bytes::Bytes;

    fn validate_plan_headers(
        plan: &Value,
        metadata: &Value,
        access_token: Option<&str>,
    ) -> Result<reqwest::header::HeaderMap, HostOauthError> {
        validate_headers(plan, |headers| {
            super::super::credential_headers_match(
                headers,
                access_token,
                metadata["account_id"].as_str(),
                metadata["is_fedramp"].as_bool().unwrap_or(false),
            )
        })
    }
    use axum::{
        Json, Router,
        http::{HeaderMap as AxumHeaderMap, StatusCode as AxumStatusCode},
        routing::{get, post},
    };
    use serde_json::json;
    use tokio::net::TcpListener;

    fn test_plugin() -> Arc<Plugin> {
        crate::test_plugins::codex_plugins()
            .get("codex")
            .expect("Codex test plugin must be configured")
    }

    #[test]
    fn maintenance_header_plan_cannot_change_credential_binding_or_shadow_auth() {
        let metadata = json!({"account_id":"account", "is_fedramp":true});
        let valid = json!({"headers":{
            "authorization":"Bearer selected-token",
            "chatgpt-account-id":"account",
            "x-openai-fedramp":"true",
        }});
        validate_plan_headers(&valid, &metadata, Some("selected-token")).unwrap();
        for (name, value) in [
            ("Authorization", "Bearer other-token"),
            ("ChatGPT-Account-ID", "account"),
            ("chatgpt-account-id", "other-account"),
            ("x-openai-fedramp", "false"),
            ("content-encoding", "gzip"),
            ("accept-encoding", "gzip"),
        ] {
            let mut invalid = valid.clone();
            invalid["headers"][name] = json!(value);
            assert!(
                validate_plan_headers(&invalid, &metadata, Some("selected-token")).is_err(),
                "{name} accepted"
            );
        }
        assert!(validate_plan_headers(&valid, &json!({}), None).is_err());
        assert!(validate_plan_headers(&valid, &json!({}), Some("selected-token")).is_err());
        let accountless = json!({"headers":{"authorization":"Bearer selected-token"}});
        validate_plan_headers(&accountless, &json!({}), Some("selected-token")).unwrap();
        assert!(validate_plan_headers(&accountless, &metadata, Some("selected-token")).is_err());
        validate_plan_headers(&json!({"headers":{}}), &json!({}), None).unwrap();
    }
    #[test]
    fn startup_requires_every_control_plane_command_even_without_bound_credentials() {
        let plugin = test_plugin();
        let manifest = plugin.manifest();
        validate_plugin_manifest(manifest).unwrap();
        for missing in CONTROL_PLANE_COMMANDS {
            let mut partial = manifest.clone();
            partial.commands.retain(|command| command != missing);
            assert!(
                matches!(
                    validate_plugin_manifest(&partial),
                    Err(CodexConnectorError::PluginUnavailable)
                ),
                "missing {missing} was accepted"
            );
        }
    }
    async fn mock_models(headers: AxumHeaderMap) -> Result<Json<Value>, AxumStatusCode> {
        validate_mock_codex_headers(&headers)?;
        Ok(Json(json!({
            "models": [
                {"slug": "gpt-5-codex", "supported_in_api": true},
                {"slug": "gpt-5-codex", "supported_in_api": true},
                {"slug": "internal-only", "supported_in_api": false}
            ]
        })))
    }

    async fn mock_quota(headers: AxumHeaderMap) -> Result<Json<Value>, AxumStatusCode> {
        validate_mock_codex_headers(&headers)?;
        Ok(Json(json!({
            "plan_type": "plus",
            "rate_limit": {
                "allowed": true,
                "limit_reached": false,
                "primary_window": {
                    "used_percent": 42,
                    "limit_window_seconds": 10800,
                    "reset_after_seconds": 60,
                    "reset_at": 1800000000
                },
                "secondary_window": null
            },
            "rate_limit_reset_credits": {"available_count": 2}
        })))
    }

    async fn mock_quota_reset(
        headers: AxumHeaderMap,
        Json(body): Json<Value>,
    ) -> Result<Json<Value>, AxumStatusCode> {
        validate_mock_codex_headers(&headers)?;
        if body["redeem_request_id"] != "redeem-123" {
            return Err(AxumStatusCode::BAD_REQUEST);
        }
        Ok(Json(json!({
            "code": "reset",
            "windows_reset": 2
        })))
    }

    fn validate_mock_codex_headers(headers: &AxumHeaderMap) -> Result<(), AxumStatusCode> {
        let authorization = headers
            .get("authorization")
            .and_then(|header| header.to_str().ok());
        let (expected_account_id, expected_fedramp) = match authorization {
            Some("Bearer access-token") => (Some("account-123"), Some("true")),
            Some("Bearer personal-access-token") => (None, None),
            _ => return Err(AxumStatusCode::UNAUTHORIZED),
        };
        let identity = test_plugin()
            .call("settings.describe/v1", &json!({}), &[])
            .unwrap()
            .metadata["defaults"]
            .clone();
        let common = [
            ("originator", identity["originator"].as_str().unwrap()),
            ("version", identity["client_version"].as_str().unwrap()),
        ];
        if common.iter().any(|(name, value)| {
            headers.get(*name).and_then(|header| header.to_str().ok()) != Some(*value)
        }) || headers
            .get("chatgpt-account-id")
            .and_then(|header| header.to_str().ok())
            != expected_account_id
            || headers
                .get("x-openai-fedramp")
                .and_then(|header| header.to_str().ok())
                != expected_fedramp
            || headers
                .get(USER_AGENT)
                .and_then(|header| header.to_str().ok())
                != identity["user_agent"].as_str()
        {
            return Err(AxumStatusCode::UNAUTHORIZED);
        }
        Ok(())
    }

    #[tokio::test]
    async fn models_and_quota_clients_use_codex_paths_headers_and_response_shapes() {
        let plugin = test_plugin();
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let address = listener.local_addr().unwrap();
        let router = Router::new()
            .route("/backend-api/codex/models", get(mock_models))
            .route("/backend-api/wham/usage", get(mock_quota))
            .route(
                "/backend-api/wham/rate-limit-reset-credits/consume",
                post(mock_quota_reset),
            );
        let server = tokio::spawn(async move {
            axum::serve(listener, router).await.unwrap();
        });
        let endpoints = CodexEndpoints::for_test(
            Url::parse(&format!("http://{address}")).unwrap(),
            Url::parse(&format!("http://{address}/backend-api/codex")).unwrap(),
        );
        let client = Client::new();
        let models = fetch_models(
            &plugin,
            &client,
            &endpoints,
            "access-token",
            Some("account-123"),
            true,
            Duration::from_secs(2),
            Duration::from_secs(2),
        )
        .await
        .unwrap();
        assert_eq!(models, vec!["gpt-5-codex"]);
        assert_eq!(
            fetch_models(
                &plugin,
                &client,
                &endpoints,
                "personal-access-token",
                None,
                false,
                Duration::from_secs(2),
                Duration::from_secs(2),
            )
            .await
            .unwrap(),
            vec!["gpt-5-codex"]
        );

        let quota = fetch_quota(
            &plugin,
            &client,
            &endpoints,
            "access-token",
            Some("account-123"),
            true,
            Duration::from_secs(2),
            Duration::from_secs(2),
        )
        .await
        .unwrap();
        assert!(quota.allowed);
        assert!(!quota.limit_reached);
        assert_eq!(quota.primary_used_percent, Some(42));
        assert_eq!(quota.primary_window_seconds, Some(10_800));
        assert_eq!(
            quota.primary_reset_at.map(|value| value.timestamp()),
            Some(1_800_000_000)
        );
        assert_eq!(quota.reset_credits_available, Some(2));
        assert!(
            fetch_quota(
                &plugin,
                &client,
                &endpoints,
                "personal-access-token",
                None,
                false,
                Duration::from_secs(2),
                Duration::from_secs(2),
            )
            .await
            .unwrap()
            .allowed
        );

        let request = prepare_quota_reset_request(
            &plugin,
            &client,
            &endpoints,
            "access-token",
            Some("account-123"),
            true,
            "redeem-123",
        )
        .unwrap();
        let reset = consume_quota_reset_credit(
            &plugin,
            &client,
            request,
            Duration::from_secs(2),
            Duration::from_secs(2),
        )
        .await
        .unwrap();
        assert_eq!(reset.outcome, CodexQuotaResetOutcome::Reset);
        assert_eq!(reset.windows_reset, 2);

        server.abort();
    }

    #[tokio::test]
    async fn host_limits_response_bytes_and_idle_time() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let address = listener.local_addr().unwrap();
        let router = Router::new()
            .route("/large", get(|| async { "123456" }))
            .route(
                "/slow",
                get(|| async {
                    let stream = futures_util::stream::once(async {
                        tokio::time::sleep(Duration::from_secs(1)).await;
                        Ok::<_, std::io::Error>(Bytes::from_static(b"x"))
                    });
                    axum::body::Body::from_stream(stream)
                }),
            );
        let server = tokio::spawn(async move {
            axum::serve(listener, router).await.unwrap();
        });
        let client = Client::new();
        let large = client
            .get(format!("http://{address}/large"))
            .send()
            .await
            .unwrap();
        assert!(matches!(
            read_body(large, Duration::from_secs(1), 4).await,
            Err(HostOauthError::UpstreamResponseTooLarge)
        ));
        let slow = client
            .get(format!("http://{address}/slow"))
            .send()
            .await
            .unwrap();
        assert!(matches!(
            read_body(slow, Duration::from_millis(10), 10).await,
            Err(HostOauthError::UpstreamTimeout)
        ));
        server.abort();
    }
    #[test]
    fn host_rejects_plan_target_or_authorization_scope_changes() {
        let plugin = test_plugin();
        let endpoints = CodexEndpoints::from_plugin(&plugin).unwrap();
        let client = Client::new();
        let metadata = backend_metadata(&endpoints, "access", None, false);
        assert!(matches!(
            prepare(
                &client,
                &plugin,
                "models_plan",
                &metadata,
                &parse_url(endpoints.oauth.metadata(), "issuer").unwrap(),
                Method::GET,
                Some("access")
            ),
            Err(CodexConnectorError::InvalidEndpoint)
        ));
        assert!(matches!(
            prepare(
                &client,
                &plugin,
                "models_plan",
                &metadata,
                &endpoints.responses_base_url,
                Method::GET,
                Some("different")
            ),
            Err(CodexConnectorError::InvalidCredential)
        ));
    }
}
