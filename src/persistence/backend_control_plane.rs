//! Control-plane backend dispatch and opaque prepared changes.
//! PostgreSQL and SQLite retain private SQL implementations behind the same operations.

use chrono::{DateTime, Utc};
use sqlx::PgPool;
use uuid::Uuid;

use crate::domain::AutomaticDisableTrigger;

use super::{
    ApiKeyListFilter, ChannelBatchUpdateInput, CodexCredentialBatchInput, CodexCredentialCreate,
    CodexCredentialExportBundle, CodexCredentialExportInput, CodexCredentialRecord,
    CodexCredentialUpdateInput, CodexCredentialView, CodexOauthFlowRecord, CodexOauthStartInput,
    CodexQuotaReset, CodexQuotaResetOutcome, CodexQuotaUpdate, CodexQuotaWindowHistory,
    CodexRefresh, ConsoleApiKey, ConsoleAuditLog, ControlPlaneApiKey, ControlPlaneApiKeyPolicy,
    ControlPlaneConfigTemplate, ControlPlaneConfigTemplateDetail, ControlPlaneModel,
    ControlPlaneMutation, ControlPlaneProxy, ControlPlaneRecords, ControlPlaneUser,
    ControlPlaneUserGroup, ModelSourceVersions, MutationResult, OauthCredentialRuntimeRecord,
    PageOptions, PageResult, PostgresControlPlaneRepository, ProxyRecord, RepositoryError,
    RuntimeConfigRecords, SelfApiKeyCreate, SelfApiKeyOptions, SelfApiKeyUpdate,
    SelfCodexQuotaCredentialView, SelfCodexQuotaWindowHistory, SyncedModelInput,
    SystemProbeIdentity, SystemSettingsInput, SystemSettingsView, UserBatchUpdateInput,
    UserListFilter, control_plane_write::PostgresPreparedControlPlaneChange,
};

#[cfg(feature = "sqlite-backend")]
use std::sync::Arc;

#[cfg(feature = "sqlite-backend")]
use super::sqlite::{
    SqliteControlPlaneRepository, SqliteDatabase, SqlitePreparedControlPlaneChange,
};

enum Backend {
    Postgres(PostgresControlPlaneRepository),
    #[cfg(feature = "sqlite-backend")]
    Sqlite(SqliteControlPlaneRepository),
}

macro_rules! admin_read {
    ($name:ident, $result:ty $(, $argument:ident: $argument_type:ty)*) => {
        pub async fn $name(&self $(, $argument: $argument_type)*) -> Result<$result, RepositoryError> {
            match &self.backend {
                Backend::Postgres(repository) => repository.$name($($argument),*).await,
                #[cfg(feature = "sqlite-backend")]
                Backend::Sqlite(repository) => repository.$name($($argument),*).await,
            }
        }
    };
}

macro_rules! plugin_job_write {
    ($name:ident, $operation:ident, $result:ty $(, $argument:ident: $argument_type:ty)*) => {
        pub async fn $name(&self, $($argument: $argument_type),*) -> Result<$result, RepositoryError> {
            match &self.backend {
                Backend::Postgres(repository) => {
                    let mut transaction = repository.begin_serializable().await?;
                    let result = super::plugins::postgres::$operation(&mut transaction, $($argument),*).await?;
                    transaction.commit().await?;
                    Ok(result)
                }
                #[cfg(feature = "sqlite-backend")]
                Backend::Sqlite(repository) => {
                    let mut transaction = repository.write().await?;
                    let result = super::plugins::sqlite::$operation(&mut transaction, $($argument),*).await?;
                    transaction.commit().await?;
                    Ok(result)
                }
            }
        }
    };
}

impl Clone for Backend {
    fn clone(&self) -> Self {
        match self {
            Self::Postgres(repository) => Self::Postgres(repository.clone()),
            #[cfg(feature = "sqlite-backend")]
            Self::Sqlite(repository) => Self::Sqlite(repository.clone()),
        }
    }
}

/// One validated, uncommitted control-plane change.
///
/// The variant stays private: callers can only read the complete pending
/// candidate with [`Self::runtime_records`] or make it durable with
/// [`Self::commit`], and dropping or rolling it back discards every pending
/// write together with its audit attribution.
pub struct PreparedControlPlaneChange<'a> {
    variant: PreparedControlPlaneChangeVariant<'a>,
}

enum PreparedControlPlaneChangeVariant<'a> {
    Postgres(PostgresPreparedControlPlaneChange<'a>),
    #[cfg(feature = "sqlite-backend")]
    Sqlite(SqlitePreparedControlPlaneChange),
}

impl<'a> PreparedControlPlaneChange<'a> {
    fn from_postgres(change: PostgresPreparedControlPlaneChange<'a>) -> Self {
        Self {
            variant: PreparedControlPlaneChangeVariant::Postgres(change),
        }
    }

    #[cfg(feature = "sqlite-backend")]
    pub(crate) fn from_sqlite(change: SqlitePreparedControlPlaneChange) -> Self {
        Self {
            variant: PreparedControlPlaneChangeVariant::Sqlite(change),
        }
    }

    pub async fn runtime_records(&mut self) -> Result<RuntimeConfigRecords, RepositoryError> {
        match &mut self.variant {
            PreparedControlPlaneChangeVariant::Postgres(change) => change.runtime_records().await,
            #[cfg(feature = "sqlite-backend")]
            PreparedControlPlaneChangeVariant::Sqlite(change) => change.runtime_records().await,
        }
    }

    pub async fn commit(self) -> Result<(Vec<MutationResult>, Uuid), RepositoryError> {
        match self.variant {
            PreparedControlPlaneChangeVariant::Postgres(change) => change.commit().await,
            #[cfg(feature = "sqlite-backend")]
            PreparedControlPlaneChangeVariant::Sqlite(change) => change.commit().await,
        }
    }

    /// Discards the pending change without writing its audit rows.
    pub async fn rollback(self) -> Result<(), RepositoryError> {
        match self.variant {
            PreparedControlPlaneChangeVariant::Postgres(change) => change.rollback().await,
            #[cfg(feature = "sqlite-backend")]
            PreparedControlPlaneChangeVariant::Sqlite(change) => change.rollback().await,
        }
    }
}

/// Control-plane consistency reads, prepared business changes, and Codex
/// credential operations.
#[derive(Clone)]
pub struct ControlPlaneRepository {
    backend: Backend,
}

impl ControlPlaneRepository {
    pub async fn routing_profiles(
        &self,
    ) -> Result<Vec<super::upstream_topology::profiles::RoutingProfileView>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.routing_profiles().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.routing_profiles().await,
        }
    }

    pub async fn topology(&self) -> Result<super::UpstreamTopologyRecords, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.topology().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.topology().await,
        }
    }

    pub async fn upstream_credentials(
        &self,
    ) -> Result<Vec<super::UpstreamCredentialView>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.upstream_credentials().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.upstream_credentials().await,
        }
    }

    pub async fn upstream_credential_detail(
        &self,
        id: Uuid,
    ) -> Result<Option<super::UpstreamCredentialDetail>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.upstream_credential_detail(id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.upstream_credential_detail(id).await,
        }
    }

    #[must_use]
    pub fn new(pool: PgPool) -> Self {
        Self {
            backend: Backend::Postgres(PostgresControlPlaneRepository::new(pool)),
        }
    }

    /// Builds a development repository over a file-backed SQLite database.
    ///
    /// The server composition root never selects this constructor; it exists for
    /// backend contract tests and future SQLite enablement in S6.
    #[cfg(feature = "sqlite-backend")]
    #[must_use]
    pub fn from_sqlite(database: Arc<SqliteDatabase>) -> Self {
        Self {
            backend: Backend::Sqlite(SqliteControlPlaneRepository::new(database)),
        }
    }

    /// Reads one stored proxy by id.
    pub(crate) async fn proxy_record(
        &self,
        id: Uuid,
    ) -> Result<Option<ProxyRecord>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.proxy_record(id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.proxy_record(id).await,
        }
    }

    pub async fn ensure_system_probe_identity(
        &self,
    ) -> Result<SystemProbeIdentity, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.ensure_system_probe_identity().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.ensure_system_probe_identity().await,
        }
    }

    pub async fn ensure_system_settings(
        &self,
        input: SystemSettingsInput,
    ) -> Result<(), RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.ensure_system_settings(input).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.ensure_system_settings(input).await,
        }
    }

    pub async fn load(&self) -> Result<ControlPlaneRecords, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.load().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.load().await,
        }
    }

    pub async fn load_runtime(&self) -> Result<RuntimeConfigRecords, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.load_runtime().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.load_runtime().await,
        }
    }

    pub async fn system_settings(&self) -> Result<SystemSettingsView, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.system_settings().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.system_settings().await,
        }
    }

    pub async fn plugin_records(&self) -> Result<super::PluginRuntimeRecords, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => {
                let mut transaction = repository.pool.begin().await?;
                sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
                    .execute(&mut *transaction)
                    .await?;
                let records = super::plugins::postgres::load(&mut transaction).await?;
                transaction.commit().await?;
                Ok(records)
            }
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => {
                use sqlx::Connection;
                let mut connection = repository.read().await?;
                let mut transaction = connection.begin().await?;
                let records = super::plugins::sqlite::load(&mut transaction).await?;
                transaction.commit().await?;
                Ok(records)
            }
        }
    }

    pub async fn plugin_settings(
        &self,
        id: &str,
    ) -> Result<Option<super::PluginSettingsRecord>, RepositoryError> {
        Ok(self
            .plugin_records()
            .await?
            .settings
            .into_iter()
            .find(|s| s.plugin_id == id))
    }

    pub async fn plugin_artifacts(
        &self,
    ) -> Result<Vec<super::PluginArtifactRecord>, RepositoryError> {
        Ok(self.plugin_records().await?.artifacts)
    }

    pub async fn plugin_install_job(
        &self,
        id: Uuid,
    ) -> Result<Option<super::PluginInstallJob>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => {
                let mut connection = repository.pool.acquire().await?;
                super::plugins::postgres::get_job(&mut connection, id).await
            }
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => {
                let mut connection = repository.read().await?;
                super::plugins::sqlite::get_job(&mut connection, id).await
            }
        }
    }

    plugin_job_write!(register_discovered_plugin, discover, (), input: super::PluginArtifactInput);
    plugin_job_write!(create_plugin_install_job, create_job, super::PluginInstallJob, actor: Uuid, id: Uuid, operation: &str);
    plugin_job_write!(claim_plugin_install_job, claim_job, super::PluginInstallJob, actor: Uuid, id: Uuid);
    plugin_job_write!(finish_plugin_install_job, finish_job, super::PluginInstallJob, actor: Uuid, id: Uuid, result: super::PluginJobCompletion);
    plugin_job_write!(interrupt_plugin_install_jobs, interrupt_jobs, u64);
    plugin_job_write!(fail_plugin_install_job, fail_job, super::PluginInstallJob, id: Uuid, code: &str);

    admin_read!(admin_users, PageResult<ControlPlaneUser>, filter: UserListFilter);
    admin_read!(admin_user, Option<ControlPlaneUser>, id: Uuid);
    admin_read!(admin_user_groups, Vec<ControlPlaneUserGroup>);
    admin_read!(admin_user_group, Option<ControlPlaneUserGroup>, id: Uuid);
    admin_read!(admin_models, Vec<ControlPlaneModel>);
    admin_read!(admin_model, Option<ControlPlaneModel>, id: Uuid);
    admin_read!(admin_api_keys, PageResult<ControlPlaneApiKey>, user_id: Option<Uuid>, filter: ApiKeyListFilter);
    admin_read!(admin_api_key, Option<ControlPlaneApiKey>, id: Uuid);
    admin_read!(admin_api_key_policies, Vec<ControlPlaneApiKeyPolicy>);
    admin_read!(admin_api_key_policy, Option<ControlPlaneApiKeyPolicy>, id: Uuid);
    admin_read!(admin_proxies, Vec<ControlPlaneProxy>);
    admin_read!(admin_proxy, Option<ControlPlaneProxy>, id: Uuid);
    admin_read!(admin_config_templates, Vec<ControlPlaneConfigTemplate>);

    pub async fn control_plane_config_template_detail(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneConfigTemplateDetail>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => {
                repository.control_plane_config_template_detail(id).await
            }
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => {
                repository.control_plane_config_template_detail(id).await
            }
        }
    }

    admin_read!(audit_logs, PageResult<ConsoleAuditLog>, options: PageOptions);
    admin_read!(own_api_keys, PageResult<ConsoleApiKey>, user_id: Uuid, filter: ApiKeyListFilter);

    pub async fn own_api_key(
        &self,
        user_id: Uuid,
        id: Uuid,
    ) -> Result<Option<ConsoleApiKey>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.own_api_key(user_id, id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.own_api_key(user_id, id).await,
        }
    }

    pub async fn own_api_key_options(
        &self,
        user_id: Uuid,
    ) -> Result<SelfApiKeyOptions, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.own_api_key_options(user_id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.own_api_key_options(user_id).await,
        }
    }

    pub async fn model_source_versions(&self) -> Result<ModelSourceVersions, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.model_source_versions().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.model_source_versions().await,
        }
    }

    pub async fn verify_active_admin(&self, actor: Uuid) -> Result<(), RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository.verify_active_admin(actor).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository.verify_active_admin(actor).await,
        }
    }

    pub async fn prepare_manual_reload(
        &self,
        actor: Uuid,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_manual_reload(actor)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_manual_reload(actor)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_model_onboarding(
        &self,
        actor: Uuid,
        input: super::ModelOnboardingInput<crate::models_dev::ModelsDevModel>,
    ) -> Result<(Uuid, PreparedControlPlaneChange<'_>), RepositoryError> {
        input.validate()?;
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_model_onboarding(actor, input)
                .await
                .map(|(id, change)| (id, PreparedControlPlaneChange::from_postgres(change))),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_model_onboarding(actor, input)
                .await
                .map(|(id, change)| (id, PreparedControlPlaneChange::from_sqlite(change))),
        }
    }

    pub async fn prepare_mutation(
        &self,
        actor: Uuid,
        mutation: ControlPlaneMutation,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_mutation(actor, mutation)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_mutation(actor, mutation)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_channels_batch(
        &self,
        actor: Uuid,
        input: ChannelBatchUpdateInput,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_channels_batch(actor, input)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_channels_batch(actor, input)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_users_batch(
        &self,
        actor: Uuid,
        input: UserBatchUpdateInput,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_users_batch(actor, input)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_users_batch(actor, input)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_own_api_key_create(
        &self,
        actor: Uuid,
        input: SelfApiKeyCreate,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_own_api_key_create(actor, input)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_own_api_key_create(actor, input)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_own_api_key_update(
        &self,
        actor: Uuid,
        id: Uuid,
        input: SelfApiKeyUpdate,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_own_api_key_update(actor, id, input, expected_updated_at)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_own_api_key_update(actor, id, input, expected_updated_at)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_own_api_key_revoke(
        &self,
        actor: Uuid,
        id: Uuid,
        reason: String,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_own_api_key_revoke(actor, id, reason)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_own_api_key_revoke(actor, id, reason)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_own_api_key_delete(
        &self,
        actor: Uuid,
        id: Uuid,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_own_api_key_delete(actor, id, expected_updated_at)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_own_api_key_delete(actor, id, expected_updated_at)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_catalog_models(
        &self,
        actor: Uuid,
        inputs: Vec<SyncedModelInput>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_catalog_models(actor, inputs)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_catalog_models(actor, inputs)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_channel_disable(
        &self,
        channel_id: Uuid,
        trigger: &AutomaticDisableTrigger,
    ) -> Result<Option<PreparedControlPlaneChange<'_>>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_channel_disable(channel_id, trigger)
                .await
                .map(|change| change.map(PreparedControlPlaneChange::from_postgres)),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_channel_disable(channel_id, trigger)
                .await
                .map(|change| change.map(PreparedControlPlaneChange::from_sqlite)),
        }
    }

    pub async fn prepare_channel_recovery(
        &self,
        channel_id: Uuid,
    ) -> Result<Option<PreparedControlPlaneChange<'_>>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(repository) => repository
                .prepare_channel_recovery(channel_id)
                .await
                .map(|change| change.map(PreparedControlPlaneChange::from_postgres)),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(repository) => repository
                .prepare_channel_recovery(channel_id)
                .await
                .map(|change| change.map(PreparedControlPlaneChange::from_sqlite)),
        }
    }
    pub async fn prepare_codex_credential_create(
        &self,
        actor: Uuid,
        input: CodexCredentialCreate,
        oauth_flow_id: Option<Uuid>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        self.prepare_oauth_credential_create(actor, "codex", input, oauth_flow_id)
            .await
    }

    pub async fn prepare_oauth_credential_create(
        &self,
        actor: Uuid,
        plugin_id: &str,
        input: CodexCredentialCreate,
        oauth_flow_id: Option<Uuid>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r
                .prepare_oauth_credential_create(actor, plugin_id, input, oauth_flow_id)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r
                .prepare_oauth_credential_create(actor, plugin_id, input, oauth_flow_id)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_codex_credential_update(
        &self,
        actor: Uuid,
        channel_id: Uuid,
        input: CodexCredentialUpdateInput,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        self.prepare_oauth_credential_update(actor, "codex", channel_id, input, expected_updated_at)
            .await
    }

    pub async fn prepare_oauth_credential_update(
        &self,
        actor: Uuid,
        plugin_id: &str,
        channel_id: Uuid,
        input: CodexCredentialUpdateInput,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r
                .prepare_oauth_credential_update(
                    actor,
                    plugin_id,
                    channel_id,
                    input,
                    expected_updated_at,
                )
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r
                .prepare_oauth_credential_update(
                    actor,
                    plugin_id,
                    channel_id,
                    input,
                    expected_updated_at,
                )
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_codex_credential_delete(
        &self,
        actor: Uuid,
        channel_id: Uuid,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        self.prepare_oauth_credential_delete(actor, "codex", channel_id, expected_updated_at)
            .await
    }

    pub async fn prepare_oauth_credential_delete(
        &self,
        actor: Uuid,
        plugin_id: &str,
        channel_id: Uuid,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r
                .prepare_oauth_credential_delete(actor, plugin_id, channel_id, expected_updated_at)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r
                .prepare_oauth_credential_delete(actor, plugin_id, channel_id, expected_updated_at)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn prepare_codex_credentials_batch(
        &self,
        actor: Uuid,
        input: CodexCredentialBatchInput,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        self.prepare_oauth_credentials_batch(actor, "codex", input)
            .await
    }

    pub async fn prepare_oauth_credentials_batch(
        &self,
        actor: Uuid,
        plugin_id: &str,
        input: CodexCredentialBatchInput,
    ) -> Result<PreparedControlPlaneChange<'_>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r
                .prepare_oauth_credentials_batch(actor, plugin_id, input)
                .await
                .map(PreparedControlPlaneChange::from_postgres),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r
                .prepare_oauth_credentials_batch(actor, plugin_id, input)
                .await
                .map(PreparedControlPlaneChange::from_sqlite),
        }
    }

    pub async fn codex_credentials(&self) -> Result<Vec<CodexCredentialView>, RepositoryError> {
        self.oauth_credentials("codex").await
    }

    pub async fn oauth_credentials(
        &self,
        plugin_id: &str,
    ) -> Result<Vec<CodexCredentialView>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.oauth_credentials(plugin_id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.oauth_credentials(plugin_id).await,
        }
    }

    pub async fn codex_credential_view(
        &self,
        channel_id: Uuid,
    ) -> Result<Option<CodexCredentialView>, RepositoryError> {
        self.oauth_credential_view("codex", channel_id).await
    }

    pub async fn oauth_credential_view(
        &self,
        plugin_id: &str,
        channel_id: Uuid,
    ) -> Result<Option<CodexCredentialView>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.oauth_credential_view(plugin_id, channel_id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.oauth_credential_view(plugin_id, channel_id).await,
        }
    }

    pub async fn codex_quota_window_history(
        &self,
        channel_id: Uuid,
        limit_per_window: i64,
    ) -> Result<CodexQuotaWindowHistory, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => {
                r.codex_quota_window_history(channel_id, limit_per_window)
                    .await
            }
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => {
                r.codex_quota_window_history(channel_id, limit_per_window)
                    .await
            }
        }
    }

    pub async fn self_codex_quota_credentials(
        &self,
        user_id: Uuid,
    ) -> Result<Vec<SelfCodexQuotaCredentialView>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.self_codex_quota_credentials(user_id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.self_codex_quota_credentials(user_id).await,
        }
    }

    pub async fn self_codex_quota_window_history(
        &self,
        user_id: Uuid,
        channel_id: Uuid,
        limit_per_window: i64,
    ) -> Result<SelfCodexQuotaWindowHistory, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => {
                r.self_codex_quota_window_history(user_id, channel_id, limit_per_window)
                    .await
            }
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => {
                r.self_codex_quota_window_history(user_id, channel_id, limit_per_window)
                    .await
            }
        }
    }

    pub async fn codex_credential(
        &self,
        channel_id: Uuid,
    ) -> Result<Option<CodexCredentialRecord>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.codex_credential(channel_id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.codex_credential(channel_id).await,
        }
    }

    pub async fn load_codex_credentials(
        &self,
    ) -> Result<Vec<CodexCredentialRecord>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.load_codex_credentials().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.load_codex_credentials().await,
        }
    }

    pub(crate) async fn load_oauth_credentials(
        &self,
    ) -> Result<Vec<OauthCredentialRuntimeRecord>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.load_oauth_credentials().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.load_oauth_credentials().await,
        }
    }

    pub async fn export_codex_credentials(
        &self,
        input: CodexCredentialExportInput,
    ) -> Result<CodexCredentialExportBundle, RepositoryError> {
        self.export_oauth_credentials("codex", input).await
    }

    pub async fn export_oauth_credentials(
        &self,
        plugin_id: &str,
        input: CodexCredentialExportInput,
    ) -> Result<CodexCredentialExportBundle, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.export_oauth_credentials(plugin_id, input).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.export_oauth_credentials(plugin_id, input).await,
        }
    }

    pub async fn create_codex_oauth_flow(
        &self,
        actor_user_id: Uuid,
        input: CodexOauthStartInput,
        state_hash: Vec<u8>,
        code_verifier: String,
        expires_at: DateTime<Utc>,
    ) -> Result<CodexOauthFlowRecord, RepositoryError> {
        self.create_oauth_flow(
            actor_user_id,
            "codex",
            input,
            state_hash,
            code_verifier,
            expires_at,
        )
        .await
    }

    pub async fn create_oauth_flow(
        &self,
        actor_user_id: Uuid,
        plugin_id: &str,
        input: CodexOauthStartInput,
        state_hash: Vec<u8>,
        code_verifier: String,
        expires_at: DateTime<Utc>,
    ) -> Result<CodexOauthFlowRecord, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => {
                r.create_oauth_flow(
                    actor_user_id,
                    plugin_id,
                    input,
                    state_hash,
                    code_verifier,
                    expires_at,
                )
                .await
            }
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => {
                r.create_oauth_flow(
                    actor_user_id,
                    plugin_id,
                    input,
                    state_hash,
                    code_verifier,
                    expires_at,
                )
                .await
            }
        }
    }

    pub async fn codex_oauth_flow(
        &self,
        id: Uuid,
        actor_user_id: Uuid,
    ) -> Result<Option<CodexOauthFlowRecord>, RepositoryError> {
        self.oauth_flow("codex", id, actor_user_id).await
    }

    pub async fn oauth_flow(
        &self,
        plugin_id: &str,
        id: Uuid,
        actor_user_id: Uuid,
    ) -> Result<Option<CodexOauthFlowRecord>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.oauth_flow(plugin_id, id, actor_user_id).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.oauth_flow(plugin_id, id, actor_user_id).await,
        }
    }

    pub async fn persist_codex_quota(
        &self,
        channel_id: Uuid,
        quota: CodexQuotaUpdate,
    ) -> Result<(), RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.persist_codex_quota(channel_id, quota).await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.persist_codex_quota(channel_id, quota).await,
        }
    }

    pub async fn record_codex_quota_reset(
        &self,
        actor_user_id: Uuid,
        channel_id: Uuid,
        event_id: Uuid,
        requested_at: DateTime<Utc>,
        outcome: CodexQuotaResetOutcome,
        windows_reset: i32,
    ) -> Result<Uuid, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => {
                r.record_codex_quota_reset(
                    actor_user_id,
                    channel_id,
                    event_id,
                    requested_at,
                    outcome,
                    windows_reset,
                )
                .await
            }
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => {
                r.record_codex_quota_reset(
                    actor_user_id,
                    channel_id,
                    event_id,
                    requested_at,
                    outcome,
                    windows_reset,
                )
                .await
            }
        }
    }

    pub async fn mark_codex_credential_error(
        &self,
        channel_id: Uuid,
        permanent: bool,
        code: &str,
        summary: &str,
    ) -> Result<(), RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => {
                r.mark_codex_credential_error(channel_id, permanent, code, summary)
                    .await
            }
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => {
                r.mark_codex_credential_error(channel_id, permanent, code, summary)
                    .await
            }
        }
    }

    pub async fn cleanup_codex_oauth_flows(&self) -> Result<u64, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => r.cleanup_codex_oauth_flows().await,
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => r.cleanup_codex_oauth_flows().await,
        }
    }

    pub async fn lock_codex_refresh(
        &self,
        channel_id: Uuid,
    ) -> Result<Option<(CodexCredentialRecord, CodexRefresh<'_>)>, RepositoryError> {
        self.lock_oauth_refresh("codex", channel_id).await
    }

    pub async fn lock_oauth_refresh(
        &self,
        plugin_id: &str,
        channel_id: Uuid,
    ) -> Result<Option<(CodexCredentialRecord, CodexRefresh<'_>)>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => Ok(r
                .lock_oauth_refresh(plugin_id, channel_id)
                .await?
                .map(|(record, guard)| (record, CodexRefresh::postgres(guard)))),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => Ok(r
                .reserve_oauth_operation(plugin_id, channel_id, "refresh")
                .await?
                .map(|(record, guard)| (record, CodexRefresh::sqlite(guard)))),
        }
    }

    pub async fn lock_codex_quota_reset(
        &self,
        channel_id: Uuid,
    ) -> Result<Option<(CodexCredentialRecord, CodexQuotaReset<'_>)>, RepositoryError> {
        match &self.backend {
            Backend::Postgres(r) => Ok(r
                .lock_codex_quota_reset(channel_id)
                .await?
                .map(|(record, guard)| (record, CodexQuotaReset::postgres(guard)))),
            #[cfg(feature = "sqlite-backend")]
            Backend::Sqlite(r) => Ok(r
                .reserve_oauth_operation("codex", channel_id, "quota_reset")
                .await?
                .map(|(record, guard)| (record, CodexQuotaReset::sqlite(guard)))),
        }
    }
}
