//! JWT-authenticated Console API for self-service and role-gated control-plane work.

mod plugins;

use axum::{
    Json, Router,
    extract::{DefaultBodyLimit, Extension, Path, Query, Request, State, rejection::JsonRejection},
    http::{HeaderMap, HeaderValue, Method, StatusCode, header},
    middleware::{self, Next},
    response::{IntoResponse, Response},
    routing::{get, post},
};
use chrono::{DateTime, NaiveDate, Utc};
use serde::{Deserialize, Serialize};
use tower_http::{
    cors::{AllowOrigin, CorsLayer},
    limit::RequestBodyLimitLayer,
};
use uuid::Uuid;

use crate::{
    application::{
        AuthError, ChannelModelDiscoveryError, ChannelModelDiscoveryInput,
        ChannelModelDiscoveryResponse, ChannelModelDiscoveryService, CodexConnectorError,
        CodexConnectorService, CodexOauthCompleteInput, CodexOauthStartResponse,
        CodexQuotaResetResponse, ConsoleAuthService, ControlPlaneCoordinator, ControlPlaneError,
        IssuedInvitation, IssuedRegistrationInvitationCode, IssuedSession, IssuedTemporaryPassword,
        ModelImportRequest, ModelSyncError, ModelSyncPreview, ModelSyncPreviewRequest,
        ModelSyncResponse, ModelSyncService, ProxyTestError, ProxyTestInput, ProxyTestResponse,
        ProxyTestService, RegistrationInvitationCodeCreateInput,
        RegistrationInvitationCodeUpdateInput, SelfRegistrationInput, SystemLoadReport,
        SystemMetricsService,
    },
    domain::{ConsolePrincipal, UserRole},
    persistence::{
        ApiKeyCreate, ApiKeyListFilter, ApiKeyPolicyInput, ApiKeyUpdate, ChannelGroupStatusWindow,
        CodexCredentialBatchInput, CodexCredentialExportBundle, CodexCredentialExportInput,
        CodexCredentialImportInput, CodexCredentialUpdateInput, CodexCredentialView,
        CodexOauthStartInput, CodexQuotaWindowHistory, ConfigTemplateCreateInput,
        ConfigTemplateInput, ConsoleApiKey, ControlPlaneMutation, CostStatisticsFilter,
        InviteUserInput, ModelInput, ModelRuleCreateInput, PageOptions, PageResult,
        ProxyCreateInput, ProxyInput, RequestLogFilter, SelfApiKeyCreate, SelfApiKeyUpdate,
        SelfCodexQuotaCredentialView, SelfCodexQuotaWindowHistory, SpendLeaderboardFilter,
        SpendLeaderboardPeriod, StatisticsGranularity, SystemSettingsInput, UserBatchUpdateInput,
        UserGroupInput, UserListFilter, UserSettingsInput, UserUpdateInput,
    },
    runtime_config::ConfigError,
};

const REFRESH_COOKIE_NAME: &str = "__Host-ai_gateway_refresh";

#[derive(Clone)]
pub struct ConsoleState {
    pub coordinator: ControlPlaneCoordinator,
    pub codex_connector: CodexConnectorService,
    pub channel_models: ChannelModelDiscoveryService,
    pub proxy_tests: ProxyTestService,
    pub model_sync: ModelSyncService,
    pub auth: ConsoleAuthService,
    pub request_logs: crate::persistence::RequestLogQueries,
    pub system_metrics: SystemMetricsService,
    pub console_body_bytes: usize,
    pub auth_body_bytes: usize,
    pub allowed_origins: Vec<String>,
}

/// Builds the dedicated Console listener. `admin` is only a user role; no
/// `/admin` namespace or static process-wide bearer credential exists here.
pub fn router(state: ConsoleState) -> Router {
    let auth_routes = Router::new()
        .route("/console/v1/auth/login", post(login))
        .route("/console/v1/auth/register", post(register))
        .route("/console/v1/auth/refresh", post(refresh))
        .route(
            "/console/v1/auth/activate-invitation",
            post(activate_invitation),
        )
        .layer(DefaultBodyLimit::disable())
        .layer(RequestBodyLimitLayer::new(state.auth_body_bytes));

    let self_routes = Router::new()
        .route("/console/v1/me", get(get_me).patch(update_me))
        .route(
            "/console/v1/me/settings",
            get(get_user_settings).put(update_user_settings),
        )
        .route("/console/v1/me/password", post(change_password))
        .route(
            "/console/v1/me/sessions",
            get(list_sessions).delete(revoke_other_sessions),
        )
        .route(
            "/console/v1/me/sessions/{id}",
            axum::routing::delete(revoke_session),
        )
        .route(
            "/console/v1/me/api-keys",
            get(list_own_api_keys).post(create_own_api_key),
        )
        .route(
            "/console/v1/me/api-key-options",
            get(get_own_api_key_options),
        )
        .route("/console/v1/me/api-hosts", get(get_api_hosts))
        .route("/console/v1/model-options", get(list_model_options))
        .route(
            "/console/v1/me/api-keys/{id}",
            get(get_own_api_key)
                .put(update_own_api_key)
                .delete(delete_own_api_key),
        )
        .route(
            "/console/v1/me/api-keys/{id}/revoke",
            post(revoke_own_api_key),
        )
        .route("/console/v1/me/request-logs", get(list_own_request_logs))
        .route("/console/v1/me/request-logs/{id}", get(get_own_request_log))
        .route("/console/v1/me/usage", get(get_own_usage))
        .route("/console/v1/me/codex-quotas", get(list_own_codex_quotas))
        .route(
            "/console/v1/me/codex-quotas/{id}/windows",
            get(get_own_codex_quota_window_history),
        );

    let statistics_routes = Router::new()
        .route(
            "/console/v1/statistics/channel-group-status",
            get(get_channel_group_status),
        )
        .route("/console/v1/statistics/costs", get(get_own_cost_statistics))
        .route(
            "/console/v1/statistics/costs/summary",
            get(get_own_cost_summary),
        )
        .route(
            "/console/v1/statistics/spend-leaderboard",
            get(get_spend_leaderboard),
        );

    let control_routes = Router::new()
        .route("/console/v1/users", get(list_users).post(invite_user))
        .route("/console/v1/users/batch", post(update_users_batch))
        .route(
            "/console/v1/users/{id}/invitation",
            post(reissue_user_invitation),
        )
        .route(
            "/console/v1/users/{id}/temporary-password",
            post(issue_user_temporary_password),
        )
        .route(
            "/console/v1/users/{id}",
            get(get_user).patch(update_user).delete(delete_user),
        )
        .route(
            "/console/v1/user-groups",
            get(list_user_groups).post(create_user_group),
        )
        .route(
            "/console/v1/user-groups/{id}",
            get(get_user_group)
                .put(update_user_group)
                .delete(delete_user_group),
        )
        .route(
            "/console/v1/registration-invitation-codes",
            get(list_registration_invitation_codes).post(create_registration_invitation_code),
        )
        .route(
            "/console/v1/registration-invitation-codes/{id}",
            get(get_registration_invitation_code).put(update_registration_invitation_code),
        )
        .route(
            "/console/v1/api-key-policies",
            get(list_api_key_policies).post(create_api_key_policy),
        )
        .route(
            "/console/v1/api-key-policies/{id}",
            get(get_api_key_policy).put(update_api_key_policy),
        )
        .route("/console/v1/models", get(list_models).post(create_model))
        .route("/console/v1/models/onboarding", post(onboard_model))
        .route(
            "/console/v1/catalog/models/sync/preview",
            post(preview_models_sync),
        )
        .route("/console/v1/catalog/models/import", post(import_models))
        .route(
            "/console/v1/models/{id}",
            get(get_model).put(update_model).delete(delete_model),
        )
        .route(
            "/console/v1/api-keys",
            get(list_api_keys).post(create_api_key),
        )
        .route(
            "/console/v1/api-keys/{id}",
            get(get_api_key).put(update_api_key).delete(delete_api_key),
        )
        .route("/console/v1/api-keys/{id}/revoke", post(revoke_api_key))
        .route(
            "/console/v1/routing/topology-summary",
            get(get_topology_summary),
        )
        .route(
            "/console/v1/routing/upstream-credentials",
            get(list_upstream_credentials).post(create_upstream_credential),
        )
        .route(
            "/console/v1/routing/accesses",
            get(list_upstream_accesses).post(create_upstream_access),
        )
        .route(
            "/console/v1/routing/accesses/{id}",
            get(get_upstream_access).put(update_upstream_access),
        )
        .route(
            "/console/v1/routing/groups",
            get(list_routing_groups).post(create_routing_group),
        )
        .route(
            "/console/v1/routing/groups/{id}",
            get(get_routing_group)
                .put(update_routing_group)
                .delete(delete_routing_group),
        )
        .route(
            "/console/v1/routing/logical-channels",
            get(list_logical_channels).post(create_logical_channel),
        )
        .route(
            "/console/v1/routing/logical-channels/{id}",
            get(get_logical_channel)
                .put(update_logical_channel)
                .delete(delete_logical_channel),
        )
        .route(
            "/console/v1/routing/capabilities",
            get(list_channel_capabilities).post(create_channel_capability),
        )
        .route(
            "/console/v1/routing/capabilities/batch",
            post(update_capabilities_batch),
        )
        .route(
            "/console/v1/routing/capabilities/{id}/recover",
            post(recover_capability),
        )
        .route(
            "/console/v1/routing/capabilities/{id}",
            get(get_channel_capability)
                .put(update_channel_capability)
                .delete(delete_channel_capability),
        )
        .route(
            "/console/v1/routing/operation-rules",
            get(list_operation_rules).post(create_operation_rule),
        )
        .route(
            "/console/v1/routing/profiles",
            get(list_routing_profiles).post(create_rule),
        )
        .route(
            "/console/v1/routing/profiles/{id}",
            get(get_routing_profile),
        )
        .route(
            "/console/v1/routing/operation-rules/{id}",
            get(get_operation_rule).put(update_operation_rule),
        )
        .route(
            "/console/v1/routing/upstream-credentials/{id}",
            get(get_upstream_credential)
                .put(update_upstream_credential)
                .delete(delete_upstream_credential),
        )
        .route(
            "/console/v1/routing/channels/models/discover",
            post(discover_channel_models),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex",
            get(list_codex_credentials).post(import_codex_credential),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/oauth/flows",
            post(start_codex_oauth),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/export",
            post(export_codex_credentials),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/batch",
            post(update_codex_credentials_batch),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/oauth/flows/{id}/complete",
            post(complete_codex_oauth),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/{id}",
            get(get_codex_credential)
                .put(update_codex_credential)
                .delete(delete_codex_credential),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/{id}/refresh",
            post(refresh_codex_credential),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/{id}/quota/refresh",
            post(refresh_codex_quota),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/{id}/quota/windows",
            get(get_codex_quota_window_history),
        )
        .route(
            "/console/v1/routing/upstream-credentials/codex/{id}/quota/reset",
            post(reset_codex_quota),
        )
        .route(
            "/console/v1/network/proxies",
            get(list_proxies).post(create_proxy),
        )
        .route("/console/v1/network/proxies/test", post(test_proxy))
        .route(
            "/console/v1/network/proxies/{id}",
            get(get_proxy).put(update_proxy).delete(delete_proxy),
        )
        .route(
            "/console/v1/transforms/templates",
            get(list_config_templates).post(create_config_template),
        )
        .route(
            "/console/v1/transforms/templates/{id}",
            get(get_config_template).put(update_config_template),
        )
        .route("/console/v1/request-logs", get(list_all_request_logs))
        .route("/console/v1/request-logs/{id}", get(get_request_log))
        .route("/console/v1/audit-logs", get(list_audit_logs))
        .route("/console/v1/search", get(search_console_entities))
        .route(
            "/console/v1/system/settings",
            get(get_system_settings).put(update_system_settings),
        )
        .route(
            "/console/v1/system/settings/general",
            axum::routing::patch(patch_system_settings_general),
        )
        .route(
            "/console/v1/system/settings/upstream",
            axum::routing::patch(patch_system_settings_upstream),
        )
        .route(
            "/console/v1/system/settings/websocket",
            axum::routing::patch(patch_system_settings_websocket),
        )
        .route(
            "/console/v1/system/settings/reliability",
            axum::routing::patch(patch_system_settings_reliability),
        )
        .route(
            "/console/v1/system/settings/testing",
            axum::routing::patch(patch_system_settings_testing),
        )
        .route(
            "/console/v1/system/settings/affinity",
            axum::routing::patch(patch_system_settings_affinity),
        )
        .route(
            "/console/v1/system/session-affinity/cache",
            get(get_session_affinity_cache).delete(clear_session_affinity_cache),
        )
        .route(
            "/console/v1/system/statistics/costs",
            get(get_system_cost_statistics),
        )
        .route("/console/v1/system/load", get(get_system_load))
        .route("/console/v1/system/connectors", get(list_connector_plugins))
        .route("/console/v1/system/reload", post(reload))
        .merge(plugins::routes())
        .route_layer(middleware::from_fn(require_admin));

    let password_change_routes = Router::new()
        .route("/console/v1/auth/logout", post(logout))
        .route(
            "/console/v1/auth/complete-password-reset",
            post(complete_password_reset),
        )
        .layer(DefaultBodyLimit::disable())
        .layer(RequestBodyLimitLayer::new(state.auth_body_bytes));

    let full_session_routes = self_routes
        .merge(statistics_routes)
        .merge(control_routes)
        .route_layer(middleware::from_fn(require_full_session));

    let authenticated = password_change_routes
        .merge(full_session_routes)
        .route_layer(middleware::from_fn_with_state(state.clone(), authenticate))
        .layer(DefaultBodyLimit::disable())
        .layer(RequestBodyLimitLayer::new(state.console_body_bytes));

    Router::new()
        .merge(auth_routes)
        .merge(authenticated)
        .merge(
            plugins::upload_routes()
                .route_layer(middleware::from_fn(require_admin))
                .route_layer(middleware::from_fn(require_full_session))
                .route_layer(middleware::from_fn_with_state(state.clone(), authenticate)),
        )
        .layer(middleware::from_fn(no_store))
        .layer(cors_layer(&state.allowed_origins))
        .with_state(state)
}

async fn authenticate(
    State(state): State<ConsoleState>,
    mut request: Request,
    next: Next,
) -> Response {
    let Some(token) = bearer_token(request.headers()) else {
        return unauthorized();
    };
    match state.auth.authenticate_access_token(token).await {
        Ok(principal) => {
            request.extensions_mut().insert(principal);
            next.run(request).await
        }
        Err(_) => unauthorized(),
    }
}

async fn require_admin(request: Request, next: Next) -> Response {
    if request
        .extensions()
        .get::<ConsolePrincipal>()
        .is_some_and(|principal| principal.role().is_admin())
    {
        next.run(request).await
    } else {
        forbidden()
    }
}

async fn require_full_session(request: Request, next: Next) -> Response {
    if request
        .extensions()
        .get::<ConsolePrincipal>()
        .is_some_and(|principal| !principal.session_purpose().requires_password_change())
    {
        next.run(request).await
    } else {
        (
            StatusCode::FORBIDDEN,
            Json(ErrorBody::new("password_change_required")),
        )
            .into_response()
    }
}

async fn no_store(request: Request, next: Next) -> Response {
    let mut response = next.run(request).await;
    response
        .headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    response
}

fn cors_layer(origins: &[String]) -> CorsLayer {
    let base = CorsLayer::new()
        .allow_methods([
            Method::GET,
            Method::POST,
            Method::PUT,
            Method::PATCH,
            Method::DELETE,
        ])
        .allow_headers([
            header::AUTHORIZATION,
            header::CONTENT_TYPE,
            header::IF_MATCH,
            axum::http::HeaderName::from_static("x-plugin-authorization"),
        ])
        .expose_headers([header::ETAG]);
    if origins.is_empty() {
        base
    } else {
        let origins = origins
            .iter()
            .map(|origin| HeaderValue::from_str(origin).expect("validated Console origin"))
            .collect::<Vec<_>>();
        base.allow_origin(AllowOrigin::list(origins))
            .allow_credentials(true)
    }
}

fn bearer_token(headers: &HeaderMap) -> Option<&str> {
    headers
        .get(header::AUTHORIZATION)?
        .to_str()
        .ok()?
        .strip_prefix("Bearer ")
        .filter(|token| !token.is_empty())
}

fn refresh_cookie(headers: &HeaderMap) -> Option<&str> {
    headers
        .get(header::COOKIE)?
        .to_str()
        .ok()?
        .split(';')
        .map(str::trim)
        .find_map(|entry| entry.strip_prefix(&format!("{REFRESH_COOKIE_NAME}=")))
        .filter(|token| !token.is_empty())
}

fn apply_refresh_cookie(
    response: &mut Response,
    refresh_token: &str,
    refresh_expires_at: DateTime<Utc>,
) {
    let max_age = refresh_expires_at
        .signed_duration_since(Utc::now())
        .num_seconds()
        .max(0);
    let cookie = format!(
        "{REFRESH_COOKIE_NAME}={refresh_token}; Path=/; HttpOnly; Secure; SameSite=Lax; Max-Age={max_age}"
    );
    response.headers_mut().insert(
        header::SET_COOKIE,
        HeaderValue::from_str(&cookie).expect("opaque refresh cookie is valid"),
    );
}

fn clear_refresh_cookie(response: &mut Response) {
    response.headers_mut().insert(
        header::SET_COOKIE,
        HeaderValue::from_static(
            "__Host-ai_gateway_refresh=; Path=/; HttpOnly; Secure; SameSite=Lax; Max-Age=0",
        ),
    );
}

fn unauthorized() -> Response {
    (
        StatusCode::UNAUTHORIZED,
        Json(ErrorBody::new("unauthorized")),
    )
        .into_response()
}

fn forbidden() -> Response {
    (StatusCode::FORBIDDEN, Json(ErrorBody::new("forbidden"))).into_response()
}

mod dto;
mod error;
mod handlers_admin_routing;
mod handlers_admin_system;
mod handlers_admin_users;
mod handlers_self;

use dto::*;
use error::*;
use handlers_admin_routing::*;
use handlers_admin_system::*;
use handlers_admin_users::*;
use handlers_self::*;
