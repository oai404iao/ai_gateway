//! Serialized control-plane publication for reloads and management writes.

mod plugins;
pub use plugins::{ManagedPluginSettingsView, ManagedPluginView, plugin_etag};

use std::sync::Arc;

use thiserror::Error;
use tokio::sync::Mutex;
use uuid::Uuid;

use crate::{
    domain::AutomaticDisableTrigger,
    persistence::{
        ApiHostsView, ApiKeyListFilter, ChannelBatchUpdateInput, CodexCredentialBatchInput,
        CodexCredentialCreate, CodexCredentialUpdateInput, ConsoleApiKey, ConsoleAuditLog,
        ControlPlaneApiKey, ControlPlaneApiKeyPolicy, ControlPlaneConfigTemplate,
        ControlPlaneConfigTemplateDetail, ControlPlaneModel, ControlPlaneMutation,
        ControlPlaneProxy, ControlPlaneRepository, ControlPlaneUser, ControlPlaneUserGroup,
        ModelSourceVersions, MutationResult, PageOptions, PageResult, PreparedControlPlaneChange,
        RepositoryError, SelfApiKeyCreate, SelfApiKeyOptions, SelfApiKeyUpdate, SyncedModelInput,
        SystemSettingsView, UserBatchUpdateInput, UserListFilter,
    },
    routing::{
        PassiveHealthPolicy, RoutingRuntime, SessionAffinityCacheClearResult,
        SessionAffinityCacheSnapshot,
    },
    runtime_config::{ConfigError, RuntimeConfig},
    upstream::{UpstreamClientError, UpstreamClientRegistry, validate_snapshot_upstream_policies},
};

/// The single process gate prevents a periodic read from publishing an older
/// snapshot over a just-committed management mutation.
#[derive(Clone)]
pub struct ControlPlaneCoordinator {
    repository: ControlPlaneRepository,
    runtime: Arc<RuntimeConfig>,
    routing: RoutingRuntime,
    serial: Arc<Mutex<()>>,
    upstream_client_cleanup: Option<UpstreamClientCleanup>,
}

#[derive(Clone)]
struct UpstreamClientCleanup {
    registry: Arc<UpstreamClientRegistry>,
}

#[derive(serde::Serialize)]
pub struct ConnectorPluginView {
    pub id: String,
    pub version: String,
    pub abi_version: u32,
    pub built_in: bool,
    pub operations: Vec<String>,
}

fn built_in_connector() -> ConnectorPluginView {
    ConnectorPluginView {
        id: "general".into(),
        version: env!("CARGO_PKG_VERSION").into(),
        abi_version: ai_gateway_connector_sdk::ABI_VERSION,
        built_in: true,
        operations: [
            "chat_completion",
            "responses",
            "responses-ws",
            "web_search",
            "images_edit",
            "images_generation",
        ]
        .into_iter()
        .map(str::to_owned)
        .collect(),
    }
}

impl ControlPlaneCoordinator {
    #[must_use]
    pub fn runtime_snapshot(&self) -> Arc<crate::domain::CompiledRuntimeConfig> {
        self.runtime.snapshot()
    }

    pub fn connector_plugins(&self) -> Vec<ConnectorPluginView> {
        let plugins = self.runtime.plugins();
        let mut connectors = vec![built_in_connector()];
        connectors.extend(
            plugins
                .manifests()
                .into_iter()
                .map(|manifest| ConnectorPluginView {
                    id: manifest.id.clone(),
                    version: manifest.version.clone(),
                    abi_version: ai_gateway_connector_sdk::ABI_VERSION,
                    built_in: false,
                    operations: manifest.operations.clone(),
                }),
        );
        connectors
    }

    pub async fn routing_profiles(
        &self,
    ) -> Result<
        Vec<crate::persistence::upstream_topology::profiles::RoutingProfileView>,
        ControlPlaneError,
    > {
        Ok(self.repository.routing_profiles().await?)
    }

    pub async fn topology(
        &self,
    ) -> Result<crate::persistence::UpstreamTopologyRecords, ControlPlaneError> {
        Ok(self.repository.topology().await?)
    }

    pub async fn upstream_credentials(
        &self,
    ) -> Result<Vec<crate::persistence::UpstreamCredentialView>, ControlPlaneError> {
        Ok(self.repository.upstream_credentials().await?)
    }

    pub async fn upstream_credential_detail(
        &self,
        id: Uuid,
    ) -> Result<Option<crate::persistence::UpstreamCredentialDetail>, ControlPlaneError> {
        Ok(self.repository.upstream_credential_detail(id).await?)
    }

    #[must_use]
    pub fn new(
        repository: ControlPlaneRepository,
        runtime: Arc<RuntimeConfig>,
        routing: RoutingRuntime,
    ) -> Self {
        Self {
            repository,
            runtime,
            routing,
            serial: Arc::new(Mutex::new(())),
            upstream_client_cleanup: None,
        }
    }
    /// Creates a coordinator which reconciles the process-shared upstream
    /// client registry before each snapshot publication.
    pub fn new_with_upstream_registry(
        repository: ControlPlaneRepository,
        runtime: Arc<RuntimeConfig>,
        routing: RoutingRuntime,
        upstream_clients: Arc<UpstreamClientRegistry>,
    ) -> Result<Self, UpstreamClientError> {
        Self::new(repository, runtime, routing).with_upstream_registry(upstream_clients)
    }
    /// Adds a shared upstream client registry and establishes its initial
    /// active-key set from the current runtime snapshot.
    pub fn with_upstream_registry(
        mut self,
        upstream_clients: Arc<UpstreamClientRegistry>,
    ) -> Result<Self, UpstreamClientError> {
        upstream_clients.reconcile(&self.runtime.snapshot())?;
        self.upstream_client_cleanup = Some(UpstreamClientCleanup {
            registry: upstream_clients,
        });
        Ok(self)
    }
    #[must_use]
    pub fn with_routing(&self, routing: RoutingRuntime) -> Self {
        Self {
            repository: self.repository.clone(),
            runtime: Arc::clone(&self.runtime),
            routing,
            serial: Arc::clone(&self.serial),
            upstream_client_cleanup: self.upstream_client_cleanup.clone(),
        }
    }

    pub async fn reload(&self) -> Result<(), ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let next = Arc::new(
            self.runtime
                .compile(self.repository.load_runtime().await?)?,
        );
        self.validate_candidate(&next)?;
        self.publish(next);
        Ok(())
    }

    pub async fn manual_reload(&self, actor: Uuid) -> Result<Uuid, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self.repository.prepare_manual_reload(actor).await?;
        let (_, correlation_id) = self.commit_change(change).await?;
        Ok(correlation_id)
    }

    pub async fn admin_users(
        &self,
        filter: UserListFilter,
    ) -> Result<PageResult<ControlPlaneUser>, ControlPlaneError> {
        Ok(self.repository.admin_users(filter).await?)
    }

    pub async fn admin_user(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneUser>, ControlPlaneError> {
        Ok(self.repository.admin_user(id).await?)
    }

    pub async fn admin_user_groups(&self) -> Result<Vec<ControlPlaneUserGroup>, ControlPlaneError> {
        Ok(self.repository.admin_user_groups().await?)
    }

    pub async fn admin_user_group(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneUserGroup>, ControlPlaneError> {
        Ok(self.repository.admin_user_group(id).await?)
    }

    pub async fn admin_models(&self) -> Result<Vec<ControlPlaneModel>, ControlPlaneError> {
        Ok(self.repository.admin_models().await?)
    }

    pub async fn admin_model(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneModel>, ControlPlaneError> {
        Ok(self.repository.admin_model(id).await?)
    }

    pub async fn admin_api_keys(
        &self,
        user_id: Option<Uuid>,
        filter: ApiKeyListFilter,
    ) -> Result<PageResult<ControlPlaneApiKey>, ControlPlaneError> {
        Ok(self.repository.admin_api_keys(user_id, filter).await?)
    }

    pub async fn admin_api_key(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneApiKey>, ControlPlaneError> {
        Ok(self.repository.admin_api_key(id).await?)
    }

    pub async fn admin_api_key_policies(
        &self,
    ) -> Result<Vec<ControlPlaneApiKeyPolicy>, ControlPlaneError> {
        Ok(self.repository.admin_api_key_policies().await?)
    }

    pub async fn admin_api_key_policy(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneApiKeyPolicy>, ControlPlaneError> {
        Ok(self.repository.admin_api_key_policy(id).await?)
    }

    pub async fn admin_proxies(&self) -> Result<Vec<ControlPlaneProxy>, ControlPlaneError> {
        Ok(self.repository.admin_proxies().await?)
    }

    pub async fn admin_proxy(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneProxy>, ControlPlaneError> {
        Ok(self.repository.admin_proxy(id).await?)
    }

    pub async fn admin_config_templates(
        &self,
    ) -> Result<Vec<ControlPlaneConfigTemplate>, ControlPlaneError> {
        Ok(self.repository.admin_config_templates().await?)
    }

    pub async fn config_template_detail(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneConfigTemplateDetail>, ControlPlaneError> {
        Ok(self
            .repository
            .control_plane_config_template_detail(id)
            .await?)
    }

    pub async fn system_settings(&self) -> Result<SystemSettingsView, ControlPlaneError> {
        Ok(self.repository.system_settings().await?)
    }

    #[must_use]
    pub fn session_affinity_cache(&self) -> SessionAffinityCacheSnapshot {
        self.routing.session_affinity_cache_snapshot()
    }

    #[must_use]
    pub fn clear_session_affinity_cache(
        &self,
        rule_name: Option<&str>,
    ) -> Option<SessionAffinityCacheClearResult> {
        self.routing.clear_session_affinity_cache(rule_name)
    }

    pub async fn api_hosts(&self) -> Result<ApiHostsView, ControlPlaneError> {
        Ok(ApiHostsView {
            api_hosts: self.repository.system_settings().await?.settings.api_hosts,
        })
    }

    pub async fn mutate(
        &self,
        actor: Uuid,
        mutation: ControlPlaneMutation,
    ) -> Result<MutationResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self.repository.prepare_mutation(actor, mutation).await?;
        let result = self.commit_mutation(change).await?;
        let correlation_id = result
            .correlation_id
            .expect("committed mutation has audit id");
        tracing::info!(%correlation_id, object_type = result.object_type, action = result.action, "management mutation committed");
        Ok(result)
    }

    pub async fn update_channels_batch(
        &self,
        actor: Uuid,
        input: ChannelBatchUpdateInput,
    ) -> Result<ChannelBatchUpdateResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self.repository.prepare_channels_batch(actor, input).await?;
        let (mutations, correlation_id) = self.commit_change(change).await?;
        tracing::info!(
            %correlation_id,
            capability_count = mutations.len(),
            "capability batch update committed"
        );
        Ok(ChannelBatchUpdateResult {
            updated_ids: mutations.into_iter().map(|mutation| mutation.id).collect(),
            correlation_id,
        })
    }

    pub async fn create_codex_credential(
        &self,
        actor: Uuid,
        input: CodexCredentialCreate,
        oauth_flow_id: Option<Uuid>,
    ) -> Result<MutationResult, ControlPlaneError> {
        self.create_oauth_credential(actor, "codex", input, oauth_flow_id)
            .await
    }

    pub(crate) async fn create_oauth_credential(
        &self,
        actor: Uuid,
        plugin_id: &str,
        input: CodexCredentialCreate,
        oauth_flow_id: Option<Uuid>,
    ) -> Result<MutationResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_oauth_credential_create(actor, plugin_id, input, oauth_flow_id)
            .await?;
        self.commit_mutation(change).await
    }

    pub async fn update_codex_credential(
        &self,
        actor: Uuid,
        channel_id: Uuid,
        input: CodexCredentialUpdateInput,
        expected_updated_at: chrono::DateTime<chrono::Utc>,
    ) -> Result<MutationResult, ControlPlaneError> {
        self.update_oauth_credential(actor, "codex", channel_id, input, expected_updated_at)
            .await
    }

    pub(crate) async fn update_oauth_credential(
        &self,
        actor: Uuid,
        plugin_id: &str,
        channel_id: Uuid,
        input: CodexCredentialUpdateInput,
        expected_updated_at: chrono::DateTime<chrono::Utc>,
    ) -> Result<MutationResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_oauth_credential_update(
                actor,
                plugin_id,
                channel_id,
                input,
                expected_updated_at,
            )
            .await?;
        self.commit_mutation(change).await
    }

    pub async fn delete_codex_credential(
        &self,
        actor: Uuid,
        channel_id: Uuid,
        expected_updated_at: chrono::DateTime<chrono::Utc>,
    ) -> Result<MutationResult, ControlPlaneError> {
        self.delete_oauth_credential(actor, "codex", channel_id, expected_updated_at)
            .await
    }

    pub(crate) async fn delete_oauth_credential(
        &self,
        actor: Uuid,
        plugin_id: &str,
        channel_id: Uuid,
        expected_updated_at: chrono::DateTime<chrono::Utc>,
    ) -> Result<MutationResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_oauth_credential_delete(actor, plugin_id, channel_id, expected_updated_at)
            .await?;
        self.commit_mutation(change).await
    }

    pub async fn update_codex_credentials_batch(
        &self,
        actor: Uuid,
        input: CodexCredentialBatchInput,
    ) -> Result<CodexCredentialBatchResult, ControlPlaneError> {
        self.update_oauth_credentials_batch(actor, "codex", input)
            .await
    }

    pub(crate) async fn update_oauth_credentials_batch(
        &self,
        actor: Uuid,
        plugin_id: &str,
        input: CodexCredentialBatchInput,
    ) -> Result<CodexCredentialBatchResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_oauth_credentials_batch(actor, plugin_id, input)
            .await?;
        let (mutations, correlation_id) = self.commit_change(change).await?;
        Ok(CodexCredentialBatchResult {
            updated_ids: mutations.into_iter().map(|mutation| mutation.id).collect(),
            correlation_id,
        })
    }

    pub async fn update_users_batch(
        &self,
        actor: Uuid,
        input: UserBatchUpdateInput,
    ) -> Result<UserBatchUpdateResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self.repository.prepare_users_batch(actor, input).await?;
        let (mutations, correlation_id) = self.commit_change(change).await?;
        tracing::info!(
            %correlation_id,
            user_count = mutations.len(),
            "user batch update committed"
        );
        Ok(UserBatchUpdateResult {
            updated_ids: mutations.into_iter().map(|mutation| mutation.id).collect(),
            correlation_id,
        })
    }

    pub async fn own_api_keys(
        &self,
        actor: Uuid,
        filter: ApiKeyListFilter,
    ) -> Result<PageResult<ConsoleApiKey>, ControlPlaneError> {
        Ok(self.repository.own_api_keys(actor, filter).await?)
    }

    pub async fn own_api_key(
        &self,
        actor: Uuid,
        id: Uuid,
    ) -> Result<Option<ConsoleApiKey>, ControlPlaneError> {
        Ok(self.repository.own_api_key(actor, id).await?)
    }

    pub async fn own_api_key_options(
        &self,
        actor: Uuid,
    ) -> Result<SelfApiKeyOptions, ControlPlaneError> {
        Ok(self.repository.own_api_key_options(actor).await?)
    }

    pub async fn audit_logs(
        &self,
        options: PageOptions,
    ) -> Result<PageResult<ConsoleAuditLog>, ControlPlaneError> {
        Ok(self.repository.audit_logs(options).await?)
    }

    pub async fn create_own_api_key(
        &self,
        actor: Uuid,
        input: SelfApiKeyCreate,
    ) -> Result<MutationResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_own_api_key_create(actor, input)
            .await?;
        self.commit_mutation(change).await
    }

    pub async fn update_own_api_key(
        &self,
        actor: Uuid,
        id: Uuid,
        input: SelfApiKeyUpdate,
        expected_updated_at: chrono::DateTime<chrono::Utc>,
    ) -> Result<MutationResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_own_api_key_update(actor, id, input, expected_updated_at)
            .await?;
        self.commit_mutation(change).await
    }

    pub async fn revoke_own_api_key(
        &self,
        actor: Uuid,
        id: Uuid,
        reason: String,
    ) -> Result<MutationResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_own_api_key_revoke(actor, id, reason)
            .await?;
        self.commit_mutation(change).await
    }

    pub async fn delete_own_api_key(
        &self,
        actor: Uuid,
        id: Uuid,
        expected_updated_at: chrono::DateTime<chrono::Utc>,
    ) -> Result<MutationResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_own_api_key_delete(actor, id, expected_updated_at)
            .await?;
        self.commit_mutation(change).await
    }

    pub async fn model_source_versions(&self) -> Result<ModelSourceVersions, ControlPlaneError> {
        Ok(self.repository.model_source_versions().await?)
    }

    pub async fn onboard_model(
        &self,
        actor: Uuid,
        input: crate::persistence::ModelOnboardingInput<crate::models_dev::ModelsDevModel>,
    ) -> Result<Uuid, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let (model_id, change) = self
            .repository
            .prepare_model_onboarding(actor, input)
            .await?;
        let (_, correlation_id) = self.commit_change(change).await?;
        tracing::info!(%model_id, %correlation_id, "model onboarding committed");
        Ok(model_id)
    }

    /// Applies a bounded, already validated external catalog selection and
    /// publishes it with one audit correlation id. A selected existing source
    /// model receives a new models.dev price snapshot; a new source model is
    /// imported. The catalog is fetched before entering this method, so a slow
    /// external dependency never holds the control-plane serialization gate or
    /// a database transaction.
    pub async fn apply_catalog_models(
        &self,
        actor: Uuid,
        inputs: Vec<SyncedModelInput>,
    ) -> Result<ModelSyncResult, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let change = self
            .repository
            .prepare_catalog_models(actor, inputs)
            .await?;
        let (mutations, correlation_id) = self.commit_change(change).await?;
        tracing::info!(
            %correlation_id,
            model_count = mutations.len(),
            "models.dev catalog changes committed"
        );
        Ok(ModelSyncResult {
            model_count: mutations.len(),
            imported_count: mutations
                .iter()
                .filter(|mutation| mutation.action == "import")
                .count(),
            updated_count: mutations
                .iter()
                .filter(|mutation| mutation.action == "price_sync")
                .count(),
            correlation_id,
        })
    }

    pub async fn verify_active_admin(&self, actor: Uuid) -> Result<(), ControlPlaneError> {
        Ok(self.repository.verify_active_admin(actor).await?)
    }

    /// Transitions one eligible channel into durable temporary disablement.
    /// Both the persisted global policy and the channel opt-in flag are
    /// rechecked transactionally, so a stale background event cannot override
    /// a just-saved administrator setting.
    pub async fn automatically_disable_channel(
        &self,
        channel_id: Uuid,
        trigger: AutomaticDisableTrigger,
    ) -> Result<bool, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let Some(change) = self
            .repository
            .prepare_channel_disable(channel_id, &trigger)
            .await?
        else {
            return Ok(false);
        };
        let result = self.commit_mutation(change).await?;
        let correlation_id = result
            .correlation_id
            .expect("committed mutation has audit id");
        tracing::info!(
            %correlation_id,
            channel_id = %channel_id,
            action = result.action,
            "channel automation transition committed"
        );
        Ok(true)
    }

    /// Clears a temporary disable after a successful periodic test. Automatic
    /// recovery is rechecked from the persisted system policy in the same
    /// transaction as the state transition.
    pub async fn automatically_recover_channel(
        &self,
        channel_id: Uuid,
    ) -> Result<bool, ControlPlaneError> {
        let _guard = self.serial.lock().await;
        let Some(change) = self.repository.prepare_channel_recovery(channel_id).await? else {
            return Ok(false);
        };
        let result = self.commit_mutation(change).await?;
        let correlation_id = result
            .correlation_id
            .expect("committed mutation has audit id");
        tracing::info!(
            %correlation_id,
            channel_id = %channel_id,
            action = result.action,
            "channel automation transition committed"
        );
        Ok(true)
    }

    fn publish(&self, next: Arc<crate::domain::CompiledRuntimeConfig>) {
        if let Some(cleanup) = &self.upstream_client_cleanup {
            // The candidate was validated before this point, so a failure here
            // cannot be an invalid policy; retain the existing availability
            // handling for a poisoned shared registry.
            if let Err(error) = cleanup.registry.reconcile(&next) {
                tracing::warn!(%error, "upstream client registry reconciliation failed before configuration publication");
            }
        }
        let passive_health = next.system_settings().passive_health();
        self.routing.update_policy(PassiveHealthPolicy {
            connection_failure_threshold: passive_health.connection_failure_threshold(),
            cooldown: passive_health.cooldown(),
        });
        self.routing.reconcile(&next);
        self.runtime.replace_snapshot(next);
    }

    fn validate_candidate(
        &self,
        candidate: &crate::domain::CompiledRuntimeConfig,
    ) -> Result<(), ControlPlaneError> {
        validate_snapshot_upstream_policies(candidate).map_err(|_| {
            ConfigError::Compile("invalid resolved upstream timeout policy".into()).into()
        })
    }

    async fn commit_mutation(
        &self,
        change: PreparedControlPlaneChange<'_>,
    ) -> Result<MutationResult, ControlPlaneError> {
        let (mut results, _) = self.commit_change(change).await?;
        Ok(results.pop().expect("single mutation produces one result"))
    }

    async fn commit_change(
        &self,
        mut change: PreparedControlPlaneChange<'_>,
    ) -> Result<(Vec<MutationResult>, Uuid), ControlPlaneError> {
        let candidate = Arc::new(self.runtime.compile(change.runtime_records().await?)?);
        self.validate_candidate(&candidate)?;
        let result = change.commit().await?;
        self.publish(candidate);
        Ok(result)
    }
}

#[derive(Clone, Copy, Debug)]
pub struct ModelSyncResult {
    pub model_count: usize,
    pub imported_count: usize,
    pub updated_count: usize,
    pub correlation_id: Uuid,
}

#[derive(Clone, Debug)]
pub struct ChannelBatchUpdateResult {
    pub updated_ids: Vec<Uuid>,
    pub correlation_id: Uuid,
}

#[derive(Clone, Debug)]
pub struct CodexCredentialBatchResult {
    pub updated_ids: Vec<Uuid>,
    pub correlation_id: Uuid,
}

#[derive(Clone, Debug)]
pub struct UserBatchUpdateResult {
    pub updated_ids: Vec<Uuid>,
    pub correlation_id: Uuid,
}

#[derive(Debug, Error)]
pub enum ControlPlaneError {
    #[error("control-plane database operation failed")]
    Repository(#[source] RepositoryError),
    #[error("candidate configuration is invalid")]
    Compile(#[from] ConfigError),
    #[error("Console actor is not an active administrator")]
    InvalidActor,
}

impl From<RepositoryError> for ControlPlaneError {
    fn from(error: RepositoryError) -> Self {
        match error {
            RepositoryError::InvalidActor => Self::InvalidActor,
            error => Self::Repository(error),
        }
    }
}
