use std::collections::{BTreeSet, HashSet};

use chrono::{DateTime, Duration, Utc};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use sqlx::{FromRow, Postgres, Transaction, postgres::PgConnection};
use uuid::Uuid;

use super::PostgresControlPlaneRepository;
use crate::persistence::{MutationResult, RepositoryError};

const QUOTA_WINDOW_IDENTITY_TOLERANCE: Duration = Duration::seconds(90);
const MANUAL_RESET_MATCH_WINDOW: Duration = Duration::minutes(15);

#[derive(Clone, Deserialize)]
pub struct CodexOauthStartInput {
    pub label: String,
    #[serde(default)]
    pub proxy_id: Option<Uuid>,
    #[serde(default = "default_quota_threshold_percent")]
    pub quota_threshold_percent: i16,
}

#[derive(Clone, Deserialize)]
pub struct CodexCredentialImportInput {
    pub label: String,
    #[serde(default = "default_enabled")]
    pub enabled: bool,
    #[serde(default)]
    pub proxy_id: Option<Uuid>,
    #[serde(default = "default_quota_threshold_percent")]
    pub quota_threshold_percent: i16,
    #[serde(default)]
    pub id_token: Option<String>,
    pub access_token: String,
    pub refresh_token: String,
    #[serde(default)]
    pub account_id: Option<String>,
    #[serde(default)]
    pub user_id: Option<String>,
}

#[derive(Clone, Deserialize)]
pub struct CodexCredentialExportInput {
    #[serde(default)]
    pub credential_ids: Vec<Uuid>,
    #[serde(default = "default_include_proxies")]
    pub include_proxies: bool,
}

#[derive(Clone, Serialize)]
pub struct CodexCredentialExportBundle {
    #[serde(rename = "type")]
    pub export_type: &'static str,
    pub version: u8,
    pub exported_at: DateTime<Utc>,
    pub proxies: Vec<CodexCredentialExportProxy>,
    pub credentials: Vec<CodexCredentialExportItem>,
}

#[derive(Clone, Serialize, FromRow)]
pub struct CodexCredentialExportProxy {
    pub proxy_key: Uuid,
    pub name: String,
    pub proxy_url: String,
    pub username: Option<String>,
    pub password: Option<String>,
    pub no_proxy_hosts: Vec<String>,
    pub enabled: bool,
}

#[derive(Clone, Serialize, FromRow)]
pub struct CodexCredentialExportItem {
    pub label: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub base_url: Option<String>,
    pub email: Option<String>,
    pub account_id: Option<String>,
    pub user_id: Option<String>,
    pub plan_type: Option<String>,
    pub is_fedramp: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub id_token: Option<String>,
    pub access_token: String,
    pub refresh_token: String,
    pub proxy_key: Option<Uuid>,
    pub quota_threshold_percent: i16,
    pub enabled: bool,
}

#[derive(Clone, Deserialize)]
pub struct CodexCredentialUpdateInput {
    pub label: String,
    pub enabled: bool,
    #[serde(default)]
    pub proxy_id: Option<Uuid>,
    pub quota_threshold_percent: i16,
}

#[derive(Clone, Deserialize)]
pub struct CodexCredentialBatchInput {
    pub items: Vec<CodexCredentialBatchTarget>,
    pub operation: CodexCredentialBatchOperation,
}

#[derive(Clone, Deserialize)]
pub struct CodexCredentialBatchTarget {
    pub id: Uuid,
    pub updated_at: DateTime<Utc>,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CodexCredentialBatchOperation {
    Enable,
    Disable,
    Delete,
}

#[derive(Clone)]
pub struct CodexCredentialCreate {
    pub label: String,
    pub enabled: bool,
    pub proxy_id: Option<Uuid>,
    pub quota_threshold_percent: i16,
    pub base_url: String,
    pub email: Option<String>,
    pub account_id: Option<String>,
    pub user_id: Option<String>,
    pub plan_type: Option<String>,
    pub is_fedramp: bool,
    pub id_token: String,
    pub access_token: String,
    pub refresh_token: String,
    pub access_token_expires_at: Option<DateTime<Utc>>,
    pub available_models: Vec<String>,
    pub quota: Option<CodexQuotaUpdate>,
}

#[derive(Clone, FromRow)]
pub struct CodexOauthFlowRecord {
    pub id: Uuid,
    pub actor_user_id: Uuid,
    pub label: String,
    pub proxy_id: Option<Uuid>,
    pub quota_threshold_percent: i16,
    pub state_hash: Vec<u8>,
    pub code_verifier: String,
    pub expires_at: DateTime<Utc>,
}

#[derive(Clone, FromRow)]
pub struct CodexCredentialRecord {
    pub plugin_id: String,
    /// Historical column name; this is the upstream credential UUID, not a channel.
    pub channel_id: Uuid,
    pub label: String,
    pub email: Option<String>,
    pub account_id: Option<String>,
    pub user_id: Option<String>,
    pub plan_type: Option<String>,
    pub is_fedramp: bool,
    pub id_token: String,
    pub access_token: String,
    pub refresh_token: String,
    pub access_token_expires_at: Option<DateTime<Utc>>,
    pub last_refreshed_at: DateTime<Utc>,
    pub refresh_generation: i64,
    pub reauth_required: bool,
    pub quota_threshold_percent: i16,
    pub runtime_status: String,
    pub quota_allowed: Option<bool>,
    pub quota_limit_reached: Option<bool>,
    pub primary_used_percent: Option<i32>,
    pub primary_window_seconds: Option<i32>,
    pub primary_reset_at: Option<DateTime<Utc>>,
    pub secondary_used_percent: Option<i32>,
    pub secondary_window_seconds: Option<i32>,
    pub secondary_reset_at: Option<DateTime<Utc>>,
    pub quota_reset_credits_available: Option<i64>,
    pub quota_checked_at: Option<DateTime<Utc>>,
    pub last_error_code: Option<String>,
    pub last_error_summary: Option<String>,
    pub proxy_id: Option<Uuid>,
    pub enabled: bool,
    pub available_models: Vec<String>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

#[derive(FromRow)]
pub(crate) struct OauthCredentialRuntimeRecord {
    pub channel_id: Uuid,
    pub plugin_id: String,
    pub account_id: Option<String>,
    pub is_fedramp: bool,
    pub access_token: String,
    pub access_token_expires_at: Option<DateTime<Utc>>,
    pub last_refreshed_at: DateTime<Utc>,
    pub refresh_generation: i64,
    pub reauth_required: bool,
    pub runtime_status: String,
    pub quota_checked_at: Option<DateTime<Utc>>,
    pub enabled: bool,
}

pub(crate) const LOAD_OAUTH_CREDENTIALS_SQL: &str =
    "SELECT channel_id,plugin_id,account_id,is_fedramp,access_token,access_token_expires_at, \
            last_refreshed_at,refresh_generation,reauth_required,runtime_status,quota_checked_at,enabled
     FROM codex_oauth_credentials WHERE deleted_at IS NULL ORDER BY channel_id";

impl std::fmt::Debug for CodexCredentialRecord {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("CodexCredentialRecord")
            .field("channel_id", &self.channel_id)
            .field("plugin_id", &self.plugin_id)
            .field("label", &self.label)
            .field("email", &self.email)
            .field("account_id", &self.account_id)
            .field("user_id", &self.user_id)
            .field("plan_type", &self.plan_type)
            .field("is_fedramp", &self.is_fedramp)
            .field("id_token", &"REDACTED")
            .field("access_token", &"REDACTED")
            .field("refresh_token", &"REDACTED")
            .field("access_token_expires_at", &self.access_token_expires_at)
            .field("last_refreshed_at", &self.last_refreshed_at)
            .field("refresh_generation", &self.refresh_generation)
            .field("reauth_required", &self.reauth_required)
            .field("quota_threshold_percent", &self.quota_threshold_percent)
            .field("runtime_status", &self.runtime_status)
            .field("quota_allowed", &self.quota_allowed)
            .field("quota_limit_reached", &self.quota_limit_reached)
            .field("primary_used_percent", &self.primary_used_percent)
            .field("secondary_used_percent", &self.secondary_used_percent)
            .field(
                "quota_reset_credits_available",
                &self.quota_reset_credits_available,
            )
            .field("quota_checked_at", &self.quota_checked_at)
            .field("last_error_code", &self.last_error_code)
            .field("last_error_summary", &self.last_error_summary)
            .field("proxy_id", &self.proxy_id)
            .field("enabled", &self.enabled)
            .field("available_models", &self.available_models)
            .field("created_at", &self.created_at)
            .field("updated_at", &self.updated_at)
            .finish()
    }
}

#[derive(Clone, Debug, Serialize, FromRow)]
pub struct CodexCredentialView {
    pub id: Uuid,
    pub channel_ids: Vec<Uuid>,
    pub label: String,
    pub email: Option<String>,
    pub account_id: Option<String>,
    pub user_id: Option<String>,
    pub plan_type: Option<String>,
    pub is_fedramp: bool,
    pub access_token_expires_at: Option<DateTime<Utc>>,
    pub last_refreshed_at: DateTime<Utc>,
    pub quota_threshold_percent: i16,
    pub runtime_status: String,
    pub quota_allowed: Option<bool>,
    pub quota_limit_reached: Option<bool>,
    pub primary_used_percent: Option<i32>,
    pub primary_window_seconds: Option<i32>,
    pub primary_reset_at: Option<DateTime<Utc>>,
    pub primary_window_cost_amount: Option<rust_decimal::Decimal>,
    pub secondary_used_percent: Option<i32>,
    pub secondary_window_seconds: Option<i32>,
    pub secondary_reset_at: Option<DateTime<Utc>>,
    pub secondary_window_cost_amount: Option<rust_decimal::Decimal>,
    pub quota_reset_credits_available: Option<i64>,
    pub quota_checked_at: Option<DateTime<Utc>>,
    pub last_error_code: Option<String>,
    pub last_error_summary: Option<String>,
    pub proxy_id: Option<Uuid>,
    pub enabled: bool,
    pub available_models: Vec<String>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

#[derive(Clone, Debug)]
pub struct CodexQuotaUpdate {
    pub allowed: bool,
    pub limit_reached: bool,
    pub primary_used_percent: Option<i32>,
    pub primary_window_seconds: Option<i32>,
    pub primary_reset_at: Option<DateTime<Utc>>,
    pub secondary_used_percent: Option<i32>,
    pub secondary_window_seconds: Option<i32>,
    pub secondary_reset_at: Option<DateTime<Utc>>,
    pub reset_credits_available: Option<i64>,
    pub checked_at: DateTime<Utc>,
}

#[derive(Clone, Debug, Serialize, FromRow)]
pub struct CodexQuotaWindowPeriodView {
    pub id: Uuid,
    pub credential_id: Uuid,
    pub window_kind: String,
    pub window_seconds: i32,
    pub started_at: DateTime<Utc>,
    pub scheduled_reset_at: DateTime<Utc>,
    pub ended_at: Option<DateTime<Utc>>,
    pub reset_reason: Option<String>,
    pub initial_used_percent: i32,
    pub last_used_percent: i32,
    pub first_observed_at: DateTime<Utc>,
    pub last_observed_at: DateTime<Utc>,
    pub cost_amount: rust_decimal::Decimal,
}

#[derive(Clone, Debug, Serialize)]
pub struct CodexQuotaWindowHistory {
    pub credential_id: Uuid,
    pub periods: Vec<CodexQuotaWindowPeriodView>,
}

#[derive(Clone, Debug, Serialize, FromRow)]
pub struct SelfCodexQuotaCredentialView {
    pub id: Uuid,
    pub name: String,
    pub channel_ids: Vec<Uuid>,
    pub plan_type: Option<String>,
    pub primary_used_percent: Option<i32>,
    pub primary_window_seconds: Option<i32>,
    pub primary_reset_at: Option<DateTime<Utc>>,
    pub primary_window_cost_amount: Option<rust_decimal::Decimal>,
    pub secondary_used_percent: Option<i32>,
    pub secondary_window_seconds: Option<i32>,
    pub secondary_reset_at: Option<DateTime<Utc>>,
    pub secondary_window_cost_amount: Option<rust_decimal::Decimal>,
    pub quota_checked_at: Option<DateTime<Utc>>,
}

#[derive(Clone, Debug, Serialize, FromRow)]
pub struct SelfCodexQuotaWindowPeriodView {
    pub window_kind: String,
    pub window_seconds: i32,
    pub started_at: DateTime<Utc>,
    pub scheduled_reset_at: DateTime<Utc>,
    pub ended_at: Option<DateTime<Utc>>,
    pub reset_reason: Option<String>,
    pub initial_used_percent: i32,
    pub last_used_percent: i32,
    pub first_observed_at: DateTime<Utc>,
    pub last_observed_at: DateTime<Utc>,
    pub cost_amount: rust_decimal::Decimal,
}

#[derive(Clone, Debug, Serialize)]
pub struct SelfCodexQuotaWindowHistory {
    pub credential_id: Uuid,
    pub name: String,
    pub channel_ids: Vec<Uuid>,
    pub plan_type: Option<String>,
    pub periods: Vec<SelfCodexQuotaWindowPeriodView>,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum CodexQuotaResetOutcome {
    Reset,
    NothingToReset,
    NoCredit,
    AlreadyRedeemed,
}

impl CodexQuotaResetOutcome {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Reset => "reset",
            Self::NothingToReset => "nothing_to_reset",
            Self::NoCredit => "no_credit",
            Self::AlreadyRedeemed => "already_redeemed",
        }
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum CodexQuotaWindowKind {
    Primary,
    Secondary,
}

impl CodexQuotaWindowKind {
    const ALL: [Self; 2] = [Self::Primary, Self::Secondary];

    const fn as_str(self) -> &'static str {
        match self {
            Self::Primary => "primary",
            Self::Secondary => "secondary",
        }
    }
}

#[derive(Clone, FromRow)]
struct CurrentCodexQuotaWindowPeriod {
    id: Uuid,
    window_seconds: i32,
    started_at: DateTime<Utc>,
    scheduled_reset_at: DateTime<Utc>,
    initial_used_percent: i32,
    last_used_percent: i32,
    last_observed_at: DateTime<Utc>,
}

#[derive(Clone, Copy)]
struct ObservedCodexQuotaWindow {
    used_percent: i32,
    window_seconds: i32,
    reset_at: DateTime<Utc>,
}

const CODEX_CURRENT_WINDOW_COSTS_LATERAL: &str = "\
LEFT JOIN LATERAL ( \
    SELECT \
        CASE WHEN count(period.id) FILTER ( \
            WHERE period.window_kind='primary' \
        )>0 THEN COALESCE(sum(log.cost_amount) FILTER ( \
            WHERE period.window_kind='primary' \
        ),0) END AS primary_window_cost_amount, \
        CASE WHEN count(period.id) FILTER ( \
            WHERE period.window_kind='secondary' \
        )>0 THEN COALESCE(sum(log.cost_amount) FILTER ( \
            WHERE period.window_kind='secondary' \
        ),0) END AS secondary_window_cost_amount \
    FROM codex_quota_window_periods AS period \
    LEFT JOIN request_metering_facts AS log \
      ON log.upstream_credential_id=period.credential_id \
     AND log.cost_amount IS NOT NULL \
     AND log.started_at>=period.started_at \
     AND log.started_at<LEAST(now(),period.scheduled_reset_at) \
    WHERE period.credential_id=credential.channel_id \
      AND period.ended_at IS NULL \
) AS window_costs ON true";

#[derive(Clone)]
pub struct CodexTokenRefreshUpdate {
    pub expected_generation: i64,
    pub id_token: Option<String>,
    pub access_token: Option<String>,
    pub refresh_token: Option<String>,
    pub email: Option<String>,
    pub account_id: Option<String>,
    pub user_id: Option<String>,
    pub plan_type: Option<String>,
    pub is_fedramp: Option<bool>,
    pub access_token_expires_at: Option<DateTime<Utc>>,
    pub refreshed_at: DateTime<Utc>,
}

impl PostgresControlPlaneRepository {
    pub async fn oauth_credentials(
        &self,
        plugin_id: &str,
    ) -> Result<Vec<CodexCredentialView>, RepositoryError> {
        sqlx::query_as::<_, CodexCredentialView>(sqlx::AssertSqlSafe(credential_view_select(
            "WHERE credential.plugin_id=$1 AND credential.deleted_at IS NULL \
             ORDER BY credential.label,credential.channel_id",
        )))
        .bind(plugin_id)
        .fetch_all(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub async fn oauth_credential_view(
        &self,
        plugin_id: &str,
        channel_id: Uuid,
    ) -> Result<Option<CodexCredentialView>, RepositoryError> {
        sqlx::query_as::<_, CodexCredentialView>(sqlx::AssertSqlSafe(credential_view_select(
            "WHERE credential.channel_id=$1 AND credential.plugin_id=$2 AND credential.deleted_at IS NULL",
        )))
        .bind(channel_id)
        .bind(plugin_id)
        .fetch_optional(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub async fn codex_quota_window_history(
        &self,
        channel_id: Uuid,
        limit_per_window: i64,
    ) -> Result<CodexQuotaWindowHistory, RepositoryError> {
        if !(1..=500).contains(&limit_per_window) {
            return Err(RepositoryError::Validation);
        }
        let exists = sqlx::query_scalar::<_, bool>(
            "SELECT EXISTS( \
                 SELECT 1 FROM codex_oauth_credentials \
                 WHERE channel_id=$1 AND plugin_id='codex' AND deleted_at IS NULL \
             )",
        )
        .bind(channel_id)
        .fetch_one(&self.pool)
        .await?;
        if !exists {
            return Err(RepositoryError::NotFound);
        }
        let periods = sqlx::query_as::<_, CodexQuotaWindowPeriodView>(
            "WITH ranked AS ( \
                 SELECT id,credential_id,window_kind,window_seconds,started_at, \
                        scheduled_reset_at,ended_at,reset_reason,initial_used_percent, \
                        last_used_percent,first_observed_at,last_observed_at, \
                        row_number() OVER ( \
                            PARTITION BY window_kind \
                            ORDER BY started_at DESC,id DESC \
                        ) AS window_rank \
                 FROM codex_quota_window_periods \
                 WHERE credential_id=$1 \
                   AND ( \
                       reset_reason IS DISTINCT FROM 'openai_official' \
                       OR initial_used_percent<>0 \
                       OR last_used_percent<>0 \
                   ) \
             ) \
             SELECT id,credential_id,window_kind,window_seconds,started_at, \
                    scheduled_reset_at,ended_at,reset_reason,initial_used_percent, \
                    last_used_percent,first_observed_at,last_observed_at, \
                    COALESCE(cost.cost_amount,0) AS cost_amount \
             FROM ranked AS period \
             LEFT JOIN LATERAL ( \
                 SELECT sum(log.cost_amount) AS cost_amount \
                 FROM request_metering_facts AS log \
                 WHERE log.upstream_credential_id=period.credential_id \
                   AND log.cost_amount IS NOT NULL \
                   AND log.started_at>=period.started_at \
                   AND log.started_at<COALESCE( \
                       period.ended_at, \
                       LEAST(now(),period.scheduled_reset_at) \
                   ) \
             ) AS cost ON true \
             WHERE window_rank <= $2 \
             ORDER BY window_kind,started_at DESC,id DESC",
        )
        .bind(channel_id)
        .bind(limit_per_window)
        .fetch_all(&self.pool)
        .await?;
        Ok(CodexQuotaWindowHistory {
            credential_id: channel_id,
            periods,
        })
    }

    pub async fn self_codex_quota_credentials(
        &self,
        user_id: Uuid,
    ) -> Result<Vec<SelfCodexQuotaCredentialView>, RepositoryError> {
        sqlx::query_as::<_, SelfCodexQuotaCredentialView>(sqlx::AssertSqlSafe(
            self_credential_view_select(
                "WHERE console_user.id=$1 \
             AND console_user.status='active' \
             AND console_user.deleted_at IS NULL \
             AND credential.plugin_id='codex' AND credential.deleted_at IS NULL \
             ORDER BY credential.channel_id",
            ),
        ))
        .bind(user_id)
        .fetch_all(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub async fn self_codex_quota_window_history(
        &self,
        user_id: Uuid,
        channel_id: Uuid,
        limit_per_window: i64,
    ) -> Result<SelfCodexQuotaWindowHistory, RepositoryError> {
        if !(1..=500).contains(&limit_per_window) {
            return Err(RepositoryError::Validation);
        }
        let credential = sqlx::query_as::<_, SelfCodexQuotaCredentialView>(sqlx::AssertSqlSafe(
            self_credential_view_select(
                "WHERE console_user.id=$1 \
                 AND console_user.status='active' \
                 AND console_user.deleted_at IS NULL \
                 AND credential.channel_id=$2 \
                 AND credential.plugin_id='codex' AND credential.deleted_at IS NULL",
            ),
        ))
        .bind(user_id)
        .bind(channel_id)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(RepositoryError::NotFound)?;
        let periods = sqlx::query_as::<_, SelfCodexQuotaWindowPeriodView>(
            "WITH ranked AS ( \
                 SELECT period.credential_id,period.window_kind,period.window_seconds,period.started_at, \
                        period.scheduled_reset_at,period.ended_at,period.reset_reason, \
                        period.initial_used_percent,period.last_used_percent, \
                        period.first_observed_at,period.last_observed_at, \
                        row_number() OVER ( \
                            PARTITION BY period.window_kind \
                            ORDER BY period.started_at DESC,period.id DESC \
                        ) AS window_rank \
                 FROM codex_quota_window_periods AS period \
                 JOIN codex_oauth_credentials AS credential \
                   ON credential.channel_id=period.credential_id \
                  AND credential.plugin_id='codex' AND credential.deleted_at IS NULL \
                 WHERE credential.channel_id=$2 \
                   AND EXISTS(SELECT 1 FROM upstream_channels ch \
                       JOIN user_group_codex_quota_visibility visibility ON visibility.channel_group_id=ch.group_id \
                       JOIN users console_user ON console_user.user_group_id=visibility.user_group_id \
                       WHERE ch.credential_id=credential.channel_id AND ch.deleted_at IS NULL \
                         AND console_user.id=$1 AND console_user.status='active' AND console_user.deleted_at IS NULL) \
                   AND ( \
                       period.reset_reason IS DISTINCT FROM 'openai_official' \
                       OR period.initial_used_percent<>0 \
                       OR period.last_used_percent<>0 \
                   ) \
             ) \
             SELECT window_kind,window_seconds,started_at,scheduled_reset_at, \
                    ended_at,reset_reason,initial_used_percent,last_used_percent, \
                    first_observed_at,last_observed_at, \
                    COALESCE(cost.cost_amount,0) AS cost_amount \
             FROM ranked AS period \
             LEFT JOIN LATERAL ( \
                 SELECT sum(log.cost_amount) AS cost_amount \
                 FROM request_metering_facts AS log \
                 WHERE log.upstream_credential_id=period.credential_id \
                   AND log.cost_amount IS NOT NULL \
                   AND log.started_at>=period.started_at \
                   AND log.started_at<COALESCE( \
                       period.ended_at, \
                       LEAST(now(),period.scheduled_reset_at) \
                   ) \
             ) AS cost ON true \
             WHERE window_rank <= $3 \
             ORDER BY window_kind,started_at DESC",
        )
        .bind(user_id)
        .bind(channel_id)
        .bind(limit_per_window)
        .fetch_all(&self.pool)
        .await?;
        Ok(SelfCodexQuotaWindowHistory {
            credential_id: credential.id,
            name: credential.name,
            channel_ids: credential.channel_ids,
            plan_type: credential.plan_type,
            periods,
        })
    }

    pub async fn codex_credential(
        &self,
        channel_id: Uuid,
    ) -> Result<Option<CodexCredentialRecord>, RepositoryError> {
        sqlx::query_as::<_, CodexCredentialRecord>(sqlx::AssertSqlSafe(credential_select(
            "WHERE c.channel_id=$1 AND c.plugin_id='codex' AND c.deleted_at IS NULL",
        )))
        .bind(channel_id)
        .fetch_optional(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub(super) async fn oauth_credential_for_update(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        plugin_id: &str,
        channel_id: Uuid,
    ) -> Result<Option<CodexCredentialRecord>, RepositoryError> {
        sqlx::query_as::<_, CodexCredentialRecord>(sqlx::AssertSqlSafe(credential_select(
            "WHERE c.channel_id=$1 AND c.plugin_id=$2 AND c.deleted_at IS NULL FOR UPDATE OF c",
        )))
        .bind(channel_id)
        .bind(plugin_id)
        .fetch_optional(&mut **transaction)
        .await
        .map_err(RepositoryError::from)
    }

    pub async fn load_codex_credentials(
        &self,
    ) -> Result<Vec<CodexCredentialRecord>, RepositoryError> {
        sqlx::query_as::<_, CodexCredentialRecord>(sqlx::AssertSqlSafe(credential_select(
            "WHERE c.plugin_id='codex' AND c.deleted_at IS NULL ORDER BY c.channel_id",
        )))
        .fetch_all(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub(crate) async fn load_oauth_credentials(
        &self,
    ) -> Result<Vec<OauthCredentialRuntimeRecord>, RepositoryError> {
        sqlx::query_as(LOAD_OAUTH_CREDENTIALS_SQL)
            .fetch_all(&self.pool)
            .await
            .map_err(RepositoryError::from)
    }

    pub async fn export_oauth_credentials(
        &self,
        plugin_id: &str,
        input: CodexCredentialExportInput,
    ) -> Result<CodexCredentialExportBundle, RepositoryError> {
        const MAX_SELECTED_CREDENTIALS: usize = 1_000;

        if input.credential_ids.len() > MAX_SELECTED_CREDENTIALS {
            return Err(RepositoryError::Validation);
        }
        let selected_ids = input
            .credential_ids
            .iter()
            .copied()
            .collect::<BTreeSet<_>>();
        if selected_ids.len() != input.credential_ids.len() {
            return Err(RepositoryError::Validation);
        }

        let selected_ids = selected_ids.into_iter().collect::<Vec<_>>();
        let credentials = sqlx::query_as::<_, CodexCredentialExportItem>(
            "SELECT c.label,c.email,c.account_id,c.user_id,c.plan_type,c.is_fedramp,
                    CASE WHEN c.plugin_id='codex' THEN c.id_token ELSE NULLIF(c.id_token, '') END AS id_token,
                    c.access_token,c.refresh_token,c.quota_threshold_percent,c.enabled,
                    CASE WHEN $3 THEN c.proxy_id END AS proxy_key,
                    CASE WHEN c.plugin_id<>'codex' THEN u.allowed_base_urls->>0 END AS base_url
             FROM codex_oauth_credentials c JOIN upstream_credentials u ON u.id=c.channel_id
             WHERE (cardinality($1::uuid[])=0 OR c.channel_id=ANY($1))
               AND c.plugin_id=$2 AND c.deleted_at IS NULL ORDER BY c.label,c.channel_id",
        )
        .bind(&selected_ids)
        .bind(plugin_id)
        .bind(input.include_proxies)
        .fetch_all(&self.pool)
        .await?;
        if !selected_ids.is_empty() && credentials.len() != selected_ids.len() {
            return Err(RepositoryError::NotFound);
        }
        let proxy_ids = credentials
            .iter()
            .filter_map(|record| record.proxy_key)
            .collect::<BTreeSet<_>>();
        let proxies = if input.include_proxies && !proxy_ids.is_empty() {
            let proxy_ids = proxy_ids.into_iter().collect::<Vec<_>>();
            sqlx::query_as::<_, CodexCredentialExportProxy>(
                "SELECT id AS proxy_key,name,proxy_url,username,password,no_proxy_hosts,enabled \
                 FROM proxies WHERE id=ANY($1) ORDER BY name,id",
            )
            .bind(&proxy_ids)
            .fetch_all(&self.pool)
            .await?
        } else {
            Vec::new()
        };
        Ok(CodexCredentialExportBundle {
            export_type: if plugin_id == "codex" {
                "ai-gateway-codex-credentials"
            } else {
                "ai-gateway-oauth-credentials"
            },
            version: 3,
            exported_at: Utc::now(),
            proxies,
            credentials,
        })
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
        oauth_connector_kind(plugin_id)?;
        validate_credential_settings(&input.label, input.quota_threshold_percent)?;
        let mut transaction = self.pool.begin().await?;
        validate_codex_proxy(&mut transaction, input.proxy_id).await?;
        let id = Uuid::new_v4();
        let flow = sqlx::query_as::<_, CodexOauthFlowRecord>(
            "INSERT INTO codex_oauth_flows \
             (id,actor_user_id,label,proxy_id,quota_threshold_percent, \
              state_hash,code_verifier,expires_at,plugin_id) \
             VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) \
             RETURNING id,actor_user_id,label,proxy_id, \
                       quota_threshold_percent,state_hash,code_verifier,expires_at",
        )
        .bind(id)
        .bind(actor_user_id)
        .bind(input.label.trim())
        .bind(input.proxy_id)
        .bind(input.quota_threshold_percent)
        .bind(state_hash)
        .bind(code_verifier)
        .bind(expires_at)
        .bind(plugin_id)
        .fetch_one(&mut *transaction)
        .await?;
        transaction.commit().await?;
        Ok(flow)
    }

    pub async fn oauth_flow(
        &self,
        plugin_id: &str,
        id: Uuid,
        actor_user_id: Uuid,
    ) -> Result<Option<CodexOauthFlowRecord>, RepositoryError> {
        sqlx::query_as::<_, CodexOauthFlowRecord>(
            "SELECT id,actor_user_id,label,proxy_id, \
                    quota_threshold_percent,state_hash,code_verifier,expires_at \
             FROM codex_oauth_flows \
             WHERE id=$1 AND actor_user_id=$2 AND plugin_id=$3 AND completed_at IS NULL AND expires_at>now()",
        )
        .bind(id)
        .bind(actor_user_id)
        .bind(plugin_id)
        .fetch_optional(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub(super) async fn insert_codex_credential(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        actor: Uuid,
        plugin_id: &str,
        input: CodexCredentialCreate,
        oauth_flow_id: Option<Uuid>,
    ) -> Result<MutationResult, RepositoryError> {
        validate_credential_settings(&input.label, input.quota_threshold_percent)?;
        validate_codex_proxy(transaction, input.proxy_id).await?;
        let target = validate_oauth_credential_create(plugin_id, &input)?;
        let existing_channel_id = existing_codex_channel_id(
            transaction,
            plugin_id,
            input.account_id.as_deref(),
            input.user_id.as_deref(),
            input.email.as_deref(),
        )
        .await?;
        if let Some(flow_id) = oauth_flow_id {
            let updated = sqlx::query(
                "UPDATE codex_oauth_flows SET completed_at=now() \
                 WHERE id=$1 AND plugin_id=$2 AND actor_user_id=$3 \
                 AND completed_at IS NULL AND expires_at>now()",
            )
            .bind(flow_id)
            .bind(plugin_id)
            .bind(actor)
            .execute(&mut **transaction)
            .await?;
            if updated.rows_affected() != 1 {
                return Err(RepositoryError::Conflict);
            }
        }

        if let Some(channel_id) = existing_channel_id {
            let before = codex_credential_audit(transaction, plugin_id, channel_id).await?;
            super::upstream_credentials::codex::pg_check_target(transaction, channel_id, &target)
                .await?;
            let existing_quota_checked_at = sqlx::query_scalar::<_, Option<DateTime<Utc>>>(
                "SELECT quota_checked_at FROM codex_oauth_credentials WHERE channel_id=$1",
            )
            .bind(channel_id)
            .fetch_one(&mut **transaction)
            .await?;
            super::upstream_credentials::codex::pg_reconfigure(
                transaction,
                plugin_id,
                channel_id,
                &input.label,
                input.proxy_id,
            )
            .await?;
            super::upstream_credentials::codex::pg_update_credential_lifecycle(
                transaction,
                plugin_id,
                channel_id,
                input.enabled,
                true,
            )
            .await?;

            let quota = input.quota.as_ref().filter(|quota| {
                existing_quota_checked_at.is_none_or(|checked_at| quota.checked_at >= checked_at)
            });
            let has_quota = quota.is_some();
            let updated_at = sqlx::query_scalar::<_, DateTime<Utc>>(
                "UPDATE codex_oauth_credentials SET \
                 label=$2,email=$3,plan_type=$4,is_fedramp=$5,id_token=$6,access_token=$7, \
                 refresh_token=$8,access_token_expires_at=$9,last_refreshed_at=$10, \
                 refresh_generation=refresh_generation+1,reauth_required=false,enabled=$12, \
                 quota_threshold_percent=$11,runtime_status=CASE \
                     WHEN NOT $12 THEN 'disabled' \
                     WHEN $13 THEN CASE \
                         WHEN NOT $14 OR $15 THEN 'unavailable' \
                         WHEN GREATEST(COALESCE($16,0),COALESCE($19,0)) >= $11 \
                             THEN 'draining' \
                         ELSE 'active' END \
                     WHEN quota_allowed=false OR quota_limit_reached=true THEN 'unavailable' \
                     WHEN GREATEST(COALESCE(primary_used_percent,0), \
                                   COALESCE(secondary_used_percent,0)) >= $11 \
                         THEN 'draining' \
                     ELSE 'active' END, \
                 quota_allowed=CASE WHEN $13 THEN $14 ELSE quota_allowed END, \
                 quota_limit_reached=CASE WHEN $13 THEN $15 ELSE quota_limit_reached END, \
                 primary_used_percent=CASE WHEN $13 THEN $16 ELSE primary_used_percent END, \
                 primary_window_seconds=CASE WHEN $13 THEN $17 ELSE primary_window_seconds END, \
                 primary_reset_at=CASE WHEN $13 THEN $18 ELSE primary_reset_at END, \
                 secondary_used_percent=CASE WHEN $13 THEN $19 ELSE secondary_used_percent END, \
                 secondary_window_seconds=CASE WHEN $13 THEN $20 ELSE secondary_window_seconds END, \
                 secondary_reset_at=CASE WHEN $13 THEN $21 ELSE secondary_reset_at END, \
                 quota_checked_at=CASE WHEN $13 THEN $22 ELSE quota_checked_at END, \
                 quota_reset_credits_available=CASE \
                     WHEN $13 THEN $23 ELSE quota_reset_credits_available END, \
                 last_error_code=NULL,last_error_summary=NULL, \
                 user_id=COALESCE($24,user_id),available_models=$25 \
                 WHERE channel_id=$1 AND deleted_at IS NULL \
                 RETURNING updated_at",
            )
            .bind(channel_id)
            .bind(input.label.trim())
            .bind(input.email)
            .bind(input.plan_type)
            .bind(input.is_fedramp)
            .bind(input.id_token)
            .bind(input.access_token)
            .bind(input.refresh_token)
            .bind(input.access_token_expires_at)
            .bind(Utc::now())
            .bind(input.quota_threshold_percent)
            .bind(input.enabled)
            .bind(has_quota)
            .bind(quota.map(|quota| quota.allowed))
            .bind(quota.map(|quota| quota.limit_reached))
            .bind(quota.and_then(|quota| quota.primary_used_percent))
            .bind(quota.and_then(|quota| quota.primary_window_seconds))
            .bind(quota.and_then(|quota| quota.primary_reset_at))
            .bind(quota.and_then(|quota| quota.secondary_used_percent))
            .bind(quota.and_then(|quota| quota.secondary_window_seconds))
            .bind(quota.and_then(|quota| quota.secondary_reset_at))
            .bind(quota.map(|quota| quota.checked_at))
            .bind(quota.and_then(|quota| quota.reset_credits_available))
            .bind(input.user_id)
            .bind(sqlx::types::Json(&input.available_models))
            .fetch_one(&mut **transaction)
            .await?;
            if let Some(quota) = quota {
                reconcile_codex_quota_windows(transaction, channel_id, quota).await?;
            }

            return Ok(MutationResult {
                id: channel_id,
                object_type: oauth_credential_object_type(plugin_id),
                action: "update",
                before_redacted: before,
                after_redacted: codex_credential_audit(transaction, plugin_id, channel_id).await?,
                created_secret: None,
                reason: None,
                updated_at,
                correlation_id: None,
            });
        }

        let channel_id = Uuid::new_v4();
        super::upstream_credentials::codex::pg_create(
            transaction,
            super::upstream_credentials::codex::OauthIdentityCreate {
                plugin_id,
                credential_id: channel_id,
                label: input.label.trim(),
                target: &target,
                enabled: input.enabled,
            },
        )
        .await?;

        let quota = input.quota.as_ref();
        let runtime_status = if input.enabled {
            quota.map_or("active", |quota| {
                runtime_status_for_quota(quota, input.quota_threshold_percent)
            })
        } else {
            "disabled"
        };
        let updated_at = sqlx::query_scalar::<_, DateTime<Utc>>(
            "INSERT INTO codex_oauth_credentials \
             (channel_id,proxy_id,available_models,label,email,account_id,user_id,plan_type,is_fedramp,id_token, \
              access_token,refresh_token,access_token_expires_at,last_refreshed_at, \
              enabled,quota_threshold_percent,runtime_status,quota_allowed,quota_limit_reached, \
              primary_used_percent,primary_window_seconds,primary_reset_at, \
              secondary_used_percent,secondary_window_seconds,secondary_reset_at, \
              quota_reset_credits_available,quota_checked_at,plugin_id) \
             VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28) \
             RETURNING updated_at",
        )
        .bind(channel_id)
        .bind(input.proxy_id)
        .bind(sqlx::types::Json(&input.available_models))
        .bind(input.label.trim())
        .bind(input.email)
        .bind(input.account_id)
        .bind(input.user_id)
        .bind(input.plan_type)
        .bind(input.is_fedramp)
        .bind(input.id_token)
        .bind(input.access_token)
        .bind(input.refresh_token)
        .bind(input.access_token_expires_at)
        .bind(Utc::now())
        .bind(input.enabled)
        .bind(input.quota_threshold_percent)
        .bind(runtime_status)
        .bind(quota.map(|quota| quota.allowed))
        .bind(quota.map(|quota| quota.limit_reached))
        .bind(quota.and_then(|quota| quota.primary_used_percent))
        .bind(quota.and_then(|quota| quota.primary_window_seconds))
        .bind(quota.and_then(|quota| quota.primary_reset_at))
        .bind(quota.and_then(|quota| quota.secondary_used_percent))
        .bind(quota.and_then(|quota| quota.secondary_window_seconds))
        .bind(quota.and_then(|quota| quota.secondary_reset_at))
        .bind(quota.and_then(|quota| quota.reset_credits_available))
        .bind(quota.map(|quota| quota.checked_at))
        .bind(plugin_id)
        .fetch_one(&mut **transaction)
        .await?;
        if let Some(quota) = quota {
            reconcile_codex_quota_windows(transaction, channel_id, quota).await?;
        }

        Ok(MutationResult {
            id: channel_id,
            object_type: oauth_credential_object_type(plugin_id),
            action: "create",
            before_redacted: json!({}),
            after_redacted: codex_credential_audit(transaction, plugin_id, channel_id).await?,
            created_secret: None,
            reason: None,
            updated_at,
            correlation_id: None,
        })
    }

    pub(super) async fn update_codex_credential(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        plugin_id: &str,
        channel_id: Uuid,
        input: CodexCredentialUpdateInput,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<MutationResult, RepositoryError> {
        validate_credential_settings(&input.label, input.quota_threshold_percent)?;
        let before = codex_credential_audit(transaction, plugin_id, channel_id).await?;
        validate_codex_proxy(transaction, input.proxy_id).await?;
        let updated_at = sqlx::query_scalar::<_, DateTime<Utc>>(
            "UPDATE codex_oauth_credentials \
             SET label=$2,quota_threshold_percent=$3,enabled=$4,runtime_status=CASE \
                 WHEN NOT $4 THEN 'disabled' \
                 WHEN reauth_required THEN 'unavailable' \
                 WHEN quota_allowed=false OR quota_limit_reached=true THEN 'unavailable' \
                 WHEN GREATEST(COALESCE(primary_used_percent,0), \
                               COALESCE(secondary_used_percent,0)) >= $3 \
                     THEN 'draining' \
                 ELSE 'active' END \
             WHERE channel_id=$1 AND updated_at=$5 AND deleted_at IS NULL \
             RETURNING updated_at",
        )
        .bind(channel_id)
        .bind(input.label.trim())
        .bind(input.quota_threshold_percent)
        .bind(input.enabled)
        .bind(expected_updated_at)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?;
        super::upstream_credentials::codex::pg_reconfigure(
            transaction,
            plugin_id,
            channel_id,
            &input.label,
            input.proxy_id,
        )
        .await?;
        super::upstream_credentials::codex::pg_update_credential_lifecycle(
            transaction,
            plugin_id,
            channel_id,
            input.enabled,
            false,
        )
        .await?;

        Ok(MutationResult {
            id: channel_id,
            object_type: oauth_credential_object_type(plugin_id),
            action: "update",
            before_redacted: before,
            after_redacted: codex_credential_audit(transaction, plugin_id, channel_id).await?,
            created_secret: None,
            reason: None,
            updated_at,
            correlation_id: None,
        })
    }

    pub(super) async fn delete_codex_credential(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        plugin_id: &str,
        channel_id: Uuid,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<MutationResult, RepositoryError> {
        delete_codex_credential(transaction, plugin_id, channel_id, expected_updated_at).await
    }

    pub(super) async fn update_codex_credentials_batch(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        plugin_id: &str,
        input: CodexCredentialBatchInput,
    ) -> Result<Vec<MutationResult>, RepositoryError> {
        const MAX_BATCH_SIZE: usize = 100;

        if input.items.is_empty() || input.items.len() > MAX_BATCH_SIZE {
            return Err(RepositoryError::Validation);
        }
        let mut ids = HashSet::with_capacity(input.items.len());
        if input.items.iter().any(|item| !ids.insert(item.id)) {
            return Err(RepositoryError::Validation);
        }

        let mut results = Vec::with_capacity(input.items.len());
        for item in input.items {
            let result = match input.operation {
                CodexCredentialBatchOperation::Enable => {
                    set_codex_credential_enabled(
                        transaction,
                        plugin_id,
                        item.id,
                        item.updated_at,
                        true,
                    )
                    .await?
                }
                CodexCredentialBatchOperation::Disable => {
                    set_codex_credential_enabled(
                        transaction,
                        plugin_id,
                        item.id,
                        item.updated_at,
                        false,
                    )
                    .await?
                }
                CodexCredentialBatchOperation::Delete => {
                    delete_codex_credential(transaction, plugin_id, item.id, item.updated_at)
                        .await?
                }
            };
            results.push(result);
        }
        Ok(results)
    }

    pub(super) async fn persist_codex_token_refresh_transaction(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        channel_id: Uuid,
        update: CodexTokenRefreshUpdate,
    ) -> Result<bool, RepositoryError> {
        let updated = sqlx::query(
            "UPDATE codex_oauth_credentials SET \
             id_token=COALESCE($3,id_token),access_token=COALESCE($4,access_token), \
             refresh_token=COALESCE($5,refresh_token),email=COALESCE($6,email), \
             account_id=COALESCE($7,account_id),plan_type=COALESCE($8,plan_type), \
             is_fedramp=COALESCE($9,is_fedramp),access_token_expires_at=$10, \
             last_refreshed_at=$11,refresh_generation=refresh_generation+1, \
             user_id=COALESCE($12,user_id), \
             reauth_required=false, \
             runtime_status=CASE \
                 WHEN NOT enabled THEN 'disabled' \
                 WHEN quota_allowed=false OR quota_limit_reached=true THEN 'unavailable' \
                 WHEN GREATEST(COALESCE(primary_used_percent,0), \
                               COALESCE(secondary_used_percent,0)) >= quota_threshold_percent \
                     THEN 'draining' \
                 ELSE 'active' END, \
             last_error_code=NULL,last_error_summary=NULL \
             WHERE channel_id=$1 AND refresh_generation=$2 AND deleted_at IS NULL",
        )
        .bind(channel_id)
        .bind(update.expected_generation)
        .bind(update.id_token)
        .bind(update.access_token)
        .bind(update.refresh_token)
        .bind(update.email)
        .bind(update.account_id)
        .bind(update.plan_type)
        .bind(update.is_fedramp)
        .bind(update.access_token_expires_at)
        .bind(update.refreshed_at)
        .bind(update.user_id)
        .execute(&mut **transaction)
        .await?;
        Ok(updated.rows_affected() == 1)
    }

    pub async fn persist_codex_quota(
        &self,
        channel_id: Uuid,
        quota: CodexQuotaUpdate,
    ) -> Result<(), RepositoryError> {
        let mut transaction = self.pool.begin().await?;
        let locked = sqlx::query_scalar::<_, Uuid>(
            "SELECT channel_id FROM codex_oauth_credentials \
             WHERE channel_id=$1 AND plugin_id='codex' AND deleted_at IS NULL FOR UPDATE",
        )
        .bind(channel_id)
        .fetch_optional(&mut *transaction)
        .await?;
        if locked.is_none() {
            return Err(RepositoryError::NotFound);
        }
        reconcile_codex_quota_windows(&mut transaction, channel_id, &quota).await?;
        sqlx::query(
            "UPDATE codex_oauth_credentials SET \
             runtime_status=CASE \
                 WHEN NOT enabled THEN 'disabled' \
                 WHEN reauth_required THEN 'unavailable' \
                 WHEN NOT $2 OR $3 THEN 'unavailable' \
                 WHEN GREATEST(COALESCE($4,0),COALESCE($7,0)) >= quota_threshold_percent \
                     THEN 'draining' \
                 ELSE 'active' END, \
             quota_allowed=$2,quota_limit_reached=$3, \
             primary_used_percent=$4,primary_window_seconds=$5,primary_reset_at=$6, \
             secondary_used_percent=$7,secondary_window_seconds=$8,secondary_reset_at=$9, \
             quota_checked_at=$10,quota_reset_credits_available=$11, \
             last_error_code=CASE WHEN reauth_required THEN last_error_code ELSE NULL END, \
             last_error_summary=CASE WHEN reauth_required THEN last_error_summary ELSE NULL END \
             WHERE channel_id=$1 AND plugin_id='codex' AND deleted_at IS NULL \
               AND (quota_checked_at IS NULL OR quota_checked_at <= $10)",
        )
        .bind(channel_id)
        .bind(quota.allowed)
        .bind(quota.limit_reached)
        .bind(quota.primary_used_percent)
        .bind(quota.primary_window_seconds)
        .bind(quota.primary_reset_at)
        .bind(quota.secondary_used_percent)
        .bind(quota.secondary_window_seconds)
        .bind(quota.secondary_reset_at)
        .bind(quota.checked_at)
        .bind(quota.reset_credits_available)
        .execute(&mut *transaction)
        .await?;
        transaction.commit().await?;
        Ok(())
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
        if !(0..=2).contains(&windows_reset) {
            return Err(RepositoryError::Validation);
        }
        let mut transaction = self.begin_serializable().await?;
        let reset_credits_available = sqlx::query_scalar::<_, Option<i64>>(
            "SELECT quota_reset_credits_available \
             FROM codex_oauth_credentials \
             WHERE channel_id=$1 AND plugin_id='codex' AND deleted_at IS NULL FOR UPDATE",
        )
        .bind(channel_id)
        .fetch_optional(&mut *transaction)
        .await?
        .ok_or(RepositoryError::NotFound)?;
        let correlation_id = self
            .record_codex_quota_reset_transaction(
                &mut transaction,
                actor_user_id,
                channel_id,
                event_id,
                requested_at,
                outcome,
                windows_reset,
                reset_credits_available,
            )
            .await?;
        transaction.commit().await?;
        Ok(correlation_id)
    }

    #[allow(clippy::too_many_arguments)]
    pub(super) async fn record_codex_quota_reset_transaction(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        actor_user_id: Uuid,
        channel_id: Uuid,
        event_id: Uuid,
        requested_at: DateTime<Utc>,
        outcome: CodexQuotaResetOutcome,
        windows_reset: i32,
        reset_credits_available: Option<i64>,
    ) -> Result<Uuid, RepositoryError> {
        if !(0..=2).contains(&windows_reset) {
            return Err(RepositoryError::Validation);
        }
        let correlation_id = Uuid::new_v4();
        sqlx::query(
            "INSERT INTO codex_quota_reset_events \
             (id,credential_id,actor_user_id,requested_at,outcome,windows_reset,correlation_id) \
             VALUES ($1,$2,$3,$4,$5,$6,$7)",
        )
        .bind(event_id)
        .bind(channel_id)
        .bind(actor_user_id)
        .bind(requested_at)
        .bind(outcome.as_str())
        .bind(windows_reset)
        .bind(correlation_id)
        .execute(&mut **transaction)
        .await?;
        let mutation = MutationResult {
            id: channel_id,
            object_type: "codex_oauth_credential",
            action: "reset_quota",
            before_redacted: json!({
                "quota_reset_credits_available": reset_credits_available,
            }),
            after_redacted: json!({
                "outcome": outcome.as_str(),
                "windows_reset": windows_reset,
                "redeem_request_id": event_id,
            }),
            created_secret: None,
            reason: Some("manual_reset_credit".into()),
            updated_at: requested_at,
            correlation_id: Some(correlation_id),
        };
        self.insert_audit(transaction, actor_user_id, &mutation, correlation_id)
            .await?;
        Ok(correlation_id)
    }

    pub async fn mark_codex_credential_error(
        &self,
        channel_id: Uuid,
        permanent: bool,
        code: &str,
        summary: &str,
    ) -> Result<(), RepositoryError> {
        sqlx::query(
            "UPDATE codex_oauth_credentials SET \
             reauth_required=reauth_required OR $2, \
             runtime_status=CASE WHEN $2 THEN 'unavailable' ELSE runtime_status END, \
             last_error_code=CASE WHEN reauth_required AND NOT $2 THEN last_error_code ELSE $3 END, \
             last_error_summary=CASE WHEN reauth_required AND NOT $2 THEN last_error_summary ELSE $4 END \
             WHERE channel_id=$1 AND plugin_id='codex' AND deleted_at IS NULL",
        )
        .bind(channel_id)
        .bind(permanent)
        .bind(code)
        .bind(summary)
        .execute(&self.pool)
        .await?;
        Ok(())
    }

    pub(super) async fn mark_codex_credential_error_transaction(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        channel_id: Uuid,
        permanent: bool,
        code: &str,
        summary: &str,
    ) -> Result<(), RepositoryError> {
        sqlx::query(
            "UPDATE codex_oauth_credentials SET \
             reauth_required=reauth_required OR $2, \
             runtime_status=CASE WHEN $2 THEN 'unavailable' ELSE runtime_status END, \
             last_error_code=CASE WHEN reauth_required AND NOT $2 THEN last_error_code ELSE $3 END, \
             last_error_summary=CASE WHEN reauth_required AND NOT $2 THEN last_error_summary ELSE $4 END \
             WHERE channel_id=$1 AND deleted_at IS NULL",
        )
        .bind(channel_id)
        .bind(permanent)
        .bind(code)
        .bind(summary)
        .execute(&mut **transaction)
        .await?;
        Ok(())
    }

    pub async fn cleanup_codex_oauth_flows(&self) -> Result<u64, RepositoryError> {
        let deleted = sqlx::query(
            "DELETE FROM codex_oauth_flows \
             WHERE expires_at < now() OR completed_at IS NOT NULL",
        )
        .execute(&self.pool)
        .await?;
        Ok(deleted.rows_affected())
    }
}

async fn reconcile_codex_quota_windows(
    transaction: &mut Transaction<'_, Postgres>,
    channel_id: Uuid,
    quota: &CodexQuotaUpdate,
) -> Result<(), RepositoryError> {
    for kind in CodexQuotaWindowKind::ALL {
        let Some(observation) = observed_codex_quota_window(quota, kind)? else {
            continue;
        };
        reconcile_codex_quota_window(transaction, channel_id, kind, observation, quota.checked_at)
            .await?;
    }
    Ok(())
}

fn observed_codex_quota_window(
    quota: &CodexQuotaUpdate,
    kind: CodexQuotaWindowKind,
) -> Result<Option<ObservedCodexQuotaWindow>, RepositoryError> {
    let values = match kind {
        CodexQuotaWindowKind::Primary => (
            quota.primary_used_percent,
            quota.primary_window_seconds,
            quota.primary_reset_at,
        ),
        CodexQuotaWindowKind::Secondary => (
            quota.secondary_used_percent,
            quota.secondary_window_seconds,
            quota.secondary_reset_at,
        ),
    };
    match values {
        (None, None, None) => Ok(None),
        (Some(used_percent), Some(window_seconds), Some(reset_at))
            if (0..=100).contains(&used_percent) && window_seconds > 0 =>
        {
            Ok(Some(ObservedCodexQuotaWindow {
                used_percent,
                window_seconds,
                reset_at,
            }))
        }
        _ => Err(RepositoryError::Validation),
    }
}

async fn reconcile_codex_quota_window(
    transaction: &mut Transaction<'_, Postgres>,
    channel_id: Uuid,
    kind: CodexQuotaWindowKind,
    observation: ObservedCodexQuotaWindow,
    checked_at: DateTime<Utc>,
) -> Result<(), RepositoryError> {
    let started_at = observation
        .reset_at
        .checked_sub_signed(Duration::seconds(i64::from(observation.window_seconds)))
        .ok_or(RepositoryError::Validation)?;
    let current = sqlx::query_as::<_, CurrentCodexQuotaWindowPeriod>(
        "SELECT id,window_seconds,started_at,scheduled_reset_at, \
                initial_used_percent,last_used_percent,last_observed_at \
         FROM codex_quota_window_periods \
         WHERE credential_id=$1 AND window_kind=$2 AND ended_at IS NULL \
         FOR UPDATE",
    )
    .bind(channel_id)
    .bind(kind.as_str())
    .fetch_optional(&mut **transaction)
    .await?;

    let Some(current) = current else {
        insert_codex_quota_window_period(
            transaction,
            channel_id,
            kind,
            observation,
            started_at,
            checked_at,
        )
        .await?;
        return Ok(());
    };

    if checked_at < current.last_observed_at {
        return Ok(());
    }

    let same_period = current.window_seconds == observation.window_seconds
        && timestamps_within(
            current.scheduled_reset_at,
            observation.reset_at,
            QUOTA_WINDOW_IDENTITY_TOLERANCE,
        );
    if same_period
        || started_at
            <= current
                .started_at
                .checked_add_signed(QUOTA_WINDOW_IDENTITY_TOLERANCE)
                .unwrap_or(current.started_at)
    {
        sqlx::query(
            "UPDATE codex_quota_window_periods \
             SET last_used_percent=CASE \
                     WHEN last_observed_at <= $3 THEN $2 \
                     ELSE last_used_percent \
                 END, \
                 last_observed_at=GREATEST(last_observed_at,$3) \
             WHERE id=$1",
        )
        .bind(current.id)
        .bind(observation.used_percent)
        .bind(checked_at)
        .execute(&mut **transaction)
        .await?;
        return Ok(());
    }

    let natural_boundary = current
        .scheduled_reset_at
        .checked_sub_signed(QUOTA_WINDOW_IDENTITY_TOLERANCE)
        .unwrap_or(current.scheduled_reset_at);
    let manual_reset = if started_at < natural_boundary {
        claim_manual_codex_quota_reset(transaction, channel_id, kind, started_at, checked_at)
            .await?
    } else {
        false
    };

    if current.initial_used_percent == 0
        && current.last_used_percent == 0
        && started_at < natural_boundary
        && !manual_reset
    {
        sqlx::query(
            "UPDATE codex_quota_window_periods \
             SET window_seconds=$2,started_at=$3,scheduled_reset_at=$4, \
                 last_used_percent=$5,last_observed_at=GREATEST(last_observed_at,$6) \
             WHERE id=$1",
        )
        .bind(current.id)
        .bind(observation.window_seconds)
        .bind(started_at)
        .bind(observation.reset_at)
        .bind(observation.used_percent)
        .bind(checked_at)
        .execute(&mut **transaction)
        .await?;
        return Ok(());
    }

    let (reset_reason, ended_at) = if started_at >= natural_boundary {
        ("natural", current.scheduled_reset_at)
    } else if manual_reset {
        ("manual", started_at)
    } else {
        ("openai_official", started_at)
    };
    sqlx::query(
        "UPDATE codex_quota_window_periods \
         SET ended_at=$2,reset_reason=$3 \
         WHERE id=$1",
    )
    .bind(current.id)
    .bind(ended_at)
    .bind(reset_reason)
    .execute(&mut **transaction)
    .await?;
    insert_codex_quota_window_period(
        transaction,
        channel_id,
        kind,
        observation,
        started_at,
        checked_at,
    )
    .await
}

async fn insert_codex_quota_window_period(
    transaction: &mut Transaction<'_, Postgres>,
    channel_id: Uuid,
    kind: CodexQuotaWindowKind,
    observation: ObservedCodexQuotaWindow,
    started_at: DateTime<Utc>,
    checked_at: DateTime<Utc>,
) -> Result<(), RepositoryError> {
    sqlx::query(
        "INSERT INTO codex_quota_window_periods \
         (id,credential_id,window_kind,window_seconds,started_at,scheduled_reset_at, \
          initial_used_percent,last_used_percent,first_observed_at,last_observed_at) \
         VALUES ($1,$2,$3,$4,$5,$6,$7,$7,$8,$8)",
    )
    .bind(Uuid::new_v4())
    .bind(channel_id)
    .bind(kind.as_str())
    .bind(observation.window_seconds)
    .bind(started_at)
    .bind(observation.reset_at)
    .bind(observation.used_percent)
    .bind(checked_at)
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

async fn claim_manual_codex_quota_reset(
    transaction: &mut Transaction<'_, Postgres>,
    channel_id: Uuid,
    kind: CodexQuotaWindowKind,
    transition_started_at: DateTime<Utc>,
    observed_at: DateTime<Utc>,
) -> Result<bool, RepositoryError> {
    let event_id = sqlx::query_scalar::<_, Uuid>(
        "SELECT id \
         FROM codex_quota_reset_events \
         WHERE credential_id=$1 \
           AND outcome IN ('reset','already_redeemed') \
           AND windows_reset > ( \
               CASE WHEN primary_applied_at IS NULL THEN 0 ELSE 1 END \
               + CASE WHEN secondary_applied_at IS NULL THEN 0 ELSE 1 END \
           ) \
           AND requested_at <= $2 + make_interval(secs => $3) \
           AND requested_at >= $2 - make_interval(secs => $3) \
           AND CASE \
               WHEN $4='primary' THEN primary_applied_at \
               ELSE secondary_applied_at \
           END IS NULL \
         ORDER BY requested_at DESC,id DESC \
         FOR UPDATE \
         LIMIT 1",
    )
    .bind(channel_id)
    .bind(transition_started_at)
    .bind(MANUAL_RESET_MATCH_WINDOW.num_seconds())
    .bind(kind.as_str())
    .fetch_optional(&mut **transaction)
    .await?;
    let Some(event_id) = event_id else {
        return Ok(false);
    };
    let update = match kind {
        CodexQuotaWindowKind::Primary => {
            "UPDATE codex_quota_reset_events SET primary_applied_at=$2 WHERE id=$1"
        }
        CodexQuotaWindowKind::Secondary => {
            "UPDATE codex_quota_reset_events SET secondary_applied_at=$2 WHERE id=$1"
        }
    };
    sqlx::query(update)
        .bind(event_id)
        .bind(observed_at)
        .execute(&mut **transaction)
        .await?;
    Ok(true)
}

fn timestamps_within(left: DateTime<Utc>, right: DateTime<Utc>, tolerance: Duration) -> bool {
    left.signed_duration_since(right).abs() <= tolerance
}

fn credential_view_select(suffix: &str) -> String {
    format!(
        "SELECT credential.channel_id AS id, \
                ARRAY(SELECT ch.id FROM upstream_channels ch WHERE ch.credential_id=credential.channel_id \
                      AND ch.deleted_at IS NULL ORDER BY ch.id) AS channel_ids, \
                credential.label,credential.email,credential.account_id, \
                credential.user_id,credential.plan_type,credential.is_fedramp, \
                credential.access_token_expires_at,credential.last_refreshed_at, \
                credential.quota_threshold_percent,credential.runtime_status, \
                credential.quota_allowed,credential.quota_limit_reached, \
                credential.primary_used_percent,credential.primary_window_seconds, \
                credential.primary_reset_at,window_costs.primary_window_cost_amount, \
                credential.secondary_used_percent,credential.secondary_window_seconds, \
                credential.secondary_reset_at,window_costs.secondary_window_cost_amount, \
                credential.quota_reset_credits_available,credential.quota_checked_at, \
                credential.last_error_code,credential.last_error_summary, \
                credential.proxy_id,credential.enabled, \
                ARRAY(SELECT jsonb_array_elements_text(credential.available_models)) AS available_models, \
                credential.created_at,credential.updated_at \
         FROM codex_oauth_credentials AS credential \
         {CODEX_CURRENT_WINDOW_COSTS_LATERAL} \
         {suffix}"
    )
}

fn self_credential_view_select(suffix: &str) -> String {
    format!(
        "SELECT credential.channel_id AS id, \
                credential.channel_id::text AS name, \
                visible_channels.channel_ids,credential.plan_type, \
                credential.primary_used_percent,credential.primary_window_seconds, \
                credential.primary_reset_at,window_costs.primary_window_cost_amount, \
                credential.secondary_used_percent,credential.secondary_window_seconds, \
                credential.secondary_reset_at,window_costs.secondary_window_cost_amount, \
                credential.quota_checked_at \
         FROM users AS console_user \
         CROSS JOIN codex_oauth_credentials AS credential \
         JOIN LATERAL( \
             SELECT array_agg(ch.id ORDER BY ch.id) AS channel_ids \
             FROM upstream_channels ch \
             JOIN user_group_codex_quota_visibility visibility ON visibility.channel_group_id=ch.group_id \
             WHERE ch.credential_id=credential.channel_id AND ch.deleted_at IS NULL \
               AND visibility.user_group_id=console_user.user_group_id HAVING count(*)>0 \
         ) visible_channels ON true \
         {CODEX_CURRENT_WINDOW_COSTS_LATERAL} \
         {suffix}"
    )
}

fn credential_select(suffix: &str) -> String {
    format!(
        "SELECT c.channel_id,c.plugin_id, \
                c.label,c.email,c.account_id,c.user_id,c.plan_type, \
                c.is_fedramp,c.id_token,c.access_token,c.refresh_token, \
                c.access_token_expires_at,c.last_refreshed_at,c.refresh_generation, \
                c.reauth_required, \
                c.quota_threshold_percent,c.runtime_status,c.quota_allowed, \
                c.quota_limit_reached,c.primary_used_percent,c.primary_window_seconds, \
                c.primary_reset_at,c.secondary_used_percent,c.secondary_window_seconds, \
                c.secondary_reset_at,c.quota_reset_credits_available,c.quota_checked_at, \
                c.last_error_code,c.last_error_summary, \
                c.proxy_id,c.enabled, \
                ARRAY(SELECT jsonb_array_elements_text(c.available_models)) AS available_models, \
                c.created_at,c.updated_at \
         FROM codex_oauth_credentials c \
         {suffix}"
    )
}

async fn existing_codex_channel_id(
    transaction: &mut Transaction<'_, Postgres>,
    plugin_id: &str,
    account_id: Option<&str>,
    user_id: Option<&str>,
    email: Option<&str>,
) -> Result<Option<Uuid>, RepositoryError> {
    if account_id.is_none() && user_id.is_none() {
        return Ok(None);
    }
    let exact = sqlx::query_scalar::<_, Uuid>(
        "SELECT channel_id FROM codex_oauth_credentials
         WHERE account_id IS NOT DISTINCT FROM $1 AND user_id IS NOT DISTINCT FROM $2
           AND plugin_id=$3 AND deleted_at IS NULL ORDER BY channel_id FOR UPDATE",
    )
    .bind(account_id)
    .bind(user_id)
    .bind(plugin_id)
    .fetch_all(&mut **transaction)
    .await?;
    if user_id.is_some() || email.is_none() || account_id.is_none() {
        match exact.as_slice() {
            [id] => return Ok(Some(*id)),
            [] => {}
            _ => return Err(RepositoryError::Conflict),
        }
    }
    let Some(email) = email.map(str::trim).filter(|value| !value.is_empty()) else {
        return unique_identity(exact);
    };
    let matches = sqlx::query_scalar::<_, Uuid>(
        "SELECT channel_id FROM codex_oauth_credentials
         WHERE account_id IS NOT DISTINCT FROM $1 AND lower(email)=lower($2)
           AND ($3 OR user_id IS NULL) AND plugin_id=$4 AND deleted_at IS NULL ORDER BY channel_id FOR UPDATE",
    )
    .bind(account_id)
    .bind(email)
    .bind(user_id.is_none())
    .bind(plugin_id)
    .fetch_all(&mut **transaction)
    .await?;
    unique_identity(matches)
}

pub(crate) fn unique_identity(matches: Vec<Uuid>) -> Result<Option<Uuid>, RepositoryError> {
    match matches.as_slice() {
        [] => Ok(None),
        [id] => Ok(Some(*id)),
        _ => Err(RepositoryError::Conflict),
    }
}

async fn set_codex_credential_enabled(
    transaction: &mut Transaction<'_, Postgres>,
    plugin_id: &str,
    channel_id: Uuid,
    expected_updated_at: DateTime<Utc>,
    enabled: bool,
) -> Result<MutationResult, RepositoryError> {
    let before = codex_credential_audit(transaction, plugin_id, channel_id).await?;
    let updated_at = sqlx::query_scalar::<_, DateTime<Utc>>(
        "UPDATE codex_oauth_credentials SET \
         enabled=$3,runtime_status=CASE \
             WHEN NOT $3 THEN 'disabled' \
             WHEN reauth_required THEN 'unavailable' \
             WHEN quota_allowed=false OR quota_limit_reached=true THEN 'unavailable' \
             WHEN GREATEST(COALESCE(primary_used_percent,0), \
                           COALESCE(secondary_used_percent,0)) >= quota_threshold_percent \
                 THEN 'draining' \
             ELSE 'active' END \
         WHERE channel_id=$1 AND updated_at=$2 AND deleted_at IS NULL \
         RETURNING updated_at",
    )
    .bind(channel_id)
    .bind(expected_updated_at)
    .bind(enabled)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    super::upstream_credentials::codex::pg_update_credential_lifecycle(
        transaction,
        plugin_id,
        channel_id,
        enabled,
        false,
    )
    .await?;
    Ok(MutationResult {
        id: channel_id,
        object_type: oauth_credential_object_type(plugin_id),
        action: "batch_update",
        before_redacted: before,
        after_redacted: codex_credential_audit(transaction, plugin_id, channel_id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

async fn delete_codex_credential(
    transaction: &mut Transaction<'_, Postgres>,
    plugin_id: &str,
    channel_id: Uuid,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    let before = codex_credential_audit(transaction, plugin_id, channel_id).await?;
    let updated_at = sqlx::query_scalar::<_, DateTime<Utc>>(
        "UPDATE codex_oauth_credentials SET \
         enabled=false,runtime_status='disabled',reauth_required=false, \
         id_token='deleted',access_token='deleted',refresh_token='deleted', \
         access_token_expires_at=NULL,quota_allowed=NULL,quota_limit_reached=NULL, \
         primary_used_percent=NULL,primary_window_seconds=NULL,primary_reset_at=NULL, \
         secondary_used_percent=NULL,secondary_window_seconds=NULL,secondary_reset_at=NULL, \
         quota_reset_credits_available=NULL,quota_checked_at=NULL, \
         last_error_code=NULL,last_error_summary=NULL,proxy_id=NULL,deleted_at=now() \
         WHERE channel_id=$1 AND updated_at=$2 AND deleted_at IS NULL \
         RETURNING updated_at",
    )
    .bind(channel_id)
    .bind(expected_updated_at)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    super::upstream_credentials::codex::pg_delete(transaction, plugin_id, channel_id).await?;
    Ok(MutationResult {
        id: channel_id,
        object_type: oauth_credential_object_type(plugin_id),
        action: "delete",
        before_redacted: before,
        after_redacted: json!({}),
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

async fn validate_codex_proxy(
    connection: &mut PgConnection,
    proxy_id: Option<Uuid>,
) -> Result<(), RepositoryError> {
    if let Some(proxy_id) = proxy_id {
        let valid_proxy = sqlx::query_scalar::<_, bool>(
            "SELECT EXISTS(SELECT 1 FROM proxies WHERE id=$1 AND enabled)",
        )
        .bind(proxy_id)
        .fetch_one(&mut *connection)
        .await?;
        if !valid_proxy {
            return Err(RepositoryError::Validation);
        }
    }
    Ok(())
}

async fn codex_credential_audit(
    transaction: &mut Transaction<'_, Postgres>,
    plugin_id: &str,
    channel_id: Uuid,
) -> Result<Value, RepositoryError> {
    sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object( \
             'id',c.channel_id,'plugin_id',c.plugin_id,'label',c.label, \
             'email',c.email,'account_id',c.account_id,'user_id',c.user_id, \
             'plan_type',c.plan_type, \
             'is_fedramp',c.is_fedramp,'access_token_expires_at',c.access_token_expires_at, \
             'last_refreshed_at',c.last_refreshed_at, \
             'quota_threshold_percent',c.quota_threshold_percent, \
             'runtime_status',c.runtime_status,'proxy_id',c.proxy_id, \
             'enabled',c.enabled,'available_models',c.available_models, \
             'created_at',c.created_at,'updated_at',c.updated_at) \
         FROM codex_oauth_credentials c \
         WHERE c.channel_id=$1 AND c.plugin_id=$2 AND c.deleted_at IS NULL FOR UPDATE OF c",
    )
    .bind(channel_id)
    .bind(plugin_id)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)
}

pub(super) fn oauth_credential_object_type(plugin_id: &str) -> &'static str {
    if plugin_id == "codex" {
        "codex_oauth_credential"
    } else {
        "oauth_credential"
    }
}

pub(super) fn oauth_connector_kind(
    plugin_id: &str,
) -> Result<crate::domain::ConnectorKind, RepositoryError> {
    use crate::domain::ConnectorKind;

    match ConnectorKind::parse(plugin_id) {
        Some(kind @ (ConnectorKind::CodexOauth | ConnectorKind::Plugin(_))) => Ok(kind),
        _ => Err(RepositoryError::Validation),
    }
}

pub(super) fn validate_oauth_credential_create(
    plugin_id: &str,
    input: &CodexCredentialCreate,
) -> Result<crate::domain::CredentialTarget, RepositoryError> {
    use crate::domain::CredentialTarget;

    oauth_connector_kind(plugin_id)?;
    if [input.account_id.as_deref(), input.user_id.as_deref()]
        .into_iter()
        .flatten()
        .any(|value| value.trim().is_empty() || value.len() > 300)
        || input.access_token.is_empty()
        || input.refresh_token.is_empty()
        || (plugin_id == "codex"
            && ((input.account_id.is_none() && input.user_id.is_none())
                || input.id_token.is_empty()
                || input.available_models.is_empty()))
    {
        return Err(RepositoryError::Validation);
    }
    CredentialTarget::parse(&input.base_url).map_err(|_| RepositoryError::Validation)
}

fn validate_credential_settings(
    label: &str,
    quota_threshold_percent: i16,
) -> Result<(), RepositoryError> {
    if label.trim().is_empty() || label.len() > 100 || !(1..=100).contains(&quota_threshold_percent)
    {
        return Err(RepositoryError::Validation);
    }
    Ok(())
}

fn runtime_status_for_quota(quota: &CodexQuotaUpdate, threshold: i16) -> &'static str {
    if !quota.allowed || quota.limit_reached {
        return "unavailable";
    }
    let used = quota
        .primary_used_percent
        .unwrap_or_default()
        .max(quota.secondary_used_percent.unwrap_or_default());
    if used >= i32::from(threshold) {
        "draining"
    } else {
        "active"
    }
}

const fn default_quota_threshold_percent() -> i16 {
    95
}

const fn default_include_proxies() -> bool {
    true
}

const fn default_enabled() -> bool {
    true
}
