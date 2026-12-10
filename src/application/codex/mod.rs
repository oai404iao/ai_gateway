mod attempt;
mod protocol;
mod runtime;
#[cfg(all(test, feature = "sqlite-backend", target_os = "linux"))]
#[path = "../../../tests/contracts/sqlite_codex_application.rs"]
mod sqlite_tests;

use std::{borrow::Cow, collections::HashMap, sync::Arc};

use ai_gateway_connector_host::Plugin;
use ai_gateway_connector_sdk::PluginManifest;
use chrono::{DateTime, Utc};
use futures_util::{StreamExt, stream};
use serde::{Deserialize, Serialize};
use thiserror::Error;
use tokio::sync::Mutex;
use uuid::Uuid;

use crate::{
    domain::{ApiFormat, ChannelTimeoutPolicy, CompiledChannelUpstreamPolicy, ConnectorKind},
    persistence::{
        CodexCredentialBatchInput, CodexCredentialCreate, CodexCredentialExportBundle,
        CodexCredentialExportInput, CodexCredentialImportInput, CodexCredentialRecord,
        CodexCredentialUpdateInput, CodexCredentialView, CodexOauthStartInput,
        CodexQuotaResetOutcome, CodexQuotaWindowHistory, CodexTokenRefreshUpdate,
        ControlPlaneRepository, MutationResult, OauthCredentialRuntimeRecord, RepositoryError,
        SelfCodexQuotaCredentialView, SelfCodexQuotaWindowHistory,
    },
    runtime_config::RuntimeConfig,
    transforms::TransformPlan,
    upstream::{ResolvedUpstreamPolicy, UpstreamClientError, UpstreamClientRegistry},
};

use super::{
    CodexCredentialBatchResult, ControlPlaneCoordinator, ControlPlaneError,
    oauth::{
        HostOauthClient, HostOauthCredentialRuntime, HostOauthEndpoints, HostOauthError,
        HostOauthService,
    },
};
use protocol::{
    CodexEndpoints, consume_quota_reset_credit, fetch_models, fetch_quota, parse_identity,
    parse_jwt_expiration, prepare_quota_reset_request,
};
use runtime::{CodexCredentialContext, compile_credential};

pub(crate) use attempt::{CodexAttemptError, HostOauthAttempt, plugin_error};

const ACCESS_TOKEN_REFRESH_WINDOW: chrono::Duration = chrono::Duration::minutes(5);
const REFRESH_FALLBACK_AGE: chrono::Duration = chrono::Duration::days(8);
const QUOTA_REFRESH_INTERVAL: chrono::Duration = chrono::Duration::minutes(15);
const MAINTENANCE_CONCURRENCY: usize = 8;

type CredentialQuotaLocks = Arc<Mutex<HashMap<Uuid, Arc<Mutex<()>>>>>;

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct CodexOauthCompleteInput {
    pub callback_url: String,
}

#[derive(Clone, Serialize)]
pub struct CodexOauthStartResponse {
    pub flow_id: Uuid,
    pub authorization_url: String,
    pub expires_at: DateTime<Utc>,
}

#[derive(Clone, Serialize)]
pub struct CodexQuotaResetResponse {
    pub outcome: CodexQuotaResetOutcome,
    pub windows_reset: i32,
    pub quota_refreshed: bool,
    pub correlation_id: Uuid,
}

#[derive(Clone)]
pub struct CodexConnectorService {
    repository: ControlPlaneRepository,
    coordinator: ControlPlaneCoordinator,
    runtime_config: Arc<RuntimeConfig>,
    upstream_clients: Arc<UpstreamClientRegistry>,
    oauth: HostOauthService<CodexCredentialContext, CodexConnectorError>,
    endpoints: Option<Arc<CodexEndpoints>>,
    plugin: Option<Arc<Plugin>>,
    external_plugin_id: Option<Arc<str>>,
    quota_locks: CredentialQuotaLocks,
    reload_lock: Arc<Mutex<()>>,
}

struct OauthMaintenance {
    credential_id: Uuid,
    plugin_id: String,
    refresh_generation: Option<i64>,
    refresh_quota: bool,
}

impl OauthMaintenance {
    fn due(record: &OauthCredentialRuntimeRecord, now: DateTime<Utc>) -> Option<Self> {
        if !record.enabled || record.runtime_status == "disabled" || record.reauth_required {
            return None;
        }
        let refresh_generation = refresh_due_at(
            record.access_token_expires_at,
            record.last_refreshed_at,
            now,
        )
        .then_some(record.refresh_generation);
        let refresh_quota =
            record.plugin_id == "codex" && quota_due_at(record.quota_checked_at, now);
        if refresh_generation.is_none() && !refresh_quota {
            return None;
        }
        Some(Self {
            credential_id: record.channel_id,
            plugin_id: record.plugin_id.clone(),
            refresh_generation,
            refresh_quota,
        })
    }
}

impl CodexConnectorService {
    pub(crate) fn validate_plugin(plugin: &Plugin) -> Result<(), &'static str> {
        protocol::validate_plugin(plugin)
    }

    pub(crate) fn validate_plugin_manifest(
        manifest: &PluginManifest,
    ) -> Result<(), CodexConnectorError> {
        protocol::validate_plugin_manifest(manifest)
    }

    pub async fn new(
        repository: ControlPlaneRepository,
        coordinator: ControlPlaneCoordinator,
        runtime_config: Arc<RuntimeConfig>,
        upstream_clients: Arc<UpstreamClientRegistry>,
    ) -> Result<Self, CodexConnectorError> {
        Self::initialize(
            repository,
            coordinator,
            runtime_config,
            upstream_clients,
            None,
        )
        .await
    }

    #[cfg(all(test, feature = "sqlite-backend", target_os = "linux"))]
    pub(crate) async fn new_with_endpoints(
        repository: ControlPlaneRepository,
        coordinator: ControlPlaneCoordinator,
        runtime_config: Arc<RuntimeConfig>,
        upstream_clients: Arc<UpstreamClientRegistry>,
        endpoints: CodexEndpoints,
    ) -> Result<Self, CodexConnectorError> {
        Self::initialize(
            repository,
            coordinator,
            runtime_config,
            upstream_clients,
            Some(endpoints),
        )
        .await
    }

    async fn initialize(
        repository: ControlPlaneRepository,
        coordinator: ControlPlaneCoordinator,
        runtime_config: Arc<RuntimeConfig>,
        upstream_clients: Arc<UpstreamClientRegistry>,
        endpoints: Option<CodexEndpoints>,
    ) -> Result<Self, CodexConnectorError> {
        let service = Self {
            repository,
            coordinator,
            runtime_config,
            upstream_clients,
            oauth: HostOauthService::default(),
            endpoints: endpoints.map(Arc::new),
            plugin: None,
            external_plugin_id: None,
            quota_locks: Arc::new(Mutex::new(HashMap::new())),
            reload_lock: Arc::default(),
        };
        service.reload_runtime().await?;
        Ok(service)
    }

    fn pin(&self) -> Result<Self, CodexConnectorError> {
        if self.plugin.is_some() {
            return Ok(self.clone());
        }
        let plugin = self
            .runtime_config
            .snapshot()
            .plugins()
            .get(self.plugin_id());
        let mut bound = self.clone();
        bound.plugin = if self.is_codex() {
            let plugin = plugin.ok_or(CodexConnectorError::PluginUnavailable)?;
            Self::validate_plugin_manifest(plugin.manifest())?;
            if bound.endpoints.is_none() {
                bound.endpoints = Some(Arc::new(CodexEndpoints::from_plugin(&plugin)?));
            }
            Some(plugin)
        } else {
            let plugin = plugin.ok_or(CodexConnectorError::UnknownOauthPlugin)?;
            if !plugin.supports_host_oauth() {
                return Err(CodexConnectorError::UnsupportedOauthPlugin);
            }
            Some(plugin)
        };
        Ok(bound)
    }

    pub fn for_oauth_plugin(&self, plugin_id: &str) -> Result<Self, CodexConnectorError> {
        if !matches!(
            ConnectorKind::parse(plugin_id),
            Some(ConnectorKind::Plugin(_))
        ) {
            return Err(CodexConnectorError::UnsupportedOauthPlugin);
        }
        let mut scoped = self.clone();
        scoped.external_plugin_id = Some(Arc::from(plugin_id));
        scoped.plugin = None;
        Ok(scoped)
    }

    fn plugin_id(&self) -> &str {
        self.external_plugin_id.as_deref().unwrap_or("codex")
    }

    fn is_codex(&self) -> bool {
        self.plugin_id() == "codex"
    }

    fn oauth_endpoints(&self) -> Result<Cow<'_, HostOauthEndpoints>, CodexConnectorError> {
        if self.is_codex() {
            Ok(Cow::Borrowed(&self.endpoints()?.oauth))
        } else {
            Ok(Cow::Owned(HostOauthEndpoints::from_plugin(
                self.require_plugin()?,
            )?))
        }
    }

    fn require_plugin(&self) -> Result<&Plugin, CodexConnectorError> {
        self.plugin
            .as_deref()
            .ok_or(CodexConnectorError::PluginUnavailable)
    }

    fn endpoints(&self) -> Result<&CodexEndpoints, CodexConnectorError> {
        self.endpoints
            .as_deref()
            .ok_or(CodexConnectorError::PluginUnavailable)
    }

    #[must_use]
    pub(crate) fn runtime(&self) -> &HostOauthCredentialRuntime<CodexCredentialContext> {
        self.oauth.runtime()
    }

    pub async fn list_credentials(&self) -> Result<Vec<CodexCredentialView>, CodexConnectorError> {
        Ok(self.repository.oauth_credentials(self.plugin_id()).await?)
    }

    pub async fn credential(
        &self,
        channel_id: Uuid,
    ) -> Result<Option<CodexCredentialView>, CodexConnectorError> {
        Ok(self
            .repository
            .oauth_credential_view(self.plugin_id(), channel_id)
            .await?)
    }

    pub async fn quota_window_history(
        &self,
        channel_id: Uuid,
        limit_per_window: i64,
    ) -> Result<CodexQuotaWindowHistory, CodexConnectorError> {
        Ok(self
            .repository
            .codex_quota_window_history(channel_id, limit_per_window)
            .await?)
    }

    pub async fn self_quota_credentials(
        &self,
        user_id: Uuid,
    ) -> Result<Vec<SelfCodexQuotaCredentialView>, CodexConnectorError> {
        Ok(self
            .repository
            .self_codex_quota_credentials(user_id)
            .await?)
    }

    pub async fn self_quota_window_history(
        &self,
        user_id: Uuid,
        channel_id: Uuid,
        limit_per_window: i64,
    ) -> Result<SelfCodexQuotaWindowHistory, CodexConnectorError> {
        Ok(self
            .repository
            .self_codex_quota_window_history(user_id, channel_id, limit_per_window)
            .await?)
    }

    pub async fn export_credentials(
        &self,
        actor: Uuid,
        input: CodexCredentialExportInput,
    ) -> Result<CodexCredentialExportBundle, CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        let bundle = self
            .repository
            .export_oauth_credentials(self.plugin_id(), input)
            .await?;
        tracing::warn!(
            actor_user_id = %actor,
            credential_count = bundle.credentials.len(),
            proxy_count = bundle.proxies.len(),
            plugin_id = self.plugin_id(),
            "OAuth credentials exported"
        );
        Ok(bundle)
    }

    pub async fn start_oauth(
        &self,
        actor: Uuid,
        input: CodexOauthStartInput,
    ) -> Result<CodexOauthStartResponse, CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        self.pin()?.start_oauth_pinned(actor, input).await
    }

    async fn start_oauth_pinned(
        &self,
        actor: Uuid,
        input: CodexOauthStartInput,
    ) -> Result<CodexOauthStartResponse, CodexConnectorError> {
        let started = self
            .oauth
            .start(self.require_plugin()?, self.oauth_endpoints()?.as_ref())?;
        let flow = self
            .repository
            .create_oauth_flow(
                actor,
                self.plugin_id(),
                input,
                started.state_hash.to_vec(),
                started.code_verifier,
                started.expires_at,
            )
            .await?;
        Ok(CodexOauthStartResponse {
            flow_id: flow.id,
            authorization_url: started.authorization_url,
            expires_at: started.expires_at,
        })
    }

    pub async fn complete_oauth(
        &self,
        actor: Uuid,
        flow_id: Uuid,
        input: CodexOauthCompleteInput,
    ) -> Result<MutationResult, CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        self.pin()?
            .complete_oauth_pinned(actor, flow_id, input, None)
            .await
    }

    pub async fn complete_oauth_credential(
        &self,
        actor: Uuid,
        flow_id: Uuid,
        base_url: String,
        input: CodexOauthCompleteInput,
    ) -> Result<MutationResult, CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        crate::domain::CredentialTarget::parse(&base_url)
            .map_err(|_| RepositoryError::Validation)?;
        self.pin()?
            .complete_oauth_pinned(actor, flow_id, input, Some(base_url))
            .await
    }

    async fn complete_oauth_pinned(
        &self,
        actor: Uuid,
        flow_id: Uuid,
        input: CodexOauthCompleteInput,
        base_url: Option<String>,
    ) -> Result<MutationResult, CodexConnectorError> {
        let flow = self
            .repository
            .oauth_flow(self.plugin_id(), flow_id, actor)
            .await?
            .ok_or(CodexConnectorError::OauthFlowExpired)?;
        let plugin = self.require_plugin()?;
        let code = self.oauth.callback_code(
            plugin,
            &input.callback_url,
            &flow.state_hash,
            flow.expires_at,
        )?;
        let client = self.client_for_proxy(flow.proxy_id)?;
        let tokens = client
            .exchange_code(
                plugin,
                self.oauth_endpoints()?.as_ref(),
                &code,
                &flow.code_verifier,
            )
            .await?;
        let input = CodexCredentialImportInput {
            label: flow.label,
            enabled: true,
            proxy_id: flow.proxy_id,
            quota_threshold_percent: flow.quota_threshold_percent,
            id_token: tokens.id_token,
            access_token: tokens.access_token,
            refresh_token: tokens.refresh_token,
            account_id: None,
            user_id: None,
        };
        let create = if let Some(base_url) = base_url {
            Self::prepare_oauth_credential(base_url, input)?
        } else {
            if input.id_token.is_none() {
                return Err(CodexConnectorError::PluginUnavailable);
            }
            self.prepare_credential(input, &client).await?
        };
        let result = self
            .coordinator
            .create_oauth_credential(actor, self.plugin_id(), create, Some(flow.id))
            .await?;
        self.reload_runtime().await?;
        Ok(result)
    }

    pub async fn import_credential(
        &self,
        actor: Uuid,
        input: CodexCredentialImportInput,
    ) -> Result<MutationResult, CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        self.pin()?.import_credential_pinned(actor, input).await
    }

    pub async fn import_oauth_credential(
        &self,
        actor: Uuid,
        base_url: String,
        input: CodexCredentialImportInput,
    ) -> Result<MutationResult, CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        let create = Self::prepare_oauth_credential(base_url, input)?;
        self.pin()?.create_credential(actor, create).await
    }

    async fn import_credential_pinned(
        &self,
        actor: Uuid,
        input: CodexCredentialImportInput,
    ) -> Result<MutationResult, CodexConnectorError> {
        let client = self.client_for_proxy(input.proxy_id)?;
        let create = self.prepare_credential(input, &client).await?;
        self.create_credential(actor, create).await
    }

    async fn create_credential(
        &self,
        actor: Uuid,
        create: CodexCredentialCreate,
    ) -> Result<MutationResult, CodexConnectorError> {
        let result = self
            .coordinator
            .create_oauth_credential(actor, self.plugin_id(), create, None)
            .await?;
        self.reload_runtime().await?;
        Ok(result)
    }

    pub async fn update_credential(
        &self,
        actor: Uuid,
        channel_id: Uuid,
        input: CodexCredentialUpdateInput,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<MutationResult, CodexConnectorError> {
        let result = self
            .coordinator
            .update_oauth_credential(
                actor,
                self.plugin_id(),
                channel_id,
                input,
                expected_updated_at,
            )
            .await?;
        self.reload_runtime().await?;
        Ok(result)
    }

    pub async fn delete_credential(
        &self,
        actor: Uuid,
        channel_id: Uuid,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<MutationResult, CodexConnectorError> {
        let result = self
            .coordinator
            .delete_oauth_credential(actor, self.plugin_id(), channel_id, expected_updated_at)
            .await?;
        self.reload_runtime().await?;
        Ok(result)
    }

    pub async fn update_credentials_batch(
        &self,
        actor: Uuid,
        input: CodexCredentialBatchInput,
    ) -> Result<CodexCredentialBatchResult, CodexConnectorError> {
        let result = self
            .coordinator
            .update_oauth_credentials_batch(actor, self.plugin_id(), input)
            .await?;
        self.reload_runtime().await?;
        Ok(result)
    }

    pub async fn refresh_credential(
        &self,
        actor: Uuid,
        channel_id: Uuid,
    ) -> Result<(), CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        self.pin()?.refresh_credential_system(channel_id).await
    }

    pub async fn refresh_quota(
        &self,
        actor: Uuid,
        channel_id: Uuid,
    ) -> Result<(), CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        self.pin()?.refresh_quota_pinned(actor, channel_id).await
    }

    async fn refresh_quota_pinned(
        &self,
        _actor: Uuid,
        channel_id: Uuid,
    ) -> Result<(), CodexConnectorError> {
        self.refresh_quota_system(channel_id).await
    }

    /// Fetches the credential's live Codex model catalog for Console discovery.
    ///
    /// Refreshes an expiring access token first so the discovery request does
    /// not fail on a credential that the maintenance worker has not reached.
    pub async fn discover_models(
        &self,
        credential_id: Uuid,
    ) -> Result<Vec<String>, CodexConnectorError> {
        self.pin()?.discover_models_pinned(credential_id).await
    }

    async fn discover_models_pinned(
        &self,
        credential_id: Uuid,
    ) -> Result<Vec<String>, CodexConnectorError> {
        let mut record = self
            .repository
            .codex_credential(credential_id)
            .await?
            .ok_or(CodexConnectorError::CredentialNotFound)?;
        validate_usable_credential(&record)?;
        if refresh_due_at(
            record.access_token_expires_at,
            record.last_refreshed_at,
            Utc::now(),
        ) {
            self.refresh_credential_system(credential_id).await?;
            record = self
                .repository
                .codex_credential(credential_id)
                .await?
                .ok_or(CodexConnectorError::CredentialNotFound)?;
        }
        let client = self.client_for_proxy(record.proxy_id)?;
        fetch_models(
            self.require_plugin()?,
            client.client(),
            self.endpoints()?,
            &record.access_token,
            record.account_id.as_deref(),
            record.is_fedramp,
            client.policy().timeouts().response_header(),
            client.policy().timeouts().stream_idle(),
        )
        .await
    }

    pub async fn reset_quota(
        &self,
        actor: Uuid,
        channel_id: Uuid,
    ) -> Result<CodexQuotaResetResponse, CodexConnectorError> {
        self.coordinator.verify_active_admin(actor).await?;
        self.pin()?.reset_quota_pinned(actor, channel_id).await
    }

    async fn reset_quota_pinned(
        &self,
        actor: Uuid,
        channel_id: Uuid,
    ) -> Result<CodexQuotaResetResponse, CodexConnectorError> {
        let quota_lock = self.quota_lock(channel_id).await;
        let _guard = quota_lock.lock().await;
        let (record, mut reset_operation) = self
            .repository
            .lock_codex_quota_reset(channel_id)
            .await?
            .ok_or(CodexConnectorError::CredentialNotFound)?;
        validate_usable_credential(&record)?;
        let client = self.client_for_proxy(record.proxy_id)?;
        let requested_at = Utc::now();
        let redeem_request_id = Uuid::new_v4();
        let request = prepare_quota_reset_request(
            self.require_plugin()?,
            client.client(),
            self.endpoints()?,
            &record.access_token,
            record.account_id.as_deref(),
            record.is_fedramp,
            &redeem_request_id.to_string(),
        )?;
        reset_operation.prepare_dispatch().await?;
        let reset = consume_quota_reset_credit(
            self.require_plugin()?,
            client.client(),
            request,
            client.policy().timeouts().response_header(),
            client.policy().timeouts().stream_idle(),
        )
        .await?;
        let correlation_id = reset_operation
            .complete(
                actor,
                redeem_request_id,
                requested_at,
                reset.outcome,
                reset.windows_reset,
            )
            .await?;
        let quota_refreshed = match self.refresh_quota_locked(record).await {
            Ok(()) => true,
            Err(error) => {
                tracing::warn!(
                    %channel_id,
                    %correlation_id,
                    code = error.code(),
                    "Codex quota reset completed but the follow-up quota refresh failed"
                );
                false
            }
        };
        Ok(CodexQuotaResetResponse {
            outcome: reset.outcome,
            windows_reset: reset.windows_reset,
            quota_refreshed,
            correlation_id,
        })
    }

    pub async fn run_maintenance(&self) -> Result<(), CodexConnectorError> {
        let mut pending = Vec::new();
        let now = Utc::now();
        self.load_runtime(|record| pending.extend(OauthMaintenance::due(record, now)))
            .await?;
        let service = self.clone();
        stream::iter(pending)
            .for_each_concurrent(MAINTENANCE_CONCURRENCY, move |work| {
                let service = service.clone();
                async move {
                    let bound = if work.plugin_id == "codex" {
                        service.pin()
                    } else {
                        service
                            .for_oauth_plugin(&work.plugin_id)
                            .and_then(|scoped| scoped.pin())
                    };
                    if let Ok(bound) = bound {
                        bound.maintain_credential(work).await;
                    }
                }
            })
            .await;
        let _ = self.repository.cleanup_codex_oauth_flows().await?;
        Ok(())
    }

    async fn maintain_credential(&self, work: OauthMaintenance) {
        if let Some(generation) = work.refresh_generation
            && let Err(error) = self
                .refresh_credential_if_generation(work.credential_id, generation)
                .await
        {
            tracing::warn!(
                channel_id = %work.credential_id,
                code = error.code(),
                plugin_id = self.plugin_id(),
                "OAuth credential refresh failed"
            );
        }
        if work.refresh_quota
            && let Err(error) = self.refresh_quota_system(work.credential_id).await
        {
            tracing::warn!(
                channel_id = %work.credential_id,
                code = error.code(),
                "Codex quota refresh failed"
            );
        }
    }

    pub async fn report_unauthorized(&self, channel_id: Uuid, observed_generation: i64) {
        self.report_oauth_unauthorized("codex", channel_id, observed_generation)
            .await;
    }

    pub(super) async fn report_oauth_unauthorized(
        &self,
        plugin_id: &str,
        channel_id: Uuid,
        observed_generation: i64,
    ) {
        let bound = if plugin_id == "codex" {
            self.pin()
        } else {
            self.for_oauth_plugin(plugin_id)
                .and_then(|scoped| scoped.pin())
        };
        let Ok(service) = bound else {
            return;
        };
        if let Err(error) = service
            .refresh_credential_if_generation(channel_id, observed_generation)
            .await
        {
            tracing::warn!(
                channel_id = %channel_id,
                code = error.code(),
                plugin_id,
                "unable to recover OAuth credential after an upstream 401"
            );
        }
    }

    fn prepare_oauth_credential(
        base_url: String,
        input: CodexCredentialImportInput,
    ) -> Result<CodexCredentialCreate, CodexConnectorError> {
        let access_token = input.access_token.trim();
        let refresh_token = input.refresh_token.trim();
        validate_access_token(access_token)?;
        if refresh_token.is_empty() {
            return Err(CodexConnectorError::InvalidCredential);
        }
        Ok(CodexCredentialCreate {
            label: input.label,
            enabled: input.enabled,
            proxy_id: input.proxy_id,
            quota_threshold_percent: input.quota_threshold_percent,
            base_url,
            email: None,
            account_id: resolve_account_id(None, input.account_id)?,
            user_id: resolve_user_id(None, input.user_id)?,
            plan_type: None,
            is_fedramp: false,
            id_token: input.id_token.unwrap_or_default(),
            access_token: access_token.to_owned(),
            refresh_token: refresh_token.to_owned(),
            access_token_expires_at: None,
            available_models: Vec::new(),
            quota: None,
        })
    }

    async fn prepare_credential(
        &self,
        input: CodexCredentialImportInput,
        client: &HostOauthClient,
    ) -> Result<CodexCredentialCreate, CodexConnectorError> {
        let CodexCredentialImportInput {
            label,
            enabled,
            proxy_id,
            quota_threshold_percent,
            id_token,
            access_token,
            refresh_token,
            account_id: supplied_account_id,
            user_id: supplied_user_id,
        } = input;
        let id_token = id_token
            .map(|value| value.trim().to_owned())
            .filter(|value| !value.is_empty());
        let access_token = access_token.trim().to_owned();
        let refresh_token = refresh_token.trim().to_owned();
        if access_token.is_empty() || refresh_token.is_empty() {
            return Err(CodexConnectorError::InvalidCredential);
        }
        let identity = parse_identity(
            self.require_plugin()?,
            id_token.as_deref().unwrap_or(&access_token),
        )?;
        let account_id = resolve_account_id(identity.account_id, supplied_account_id)?;
        let user_id = resolve_user_id(identity.user_id, supplied_user_id)?;
        if account_id.is_none() && user_id.is_none() {
            return Err(CodexConnectorError::InvalidCredential);
        }
        let access_token_expires_at = parse_jwt_expiration(self.require_plugin()?, &access_token)?;
        let models = fetch_models(
            self.require_plugin()?,
            client.client(),
            self.endpoints()?,
            &access_token,
            account_id.as_deref(),
            identity.is_fedramp,
            client.policy().timeouts().response_header(),
            client.policy().timeouts().stream_idle(),
        )
        .await?;
        let quota = match fetch_quota(
            self.require_plugin()?,
            client.client(),
            self.endpoints()?,
            &access_token,
            account_id.as_deref(),
            identity.is_fedramp,
            client.policy().timeouts().response_header(),
            client.policy().timeouts().stream_idle(),
        )
        .await
        {
            Ok(quota) => Some(quota),
            Err(error) => {
                tracing::warn!(
                    code = error.code(),
                    "Codex credential validated but initial quota fetch failed"
                );
                None
            }
        };
        Ok(CodexCredentialCreate {
            label,
            enabled,
            proxy_id,
            quota_threshold_percent,
            base_url: self.endpoints()?.responses_base_url.to_string(),
            email: identity.email,
            account_id,
            user_id,
            plan_type: identity.plan_type,
            is_fedramp: identity.is_fedramp,
            id_token: id_token.unwrap_or_else(|| access_token.clone()),
            access_token,
            refresh_token,
            access_token_expires_at,
            available_models: models,
            quota,
        })
    }

    async fn refresh_credential_system(&self, channel_id: Uuid) -> Result<(), CodexConnectorError> {
        self.oauth
            .refresh_once(channel_id, None, async || {
                self.refresh_credential_locked(channel_id, None).await
            })
            .await
    }

    async fn refresh_credential_if_generation(
        &self,
        channel_id: Uuid,
        observed_generation: i64,
    ) -> Result<(), CodexConnectorError> {
        self.oauth
            .refresh_once(channel_id, Some(observed_generation), async || {
                self.refresh_credential_locked(channel_id, Some(observed_generation))
                    .await
            })
            .await
    }

    async fn refresh_credential_locked(
        &self,
        channel_id: Uuid,
        observed_generation: Option<i64>,
    ) -> Result<(), CodexConnectorError> {
        let (record, mut refresh) = self
            .repository
            .lock_oauth_refresh(self.plugin_id(), channel_id)
            .await?
            .ok_or(CodexConnectorError::CredentialNotFound)?;
        if observed_generation.is_some_and(|generation| generation != record.refresh_generation) {
            refresh.unchanged().await?;
            return Ok(());
        }
        if !record.enabled || record.runtime_status == "disabled" {
            return Err(CodexConnectorError::CredentialDisabled);
        }
        if record.reauth_required && observed_generation.is_some() {
            return Err(CodexConnectorError::CredentialReauthenticationRequired);
        }
        let client = self.client_for_proxy(record.proxy_id)?;
        let plugin = self.require_plugin()?;
        let plan =
            self.oauth_endpoints()?
                .prepare_refresh(plugin, &client, &record.refresh_token)?;
        refresh.prepare_dispatch().await?;
        let refreshed = match client.refresh_tokens(plugin, plan).await {
            Ok(refreshed) => refreshed,
            Err(HostOauthError::RetryableRefreshRejection(error)) => {
                let error = CodexConnectorError::from(*error);
                refresh
                    .reject(
                        error.permanent_refresh_failure(),
                        error.code(),
                        error.safe_summary(),
                    )
                    .await?;
                self.reload_runtime().await?;
                return Err(error);
            }
            Err(error) => {
                let error = CodexConnectorError::from(error);
                self.commit_refresh_failure(refresh, error.permanent_refresh_failure(), &error)
                    .await?;
                return Err(error);
            }
        };

        let identity = match refreshed
            .id_token
            .as_deref()
            .filter(|_| self.is_codex())
            .map(|token| parse_identity(plugin, token))
            .transpose()
        {
            Ok(identity) => identity,
            Err(error) => {
                self.commit_refresh_failure(refresh, true, &error).await?;
                return Err(error);
            }
        };
        if identity
            .as_ref()
            .and_then(|identity| identity.account_id.as_deref())
            .zip(record.account_id.as_deref())
            .is_some_and(|(account_id, current_account_id)| account_id != current_account_id)
            || identity
                .as_ref()
                .and_then(|identity| identity.user_id.as_deref())
                .zip(record.user_id.as_deref())
                .is_some_and(|(user_id, current_user_id)| user_id != current_user_id)
        {
            let error = CodexConnectorError::AccountChanged;
            self.commit_refresh_failure(refresh, true, &error).await?;
            return Err(error);
        }
        let access_token_expires_at = match refreshed.access_token.as_deref() {
            Some(access_token) if self.is_codex() => {
                match parse_jwt_expiration(plugin, access_token) {
                    Ok(expires_at) => expires_at,
                    Err(error) => {
                        self.commit_refresh_failure(refresh, true, &error).await?;
                        return Err(error);
                    }
                }
            }
            Some(access_token) => {
                if let Err(error) = validate_access_token(access_token) {
                    self.commit_refresh_failure(refresh, true, &error).await?;
                    return Err(error);
                }
                None
            }
            None => record.access_token_expires_at,
        };
        refresh
            .complete(CodexTokenRefreshUpdate {
                expected_generation: record.refresh_generation,
                id_token: refreshed.id_token,
                access_token: refreshed.access_token,
                refresh_token: refreshed.refresh_token,
                email: identity
                    .as_ref()
                    .and_then(|identity| identity.email.clone()),
                account_id: identity
                    .as_ref()
                    .and_then(|identity| identity.account_id.clone()),
                user_id: identity
                    .as_ref()
                    .and_then(|identity| identity.user_id.clone()),
                plan_type: identity
                    .as_ref()
                    .and_then(|identity| identity.plan_type.clone()),
                is_fedramp: identity.as_ref().map(|identity| identity.is_fedramp),
                access_token_expires_at,
                refreshed_at: Utc::now(),
            })
            .await?;
        tracing::info!(%channel_id, plugin_id = self.plugin_id(), "OAuth credential refreshed");
        self.reload_runtime().await?;
        Ok(())
    }

    async fn quota_lock(&self, channel_id: Uuid) -> Arc<Mutex<()>> {
        let mut locks = self.quota_locks.lock().await;
        Arc::clone(
            locks
                .entry(channel_id)
                .or_insert_with(|| Arc::new(Mutex::new(()))),
        )
    }

    async fn commit_refresh_failure(
        &self,
        refresh: crate::persistence::CodexRefresh<'_>,
        permanent: bool,
        error: &CodexConnectorError,
    ) -> Result<(), CodexConnectorError> {
        refresh
            .fail(permanent, error.code(), error.safe_summary())
            .await?;
        self.reload_runtime().await
    }

    async fn refresh_quota_system(&self, channel_id: Uuid) -> Result<(), CodexConnectorError> {
        let quota_lock = self.quota_lock(channel_id).await;
        let _guard = quota_lock.lock().await;
        let record = self
            .repository
            .codex_credential(channel_id)
            .await?
            .ok_or(CodexConnectorError::CredentialNotFound)?;
        self.refresh_quota_locked(record).await
    }

    async fn refresh_quota_locked(
        &self,
        mut record: CodexCredentialRecord,
    ) -> Result<(), CodexConnectorError> {
        validate_usable_credential(&record)?;
        let channel_id = record.channel_id;
        let mut refreshed_after_unauthorized = false;
        loop {
            let client = self.client_for_proxy(record.proxy_id)?;
            match fetch_quota(
                self.require_plugin()?,
                client.client(),
                self.endpoints()?,
                &record.access_token,
                record.account_id.as_deref(),
                record.is_fedramp,
                client.policy().timeouts().response_header(),
                client.policy().timeouts().stream_idle(),
            )
            .await
            {
                Ok(quota) => {
                    self.repository
                        .persist_codex_quota(channel_id, quota)
                        .await?;
                    self.reload_runtime().await?;
                    return Ok(());
                }
                Err(CodexConnectorError::CodexBackendStatus(401))
                    if !refreshed_after_unauthorized =>
                {
                    self.refresh_credential_if_generation(channel_id, record.refresh_generation)
                        .await?;
                    record = self
                        .repository
                        .codex_credential(channel_id)
                        .await?
                        .ok_or(CodexConnectorError::CredentialNotFound)?;
                    refreshed_after_unauthorized = true;
                }
                Err(error) => {
                    self.repository
                        .mark_codex_credential_error(
                            channel_id,
                            false,
                            error.code(),
                            error.safe_summary(),
                        )
                        .await?;
                    self.reload_runtime().await?;
                    return Err(error);
                }
            }
        }
    }

    fn client_for_proxy(
        &self,
        proxy_id: Option<Uuid>,
    ) -> Result<HostOauthClient, CodexConnectorError> {
        let snapshot = self.runtime_config.snapshot();
        let proxy = proxy_id
            .map(|id| snapshot.proxy(id).ok_or(CodexConnectorError::InvalidProxy))
            .transpose()?;
        let api_format = ApiFormat::OpenAiResponses;
        let noop = TransformPlan::noop(api_format);
        let policy = CompiledChannelUpstreamPolicy::new_with_default_connect_timeout(
            proxy,
            None,
            noop.clone(),
            noop,
            ChannelTimeoutPolicy::default(),
            snapshot.system_settings().upstream_timeouts().connect(),
        );
        let resolved = ResolvedUpstreamPolicy::try_resolve(
            &snapshot.system_settings().upstream_timeouts(),
            &policy,
        )
        .map_err(|_| CodexConnectorError::InvalidProxy)?;
        Ok(HostOauthClient::new(
            &self.upstream_clients,
            &policy,
            resolved,
        )?)
    }

    async fn reload_runtime(&self) -> Result<(), CodexConnectorError> {
        self.load_runtime(|_| {}).await
    }

    async fn load_runtime(
        &self,
        observe: impl FnMut(&OauthCredentialRuntimeRecord),
    ) -> Result<(), CodexConnectorError> {
        let _guard = self.reload_lock.lock().await;
        let records = self.repository.load_oauth_credentials().await?;
        self.replace_runtime(records, observe);
        Ok(())
    }

    fn replace_runtime(
        &self,
        records: Vec<OauthCredentialRuntimeRecord>,
        observe: impl FnMut(&OauthCredentialRuntimeRecord),
    ) {
        self.runtime().replace(
            records
                .into_iter()
                .inspect(observe)
                .filter_map(compile_credential),
        );
    }
}

fn validate_access_token(token: &str) -> Result<(), CodexConnectorError> {
    if token.is_empty() || token.bytes().any(|byte| !byte.is_ascii_graphic()) {
        return Err(CodexConnectorError::InvalidCredential);
    }
    Ok(())
}

fn credential_headers_match(
    headers: &axum::http::HeaderMap,
    access_token: Option<&str>,
    account_id: Option<&str>,
    is_fedramp: bool,
) -> bool {
    let mut authorization = headers.get_all(axum::http::header::AUTHORIZATION).iter();
    let actual_token = authorization
        .next()
        .map(|value| value.as_bytes().strip_prefix(b"Bearer "));
    let authorization_matches = match (access_token, actual_token) {
        (Some(expected), Some(Some(actual))) => actual == expected.as_bytes(),
        (None, None) => true,
        _ => false,
    };
    let single_value_matches = |name: &'static str, expected: Option<&[u8]>| {
        let mut values = headers.get_all(name).iter();
        values.next().map(|value| value.as_bytes()) == expected && values.next().is_none()
    };
    authorization_matches
        && authorization.next().is_none()
        && single_value_matches("chatgpt-account-id", account_id.map(str::as_bytes))
        && single_value_matches("x-openai-fedramp", is_fedramp.then_some(b"true".as_slice()))
}

fn resolve_account_id(
    token_account_id: Option<String>,
    supplied_account_id: Option<String>,
) -> Result<Option<String>, CodexConnectorError> {
    let token_account_id = token_account_id
        .map(|value| value.trim().to_owned())
        .filter(|value| !value.is_empty());
    let supplied_account_id = supplied_account_id
        .map(|value| value.trim().to_owned())
        .filter(|value| !value.is_empty());
    match (token_account_id, supplied_account_id) {
        (Some(token), Some(supplied)) if token != supplied => {
            Err(CodexConnectorError::AccountChanged)
        }
        (Some(token), _) => Ok(Some(token)),
        (None, supplied) => Ok(supplied),
    }
}

fn resolve_user_id(
    token_user_id: Option<String>,
    supplied_user_id: Option<String>,
) -> Result<Option<String>, CodexConnectorError> {
    let token_user_id = token_user_id
        .map(|value| value.trim().to_owned())
        .filter(|value| !value.is_empty());
    let supplied_user_id = supplied_user_id
        .map(|value| value.trim().to_owned())
        .filter(|value| !value.is_empty());
    match (token_user_id, supplied_user_id) {
        (Some(token), Some(supplied)) if token != supplied => {
            Err(CodexConnectorError::AccountChanged)
        }
        (Some(token), _) => Ok(Some(token)),
        (None, supplied) => Ok(supplied),
    }
}

fn refresh_due_at(
    expires_at: Option<DateTime<Utc>>,
    last_refreshed_at: DateTime<Utc>,
    now: DateTime<Utc>,
) -> bool {
    match expires_at {
        Some(expires_at) => expires_at <= now + ACCESS_TOKEN_REFRESH_WINDOW,
        None => last_refreshed_at <= now - REFRESH_FALLBACK_AGE,
    }
}

fn quota_due_at(quota_checked_at: Option<DateTime<Utc>>, now: DateTime<Utc>) -> bool {
    quota_checked_at.is_none_or(|checked_at| checked_at <= now - QUOTA_REFRESH_INTERVAL)
}

fn validate_usable_credential(record: &CodexCredentialRecord) -> Result<(), CodexConnectorError> {
    if !record.enabled || record.runtime_status == "disabled" {
        return Err(CodexConnectorError::CredentialDisabled);
    }
    if record.reauth_required {
        return Err(CodexConnectorError::CredentialReauthenticationRequired);
    }
    Ok(())
}

#[derive(Clone, Debug, Error)]
pub enum CodexConnectorError {
    #[error("Codex connector plugin is unavailable")]
    PluginUnavailable,
    #[error("connector plugin does not support host-managed OAuth")]
    UnsupportedOauthPlugin,
    #[error("connector plugin was not found in the active snapshot")]
    UnknownOauthPlugin,
    #[error("Codex persistence operation failed")]
    Repository(#[source] Arc<RepositoryError>),
    #[error("Codex control-plane operation failed")]
    ControlPlane(#[source] Arc<ControlPlaneError>),
    #[error("Codex upstream client is unavailable")]
    UpstreamClient(#[from] UpstreamClientError),
    #[error("invalid Codex endpoint configuration")]
    InvalidEndpoint,
    #[error("invalid Codex proxy configuration")]
    InvalidProxy,
    #[error("invalid OAuth callback URL")]
    InvalidCallback,
    #[error("OAuth authorization was denied")]
    OauthDenied,
    #[error("OAuth flow expired or was already completed")]
    OauthFlowExpired,
    #[error("OAuth callback state did not match")]
    OauthStateMismatch,
    #[error("Codex credential is invalid")]
    InvalidCredential,
    #[error("Codex workspace or member changed while refreshing the credential")]
    AccountChanged,
    #[error("invalid JWT")]
    InvalidJwt,
    #[error("invalid OAuth token response")]
    InvalidTokenResponse,
    #[error("OAuth token endpoint returned HTTP {0}")]
    TokenEndpointStatus(u16),
    #[error("refresh token is no longer valid")]
    RefreshTokenInvalid,
    #[error("Codex backend returned HTTP {0}")]
    CodexBackendStatus(u16),
    #[error("Codex models response is invalid")]
    InvalidModelsResponse,
    #[error("Codex account returned no supported models")]
    NoModels,
    #[error("Codex quota response is invalid")]
    InvalidQuotaResponse,
    #[error("Codex upstream request timed out")]
    UpstreamTimeout,
    #[error("Codex upstream request failed")]
    UpstreamUnavailable,
    #[error("Codex upstream response is too large")]
    UpstreamResponseTooLarge,
    #[error("Codex credential was not found")]
    CredentialNotFound,
    #[error("Codex credential is disabled")]
    CredentialDisabled,
    #[error("Codex credential requires reauthentication")]
    CredentialReauthenticationRequired,
}

impl From<RepositoryError> for CodexConnectorError {
    fn from(error: RepositoryError) -> Self {
        Self::Repository(Arc::new(error))
    }
}

impl From<ControlPlaneError> for CodexConnectorError {
    fn from(error: ControlPlaneError) -> Self {
        Self::ControlPlane(Arc::new(error))
    }
}

impl CodexConnectorError {
    #[must_use]
    pub const fn code(&self) -> &'static str {
        match self {
            Self::PluginUnavailable => "connector_plugin_unavailable",
            Self::UnsupportedOauthPlugin => "connector_oauth_unsupported",
            Self::UnknownOauthPlugin => "connector_plugin_not_found",
            Self::Repository(_) | Self::ControlPlane(_) => "codex_persistence_failed",
            Self::UpstreamClient(_) | Self::InvalidProxy => "codex_network_policy_invalid",
            Self::InvalidEndpoint => "codex_endpoint_invalid",
            Self::InvalidCallback => "codex_oauth_callback_invalid",
            Self::OauthDenied => "codex_oauth_denied",
            Self::OauthFlowExpired => "codex_oauth_flow_expired",
            Self::OauthStateMismatch => "codex_oauth_state_mismatch",
            Self::InvalidCredential | Self::InvalidJwt | Self::InvalidTokenResponse => {
                "codex_credential_invalid"
            }
            Self::AccountChanged => "codex_account_changed",
            Self::TokenEndpointStatus(_) => "codex_token_exchange_failed",
            Self::RefreshTokenInvalid => "codex_refresh_token_invalid",
            Self::CodexBackendStatus(_) => "codex_backend_http_error",
            Self::InvalidModelsResponse | Self::NoModels => "codex_models_invalid",
            Self::InvalidQuotaResponse => "codex_quota_invalid",
            Self::UpstreamTimeout => "codex_upstream_timeout",
            Self::UpstreamUnavailable => "codex_upstream_unavailable",
            Self::UpstreamResponseTooLarge => "codex_upstream_response_too_large",
            Self::CredentialNotFound => "codex_credential_not_found",
            Self::CredentialDisabled => "codex_credential_disabled",
            Self::CredentialReauthenticationRequired => {
                "codex_credential_reauthentication_required"
            }
        }
    }

    #[must_use]
    pub const fn safe_summary(&self) -> &'static str {
        match self {
            Self::RefreshTokenInvalid => "The Codex refresh token requires a new login.",
            Self::UpstreamTimeout => "The Codex upstream request timed out.",
            Self::UpstreamUnavailable => "The Codex upstream request failed.",
            Self::CodexBackendStatus(_) => "The Codex backend returned an error.",
            Self::InvalidQuotaResponse => "The Codex quota response was invalid.",
            Self::InvalidModelsResponse | Self::NoModels => {
                "The Codex model catalog response was invalid."
            }
            Self::CredentialReauthenticationRequired => {
                "The Codex credential requires a new authorization."
            }
            _ => "The Codex credential operation failed.",
        }
    }

    #[must_use]
    pub const fn permanent_refresh_failure(&self) -> bool {
        matches!(self, Self::RefreshTokenInvalid)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn account_id_is_optional_but_conflicting_overrides_are_rejected() {
        assert_eq!(resolve_account_id(None, None).unwrap(), None);
        assert_eq!(
            resolve_account_id(None, Some("manual-account".into())).unwrap(),
            Some("manual-account".into())
        );
        assert!(matches!(
            resolve_account_id(
                Some("token-account".into()),
                Some("different-account".into())
            ),
            Err(CodexConnectorError::AccountChanged)
        ));
    }

    #[test]
    fn quota_refresh_becomes_due_every_fifteen_minutes() {
        let now = DateTime::parse_from_rfc3339("2026-08-08T12:00:00Z")
            .unwrap()
            .with_timezone(&Utc);
        assert!(quota_due_at(None, now));
        assert!(!quota_due_at(
            Some(now - chrono::Duration::minutes(14)),
            now
        ));
        assert!(quota_due_at(Some(now - chrono::Duration::minutes(15)), now));
    }
}
