use std::{convert::identity, time::Duration};

use ai_gateway_connector_host::Plugin;
use ai_gateway_connector_sdk::{
    OAUTH_AUTHORIZE_URL, OAUTH_ENDPOINTS, OAUTH_EXCHANGE_PARSE, OAUTH_EXCHANGE_PLAN,
    OAUTH_PARSE_CALLBACK, OAUTH_REFRESH_PARSE, OAUTH_REFRESH_PLAN, PluginOutput,
};
use bytes::{Bytes, BytesMut};
use futures_util::StreamExt;
use reqwest::{
    Client, Method, Request, Response, Url,
    header::{AUTHORIZATION, HeaderMap, HeaderName, HeaderValue},
};
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::time::timeout;

use crate::{
    domain::CompiledChannelUpstreamPolicy,
    upstream::{ResolvedUpstreamPolicy, UpstreamClientError, UpstreamClientRegistry},
};

use super::HostOauthError;

const MAX_TOKEN_RESPONSE_BYTES: usize = 1024 * 1024;

#[derive(Clone, Debug)]
pub struct HostOauthEndpoints {
    issuer: Url,
    metadata: Value,
    token_headers_match: fn(&HeaderMap) -> bool,
}

impl HostOauthEndpoints {
    pub fn from_plugin(plugin: &Plugin) -> Result<Self, HostOauthError> {
        validate_host_oauth_contract(plugin)?;
        Self::from_metadata(call(plugin, OAUTH_ENDPOINTS, &json!({}), &[], identity)?.metadata)
    }

    pub(crate) fn from_metadata(metadata: Value) -> Result<Self, HostOauthError> {
        Ok(Self {
            issuer: parse_url(&metadata, "issuer")?,
            metadata,
            token_headers_match: |headers| !headers.contains_key(AUTHORIZATION),
        })
    }

    pub(crate) fn with_token_header_policy(
        mut self,
        headers_match: fn(&HeaderMap) -> bool,
    ) -> Self {
        self.token_headers_match = headers_match;
        self
    }

    pub(crate) fn metadata(&self) -> &Value {
        &self.metadata
    }

    pub(super) fn authorize_url(
        &self,
        plugin: &Plugin,
        challenge: &str,
        state: &str,
    ) -> Result<String, HostOauthError> {
        let url: String = decode(
            plugin,
            OAUTH_AUTHORIZE_URL,
            &json!({"endpoints":self.metadata,"challenge":challenge,"state":state}),
            &[],
        )?;
        if parse_url(&json!({"url": url}), "url")?.origin() != self.issuer.origin() {
            return Err(HostOauthError::InvalidEndpoint);
        }
        Ok(url)
    }

    pub fn prepare_refresh(
        &self,
        plugin: &Plugin,
        client: &HostOauthClient,
        refresh_token: &str,
    ) -> Result<HostOauthRefreshPlan, HostOauthError> {
        prepare_plan(
            client.client(),
            plugin,
            OAUTH_REFRESH_PLAN,
            &json!({"endpoints":self.metadata,"refresh_token":refresh_token}),
            &self.issuer,
            Method::POST,
            self.token_headers_match,
        )
        .map(HostOauthRefreshPlan)
    }
}

pub(crate) fn validate_host_oauth_contract(plugin: &Plugin) -> Result<(), HostOauthError> {
    plugin
        .validate_attempt_contract()
        .map_err(|_| HostOauthError::PluginUnavailable)?;
    if plugin.supports_host_oauth() {
        Ok(())
    } else {
        Err(HostOauthError::PluginUnavailable)
    }
}

pub struct HostOauthRefreshPlan(Request);

/// Uses the host's outbound client registry, including its no-redirect policy.
pub struct HostOauthClient {
    client: Client,
    policy: ResolvedUpstreamPolicy,
}

impl HostOauthClient {
    pub fn new(
        registry: &UpstreamClientRegistry,
        channel: &CompiledChannelUpstreamPolicy,
        policy: ResolvedUpstreamPolicy,
    ) -> Result<Self, UpstreamClientError> {
        Ok(Self {
            client: registry.client_for(channel, policy)?,
            policy,
        })
    }

    pub(crate) fn client(&self) -> &Client {
        &self.client
    }

    pub(crate) fn policy(&self) -> ResolvedUpstreamPolicy {
        self.policy
    }

    pub async fn exchange_code(
        &self,
        plugin: &Plugin,
        endpoints: &HostOauthEndpoints,
        code: &str,
        verifier: &str,
    ) -> Result<ExchangedTokens, HostOauthError> {
        let request = prepare_plan(
            &self.client,
            plugin,
            OAUTH_EXCHANGE_PLAN,
            &json!({"endpoints":endpoints.metadata,"code":code,"verifier":verifier}),
            &endpoints.issuer,
            Method::POST,
            endpoints.token_headers_match,
        )?;
        let tokens: ExchangedTokens = self
            .execute_token_plan(plugin, request, OAUTH_EXCHANGE_PARSE)
            .await?;
        if tokens.access_token.is_empty()
            || tokens.refresh_token.is_empty()
            || tokens.id_token.as_deref() == Some("")
        {
            return Err(HostOauthError::InvalidTokenResponse);
        }
        Ok(tokens)
    }

    pub async fn refresh_tokens(
        &self,
        plugin: &Plugin,
        plan: HostOauthRefreshPlan,
    ) -> Result<RefreshedTokens, HostOauthError> {
        let tokens: RefreshedTokens = self
            .execute_token_plan(plugin, plan.0, OAUTH_REFRESH_PARSE)
            .await?;
        let updates = [
            tokens.id_token.as_deref(),
            tokens.access_token.as_deref(),
            tokens.refresh_token.as_deref(),
        ];
        if updates.iter().all(Option::is_none) || updates.contains(&Some("")) {
            return Err(HostOauthError::InvalidTokenResponse);
        }
        Ok(tokens)
    }

    async fn execute_token_plan<T: serde::de::DeserializeOwned>(
        &self,
        plugin: &Plugin,
        request: Request,
        command: &str,
    ) -> Result<T, HostOauthError> {
        decoded(
            execute_plan(
                &self.client,
                plugin,
                request,
                command,
                self.policy.timeouts().response_header(),
                self.policy.timeouts().stream_idle(),
                MAX_TOKEN_RESPONSE_BYTES,
            )
            .await?,
        )
    }
}

#[derive(Deserialize)]
pub struct ExchangedTokens {
    pub id_token: Option<String>,
    pub access_token: String,
    pub refresh_token: String,
}

#[derive(Deserialize)]
pub struct RefreshedTokens {
    pub id_token: Option<String>,
    pub access_token: Option<String>,
    pub refresh_token: Option<String>,
}

#[derive(Deserialize)]
pub(super) struct CallbackCode {
    pub code: String,
    pub state: String,
}

pub(super) fn parse_callback_url(
    plugin: &Plugin,
    url: &str,
) -> Result<CallbackCode, HostOauthError> {
    decode(plugin, OAUTH_PARSE_CALLBACK, &json!({"url":url}), &[])
}

pub(crate) fn parse_url(value: &Value, key: &str) -> Result<Url, HostOauthError> {
    let url = Url::parse(value[key].as_str().ok_or(HostOauthError::InvalidEndpoint)?)
        .map_err(|_| HostOauthError::InvalidEndpoint)?;
    if !matches!(url.scheme(), "https" | "http")
        || url.host_str().is_none()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.fragment().is_some()
    {
        return Err(HostOauthError::InvalidEndpoint);
    }
    Ok(url)
}

fn call(
    plugin: &Plugin,
    command: &str,
    metadata: &Value,
    body: &[u8],
    classify_rejection: impl FnOnce(HostOauthError) -> HostOauthError,
) -> Result<PluginOutput, HostOauthError> {
    let mut output = plugin
        .call(command, metadata, body)
        .map_err(|_| HostOauthError::PluginUnavailable)?;
    if let Some(error) = output.metadata.get_mut("protocol_error") {
        let error = match error.as_str() {
            Some("InvalidEndpoint") => HostOauthError::InvalidEndpoint,
            Some("InvalidCallback") => HostOauthError::InvalidCallback,
            Some("OauthDenied") => HostOauthError::OauthDenied,
            Some("InvalidCredential") => HostOauthError::InvalidCredential,
            Some("InvalidTokenResponse") => HostOauthError::InvalidTokenResponse,
            Some("RefreshTokenInvalid") => HostOauthError::RefreshTokenInvalid,
            _ => match protocol_status(error, "TokenEndpointStatus") {
                Some(status) => HostOauthError::TokenEndpointStatus(status),
                None => HostOauthError::Protocol(error.take()),
            },
        };
        return Err(classify_rejection(error));
    }
    output.metadata = output
        .metadata
        .get_mut("result")
        .map(Value::take)
        .ok_or(HostOauthError::PluginUnavailable)?;
    Ok(output)
}

pub(crate) fn protocol_status(error: &Value, key: &str) -> Option<u16> {
    error
        .get(key)
        .and_then(Value::as_u64)
        .and_then(|value| u16::try_from(value).ok())
}

pub(crate) fn decode<T: serde::de::DeserializeOwned>(
    plugin: &Plugin,
    command: &str,
    metadata: &Value,
    body: &[u8],
) -> Result<T, HostOauthError> {
    decoded(call(plugin, command, metadata, body, identity)?.metadata)
}

pub(crate) fn decoded<T: serde::de::DeserializeOwned>(value: Value) -> Result<T, HostOauthError> {
    serde_json::from_value(value).map_err(|_| HostOauthError::PluginUnavailable)
}

pub(crate) fn prepare_plan(
    client: &Client,
    plugin: &Plugin,
    command: &str,
    metadata: &Value,
    scope: &Url,
    method: Method,
    headers_match: impl FnOnce(&HeaderMap) -> bool,
) -> Result<Request, HostOauthError> {
    let plan = call(plugin, command, metadata, &[], identity)?;
    let url = parse_url(&plan.metadata, "url")?;
    if url.origin() != scope.origin() || plan.metadata["method"].as_str() != Some(method.as_str()) {
        return Err(HostOauthError::InvalidEndpoint);
    }
    let headers = validate_plan_headers(&plan.metadata, headers_match)?;
    client
        .request(method, url)
        .headers(headers)
        .body(plan.body)
        .build()
        .map_err(|_| HostOauthError::UpstreamUnavailable)
}

pub(crate) fn validate_plan_headers(
    plan: &Value,
    headers_match: impl FnOnce(&HeaderMap) -> bool,
) -> Result<HeaderMap, HostOauthError> {
    let headers = plan["headers"]
        .as_object()
        .ok_or(HostOauthError::InvalidCredential)?;
    let mut planned_headers = HeaderMap::new();
    for (name, value) in headers {
        let name = HeaderName::from_bytes(name.as_bytes())
            .map_err(|_| HostOauthError::InvalidCredential)?;
        if crate::request_policy::connector_header_is_forbidden(&name)
            || planned_headers.contains_key(&name)
        {
            return Err(HostOauthError::InvalidCredential);
        }
        let value = value.as_str().ok_or(HostOauthError::InvalidCredential)?;
        planned_headers.insert(
            name,
            HeaderValue::from_str(value).map_err(|_| HostOauthError::InvalidCredential)?,
        );
    }
    if !headers_match(&planned_headers) {
        return Err(HostOauthError::InvalidCredential);
    }
    Ok(planned_headers)
}

pub(crate) async fn execute_plan(
    client: &Client,
    plugin: &Plugin,
    request: Request,
    command: &str,
    header_timeout: Duration,
    idle_timeout: Duration,
    maximum: usize,
) -> Result<Value, HostOauthError> {
    let response = timeout(header_timeout, client.execute(request))
        .await
        .map_err(|_| HostOauthError::UpstreamTimeout)?
        .map_err(|_| HostOauthError::UpstreamUnavailable)?;
    let status = response.status().as_u16();
    let body = read_body(response, idle_timeout, maximum).await?;
    let output = call(plugin, command, &json!({"status":status}), &body, |error| {
        if command != OAUTH_REFRESH_PARSE {
            return error;
        }
        let error = match error {
            HostOauthError::TokenEndpointStatus(reported) if reported != status => {
                HostOauthError::InvalidTokenResponse
            }
            error => error,
        };
        match status {
            429 | 503 => HostOauthError::RetryableRefreshRejection(Box::new(error)),
            _ => error,
        }
    })?;
    Ok(output.metadata)
}

pub(crate) async fn read_body(
    response: Response,
    stream_idle_timeout: Duration,
    maximum_bytes: usize,
) -> Result<Bytes, HostOauthError> {
    if response
        .content_length()
        .is_some_and(|length| length > maximum_bytes as u64)
    {
        return Err(HostOauthError::UpstreamResponseTooLarge);
    }
    let mut body = BytesMut::new();
    let mut stream = response.bytes_stream();
    loop {
        match timeout(stream_idle_timeout, stream.next()).await {
            Ok(Some(Ok(chunk))) => {
                if body.len().saturating_add(chunk.len()) > maximum_bytes {
                    return Err(HostOauthError::UpstreamResponseTooLarge);
                }
                body.extend_from_slice(&chunk);
            }
            Ok(Some(Err(_))) => return Err(HostOauthError::UpstreamUnavailable),
            Ok(None) => return Ok(body.freeze()),
            Err(_) => return Err(HostOauthError::UpstreamTimeout),
        }
    }
}
