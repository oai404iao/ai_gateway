//! SQLite Codex reads and short writes.
use super::super::{SqliteAmount, aggregate::CostSum};
use super::*;
use futures_util::TryStreamExt;
use sqlx::Connection;

async fn window_cost(
    connection: &mut SqliteConnection,
    credential: Uuid,
    start: DateTime<Utc>,
    end: DateTime<Utc>,
) -> Result<rust_decimal::Decimal, RepositoryError> {
    let mut sum = CostSum::default();
    let mut rows=sqlx::query_scalar::<_,SqliteAmount>(
        "SELECT cost_amount FROM request_metering_facts
         WHERE upstream_credential_id=? AND cost_amount IS NOT NULL AND started_at>=? AND started_at<?")
        .bind(SqliteUuid(credential)).bind(SqliteTimestamp(start)).bind(SqliteTimestamp(end))
        .fetch(connection);
    while let Some(amount) = rows.try_next().await? {
        sum.add(amount.0);
    }
    sum.finish()
}
async fn view(
    connection: &mut SqliteConnection,
    r: CodexCredentialRecord,
) -> Result<CodexCredentialView, RepositoryError> {
    let now = sqlx::query_scalar::<_, SqliteTimestamp>("SELECT ag_now()")
        .fetch_one(&mut *connection)
        .await?
        .0;
    let periods = sqlx::query_as::<_, (String, SqliteTimestamp, SqliteTimestamp)>(
        "SELECT window_kind,started_at,scheduled_reset_at FROM codex_quota_window_periods
         WHERE credential_id=? AND ended_at IS NULL",
    )
    .bind(SqliteUuid(r.channel_id))
    .fetch_all(&mut *connection)
    .await?;
    let (mut primary, mut secondary) = (None, None);
    for (kind, start, end) in periods {
        let cost = window_cost(connection, r.channel_id, start.0, end.0.min(now)).await?;
        match kind.as_str() {
            "primary" => primary = Some(cost),
            "secondary" => secondary = Some(cost),
            _ => return Err(RepositoryError::Validation),
        }
    }
    Ok(CodexCredentialView {
        id: r.channel_id,
        channel_ids: sqlx::query_scalar::<_, SqliteUuid>(
            "SELECT id FROM upstream_channels WHERE credential_id=? AND deleted_at IS NULL ORDER BY id",
        ).bind(SqliteUuid(r.channel_id)).fetch_all(&mut *connection).await?
            .into_iter().map(|id| id.0).collect(),
        label: r.label,
        email: r.email,
        account_id: r.account_id,
        user_id: r.user_id,
        plan_type: r.plan_type,
        is_fedramp: r.is_fedramp,
        access_token_expires_at: r.access_token_expires_at,
        last_refreshed_at: r.last_refreshed_at,
        quota_threshold_percent: r.quota_threshold_percent,
        runtime_status: r.runtime_status,
        quota_allowed: r.quota_allowed,
        quota_limit_reached: r.quota_limit_reached,
        primary_used_percent: r.primary_used_percent,
        primary_window_seconds: r.primary_window_seconds,
        primary_reset_at: r.primary_reset_at,
        primary_window_cost_amount: primary,
        secondary_used_percent: r.secondary_used_percent,
        secondary_window_seconds: r.secondary_window_seconds,
        secondary_reset_at: r.secondary_reset_at,
        secondary_window_cost_amount: secondary,
        quota_reset_credits_available: r.quota_reset_credits_available,
        quota_checked_at: r.quota_checked_at,
        last_error_code: r.last_error_code,
        last_error_summary: r.last_error_summary,
        proxy_id: r.proxy_id,
        enabled: r.enabled,
        available_models: r.available_models,
        created_at: r.created_at,
        updated_at: r.updated_at,
    })
}
fn self_view(r: CodexCredentialView, channel_ids: Vec<Uuid>) -> SelfCodexQuotaCredentialView {
    SelfCodexQuotaCredentialView {
        id: r.id,
        name: r.id.to_string(),
        channel_ids,
        plan_type: r.plan_type,
        primary_used_percent: r.primary_used_percent,
        primary_window_seconds: r.primary_window_seconds,
        primary_reset_at: r.primary_reset_at,
        primary_window_cost_amount: r.primary_window_cost_amount,
        secondary_used_percent: r.secondary_used_percent,
        secondary_window_seconds: r.secondary_window_seconds,
        secondary_reset_at: r.secondary_reset_at,
        secondary_window_cost_amount: r.secondary_window_cost_amount,
        quota_checked_at: r.quota_checked_at,
    }
}
async fn history(
    connection: &mut SqliteConnection,
    id: Uuid,
    limit: i64,
) -> Result<CodexQuotaWindowHistory, RepositoryError> {
    if !(1..=500).contains(&limit) {
        return Err(RepositoryError::Validation);
    }
    let exists:bool=sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM codex_oauth_credentials WHERE channel_id=? AND plugin_id='codex' AND deleted_at IS NULL)")
        .bind(SqliteUuid(id)).fetch_one(&mut *connection).await?;
    if !exists {
        return Err(RepositoryError::NotFound);
    }
    let now = sqlx::query_scalar::<_, SqliteTimestamp>("SELECT ag_now()")
        .fetch_one(&mut *connection)
        .await?
        .0;
    let rows=sqlx::query_as::<_,CodexQuotaWindowPeriodViewRow>(
        "WITH ranked AS (SELECT *,row_number() OVER(PARTITION BY window_kind ORDER BY started_at DESC,id DESC) AS window_rank
         FROM codex_quota_window_periods WHERE credential_id=?1
           AND (reset_reason IS NOT 'openai_official' OR initial_used_percent<>0 OR last_used_percent<>0))
         SELECT *,'0' AS cost_amount FROM ranked WHERE window_rank<=?2 ORDER BY window_kind,started_at DESC,id DESC")
        .bind(SqliteUuid(id)).bind(limit).fetch_all(&mut *connection).await?;
    let mut periods = Vec::with_capacity(rows.len());
    for row in rows {
        let mut row = row.0;
        row.cost_amount = window_cost(
            connection,
            id,
            row.started_at,
            row.ended_at.unwrap_or(row.scheduled_reset_at.min(now)),
        )
        .await?;
        periods.push(row);
    }
    Ok(CodexQuotaWindowHistory {
        credential_id: id,
        periods,
    })
}

const VISIBLE: &str = "WHERE c.plugin_id='codex' AND c.deleted_at IS NULL AND EXISTS (
    SELECT 1 FROM upstream_channels ch
    JOIN user_group_codex_quota_visibility visibility ON visibility.channel_group_id=ch.group_id
    JOIN users console_user ON console_user.user_group_id=visibility.user_group_id
    WHERE ch.credential_id=c.channel_id AND ch.deleted_at IS NULL
      AND console_user.id=?1 AND console_user.status='active' AND console_user.deleted_at IS NULL)";

async fn visible_channels(
    connection: &mut SqliteConnection,
    user: Uuid,
    credential: Uuid,
) -> Result<Vec<Uuid>, RepositoryError> {
    Ok(sqlx::query_scalar::<_, SqliteUuid>(
        "SELECT ch.id FROM upstream_channels ch
         JOIN user_group_codex_quota_visibility v ON v.channel_group_id=ch.group_id
         JOIN users u ON u.user_group_id=v.user_group_id
         WHERE ch.credential_id=? AND ch.deleted_at IS NULL AND u.id=?
           AND u.status='active' AND u.deleted_at IS NULL ORDER BY ch.id",
    )
    .bind(SqliteUuid(credential))
    .bind(SqliteUuid(user))
    .fetch_all(connection)
    .await?
    .into_iter()
    .map(|id| id.0)
    .collect())
}

impl SqliteControlPlaneRepository {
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
        actor: Uuid,
        plugin_id: &str,
        input: CodexOauthStartInput,
        state_hash: Vec<u8>,
        code_verifier: String,
        expires_at: DateTime<Utc>,
    ) -> Result<CodexOauthFlowRecord, RepositoryError> {
        crate::persistence::codex::oauth_connector_kind(plugin_id)?;
        validate_credential_settings(&input.label, input.quota_threshold_percent)?;
        let mut tx = self.database.begin_write().await.map_err(open_failure)?;
        validate_codex_proxy(&mut tx, input.proxy_id).await?;
        let row = sqlx::query_as::<_, CodexOauthFlowRecordRow>(
            "INSERT INTO codex_oauth_flows(id,actor_user_id,label,proxy_id,quota_threshold_percent,
             state_hash,code_verifier,expires_at,plugin_id) VALUES (?,?,?,?,?,?,?,?,?) RETURNING *",
        )
        .bind(SqliteUuid(Uuid::new_v4()))
        .bind(SqliteUuid(actor))
        .bind(input.label.trim())
        .bind(input.proxy_id.map(SqliteUuid))
        .bind(input.quota_threshold_percent)
        .bind(state_hash)
        .bind(code_verifier)
        .bind(SqliteTimestamp(expires_at))
        .bind(plugin_id)
        .fetch_one(&mut *tx)
        .await?
        .0;
        tx.commit().await?;
        Ok(row)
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
        actor: Uuid,
    ) -> Result<Option<CodexOauthFlowRecord>, RepositoryError> {
        let mut reader = self.database.acquire_read().await.map_err(open_failure)?;
        Ok(sqlx::query_as::<_,CodexOauthFlowRecordRow>(
            "SELECT * FROM codex_oauth_flows WHERE id=? AND actor_user_id=? AND plugin_id=? AND completed_at IS NULL AND expires_at>ag_now()")
            .bind(SqliteUuid(id)).bind(SqliteUuid(actor)).bind(plugin_id).fetch_optional(&mut *reader).await?.map(|r|r.0))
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
        let ids = input
            .credential_ids
            .iter()
            .copied()
            .collect::<BTreeSet<_>>();
        if ids.len() != input.credential_ids.len() || ids.len() > 1000 {
            return Err(RepositoryError::Validation);
        }
        let mut reader = self.database.acquire_read().await.map_err(open_failure)?;
        let mut tx = reader.begin().await?;
        let credentials = sqlx::query::<Sqlite>(
            "SELECT c.*, CASE WHEN c.plugin_id='codex' THEN c.id_token ELSE NULLIF(c.id_token, '') END AS export_id_token,
                     CASE WHEN c.plugin_id<>'codex' THEN json_extract(u.allowed_base_urls, '$[0]')
                     END AS base_url
             FROM codex_oauth_credentials c JOIN upstream_credentials u ON u.id=c.channel_id
             WHERE (?1 OR c.channel_id IN (SELECT value FROM json_each(?2)))
               AND c.plugin_id=?3 AND c.deleted_at IS NULL ORDER BY c.label,c.channel_id",
        )
        .bind(ids.is_empty())
        .bind(sqlx::types::Json(&ids))
        .bind(plugin_id)
        .try_map(|row| {
            Ok(CodexCredentialExportItem {
                label: row.try_get("label")?,
                base_url: row.try_get("base_url")?,
                email: row.try_get("email")?,
                account_id: row.try_get("account_id")?,
                user_id: row.try_get("user_id")?,
                plan_type: row.try_get("plan_type")?,
                is_fedramp: row.try_get("is_fedramp")?,
                id_token: row.try_get("export_id_token")?,
                access_token: row.try_get("access_token")?,
                refresh_token: row.try_get("refresh_token")?,
                proxy_key: row.try_get::<Option<SqliteUuid>, _>("proxy_id")?
                    .map(|id| id.0)
                    .filter(|_| input.include_proxies),
                quota_threshold_percent: row.try_get("quota_threshold_percent")?,
                enabled: row.try_get("enabled")?,
            })
        })
        .fetch_all(&mut *tx)
        .await?;
        if !ids.is_empty() && credentials.len() != ids.len() {
            return Err(RepositoryError::NotFound);
        }
        let proxy_ids = credentials
            .iter()
            .filter_map(|record| record.proxy_key)
            .collect::<BTreeSet<_>>();
        let mut proxies = Vec::new();
        if input.include_proxies && !proxy_ids.is_empty() {
            let rows = sqlx::query_as::<
                _,
                (
                    SqliteUuid,
                    String,
                    String,
                    Option<String>,
                    Option<String>,
                    sqlx::types::Json<Vec<String>>,
                    bool,
                ),
            >(
                "SELECT id,name,proxy_url,username,password,no_proxy_hosts,enabled FROM proxies
                 WHERE id IN (SELECT value FROM json_each(?)) ORDER BY name,id",
            )
            .bind(sqlx::types::Json(proxy_ids))
            .fetch_all(&mut *tx)
            .await?;
            for (id, name, url, username, password, no_proxy, enabled) in rows {
                proxies.push(CodexCredentialExportProxy {
                    proxy_key: id.0,
                    name,
                    proxy_url: url,
                    username,
                    password,
                    no_proxy_hosts: no_proxy.0,
                    enabled,
                });
            }
        }
        tx.commit().await?;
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
    pub async fn codex_credentials(&self) -> Result<Vec<CodexCredentialView>, RepositoryError> {
        self.oauth_credentials("codex").await
    }

    pub async fn oauth_credentials(
        &self,
        plugin_id: &str,
    ) -> Result<Vec<CodexCredentialView>, RepositoryError> {
        let mut reader = self.database.acquire_read().await.map_err(open_failure)?;
        let mut tx = reader.begin().await?;
        let rows =
            sqlx::query_as::<_, CodexCredentialRecordRow>(sqlx::AssertSqlSafe(credential_select(
                "WHERE c.plugin_id=?1 AND c.deleted_at IS NULL ORDER BY c.label,c.channel_id",
            )))
            .bind(plugin_id)
            .fetch_all(&mut *tx)
            .await?;
        let mut result = Vec::with_capacity(rows.len());
        for row in rows {
            result.push(view(&mut tx, row.0).await?);
        }
        tx.commit().await?;
        Ok(result)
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
        id: Uuid,
    ) -> Result<Option<CodexCredentialView>, RepositoryError> {
        let mut reader = self.database.acquire_read().await.map_err(open_failure)?;
        let mut tx = reader.begin().await?;
        let row = sqlx::query_as::<_, CodexCredentialRecordRow>(sqlx::AssertSqlSafe(
            credential_select("WHERE c.channel_id=? AND c.plugin_id=?2 AND c.deleted_at IS NULL"),
        ))
        .bind(SqliteUuid(id))
        .bind(plugin_id)
        .fetch_optional(&mut *tx)
        .await?;
        let result = match row {
            Some(row) => Some(view(&mut tx, row.0).await?),
            None => None,
        };
        tx.commit().await?;
        Ok(result)
    }
    pub async fn codex_quota_window_history(
        &self,
        id: Uuid,
        limit: i64,
    ) -> Result<CodexQuotaWindowHistory, RepositoryError> {
        let mut reader = self.database.acquire_read().await.map_err(open_failure)?;
        let mut tx = reader.begin().await?;
        let result = history(&mut tx, id, limit).await?;
        tx.commit().await?;
        Ok(result)
    }
    pub async fn self_codex_quota_credentials(
        &self,
        user: Uuid,
    ) -> Result<Vec<SelfCodexQuotaCredentialView>, RepositoryError> {
        let mut reader = self.database.acquire_read().await.map_err(open_failure)?;
        let mut tx = reader.begin().await?;
        let rows = sqlx::query_as::<_, CodexCredentialRecordRow>(sqlx::AssertSqlSafe(
            credential_select(&format!("{VISIBLE} ORDER BY c.channel_id")),
        ))
        .bind(SqliteUuid(user))
        .fetch_all(&mut *tx)
        .await?;
        let mut result = Vec::with_capacity(rows.len());
        for row in rows {
            let channels = visible_channels(&mut tx, user, row.0.channel_id).await?;
            result.push(self_view(view(&mut tx, row.0).await?, channels));
        }
        tx.commit().await?;
        Ok(result)
    }
    pub async fn self_codex_quota_window_history(
        &self,
        user: Uuid,
        id: Uuid,
        limit: i64,
    ) -> Result<SelfCodexQuotaWindowHistory, RepositoryError> {
        if !(1..=500).contains(&limit) {
            return Err(RepositoryError::Validation);
        }
        let mut reader = self.database.acquire_read().await.map_err(open_failure)?;
        let mut tx = reader.begin().await?;
        let r = sqlx::query_as::<_, CodexCredentialRecordRow>(sqlx::AssertSqlSafe(
            credential_select(&format!("{VISIBLE} AND c.channel_id=?2")),
        ))
        .bind(SqliteUuid(user))
        .bind(SqliteUuid(id))
        .fetch_optional(&mut *tx)
        .await?
        .ok_or(RepositoryError::NotFound)?
        .0;
        let periods = history(&mut tx, id, limit)
            .await?
            .periods
            .into_iter()
            .map(|r| SelfCodexQuotaWindowPeriodView {
                window_kind: r.window_kind,
                window_seconds: r.window_seconds,
                started_at: r.started_at,
                scheduled_reset_at: r.scheduled_reset_at,
                ended_at: r.ended_at,
                reset_reason: r.reset_reason,
                initial_used_percent: r.initial_used_percent,
                last_used_percent: r.last_used_percent,
                first_observed_at: r.first_observed_at,
                last_observed_at: r.last_observed_at,
                cost_amount: r.cost_amount,
            })
            .collect();
        let channel_ids = visible_channels(&mut tx, user, id).await?;
        tx.commit().await?;
        Ok(SelfCodexQuotaWindowHistory {
            credential_id: id,
            name: id.to_string(),
            channel_ids,
            plan_type: r.plan_type,
            periods,
        })
    }
    pub async fn mark_codex_credential_error(
        &self,
        id: Uuid,
        permanent: bool,
        code: &str,
        summary: &str,
    ) -> Result<(), RepositoryError> {
        let mut tx = self.database.begin_write().await.map_err(open_failure)?;
        self.mark_codex_credential_error_transaction(
            &mut tx, "codex", id, permanent, code, summary,
        )
        .await?;
        tx.commit().await?;
        Ok(())
    }
    pub async fn cleanup_codex_oauth_flows(&self) -> Result<u64, RepositoryError> {
        let mut tx = self.database.begin_write().await.map_err(open_failure)?;
        let result = sqlx::query(
            "DELETE FROM codex_oauth_flows WHERE expires_at<ag_now() OR completed_at IS NOT NULL",
        )
        .execute(&mut *tx)
        .await?
        .rows_affected();
        tx.commit().await?;
        Ok(result)
    }
}

impl SqliteControlPlaneRepository {
    pub async fn persist_codex_quota(
        &self,
        channel_id: Uuid,
        quota: CodexQuotaUpdate,
    ) -> Result<(), RepositoryError> {
        let mut transaction = self.database.begin_write().await.map_err(open_failure)?;
        let locked = sqlx::query_scalar::<_, SqliteUuid>(
            "SELECT channel_id FROM codex_oauth_credentials \
             WHERE channel_id=?1 AND plugin_id='codex' AND deleted_at IS NULL",
        )
        .bind(SqliteUuid(channel_id))
        .fetch_optional(&mut *transaction)
        .await?;
        if locked.is_none() {
            return Err(RepositoryError::NotFound);
        }
        reconcile_codex_quota_windows(&mut transaction, channel_id, &quota).await?;
        sqlx::query(
            "UPDATE codex_oauth_credentials SET updated_at=ag_now(),\
             runtime_status=CASE \
                 WHEN NOT enabled THEN 'disabled' \
                 WHEN reauth_required THEN 'unavailable' \
                 WHEN NOT ?2 OR ?3 THEN 'unavailable' \
                 WHEN MAX(COALESCE(?4,0),COALESCE(?7,0)) >= quota_threshold_percent \
                     THEN 'draining' \
                 ELSE 'active' END, \
             quota_allowed=?2,quota_limit_reached=?3, \
             primary_used_percent=?4,primary_window_seconds=?5,primary_reset_at=?6, \
             secondary_used_percent=?7,secondary_window_seconds=?8,secondary_reset_at=?9, \
             quota_checked_at=?10,quota_reset_credits_available=?11, \
             last_error_code=CASE WHEN reauth_required THEN last_error_code ELSE NULL END, \
             last_error_summary=CASE WHEN reauth_required THEN last_error_summary ELSE NULL END \
             WHERE channel_id=?1 AND plugin_id='codex' AND deleted_at IS NULL \
               AND (quota_checked_at IS NULL OR quota_checked_at <= ?10)",
        )
        .bind(SqliteUuid(channel_id))
        .bind(quota.allowed)
        .bind(quota.limit_reached)
        .bind(quota.primary_used_percent)
        .bind(quota.primary_window_seconds)
        .bind(quota.primary_reset_at.map(SqliteTimestamp))
        .bind(quota.secondary_used_percent)
        .bind(quota.secondary_window_seconds)
        .bind(quota.secondary_reset_at.map(SqliteTimestamp))
        .bind(SqliteTimestamp(quota.checked_at))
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
        let mut transaction = self.database.begin_write().await.map_err(open_failure)?;
        let reset_credits_available = sqlx::query_scalar::<_, Option<i64>>(
            "SELECT quota_reset_credits_available \
             FROM codex_oauth_credentials \
             WHERE channel_id=?1 AND plugin_id='codex' AND deleted_at IS NULL",
        )
        .bind(SqliteUuid(channel_id))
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
}
