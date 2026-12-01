use super::*;

impl SqliteControlPlaneRepository {
    pub async fn system_settings(&self) -> Result<SystemSettingsView, RepositoryError> {
        let mut reader = self.read().await?;
        let row = sqlx::query_as::<_, SystemSettingsRow>(
            "SELECT setting_key,value,updated_at FROM system_settings WHERE setting_key=?",
        )
        .bind(FORWARDING_SETTINGS_KEY)
        .fetch_optional(&mut *reader)
        .await?
        .ok_or(RepositoryError::NotFound)?;
        system_settings_view(row.into_record()?)
    }

    pub async fn user_settings(
        &self,
        user_id: Uuid,
    ) -> Result<Option<UserSettingsView>, RepositoryError> {
        let mut reader = self.read().await?;
        let row = sqlx::query_as::<_, UserSettingsRow>(
            "SELECT websocket_enabled,updated_at FROM users \
             WHERE id=? AND status='active' AND deleted_at IS NULL",
        )
        .bind(SqliteUuid(user_id))
        .fetch_optional(&mut *reader)
        .await?;
        Ok(row.map(UserSettingsRow::into_view))
    }

    pub async fn admin_users(
        &self,
        filter: UserListFilter,
    ) -> Result<PageResult<ControlPlaneUser>, RepositoryError> {
        let page =
            filter
                .page
                .window(("users", filter.role, &filter.status, filter.user_group_id))?;
        let mut reader = self.read().await?;
        let total = filtered_admin_users("count(*)", &filter, page.pattern())
            .build_query_scalar()
            .fetch_one(&mut *reader)
            .await?;
        let mut query = filtered_admin_users(ADMIN_USER_COLUMNS, &filter, page.pattern());
        page.push_sqlite(&mut query, "u.created_at", "u.id");
        let items = query
            .build_query_as::<ControlPlaneUserRow>()
            .fetch_all(&mut *reader)
            .await?
            .into_iter()
            .map(ControlPlaneUserRow::into_view)
            .collect::<Result<Vec<_>, _>>()?;
        Ok(page.finish(items, Some(total), |item| (item.created_at, item.id)))
    }

    pub async fn admin_user(&self, id: Uuid) -> Result<Option<ControlPlaneUser>, RepositoryError> {
        let mut reader = self.read().await?;
        let mut query = QueryBuilder::new(format!(
            "SELECT {ADMIN_USER_COLUMNS} {ADMIN_USER_FROM} AND u.id = "
        ));
        query.push_bind(SqliteUuid(id));
        let row = query
            .build_query_as::<ControlPlaneUserRow>()
            .fetch_optional(&mut *reader)
            .await?;
        row.map(ControlPlaneUserRow::into_view).transpose()
    }

    admin_resource!(
        admin_user_groups,
        admin_user_group,
        ControlPlaneUserGroupRow,
        ControlPlaneUserGroup,
        "SELECT g.id,g.name,g.description,g.default_api_key_policy_id, \
                    COALESCE((SELECT json_group_array(visibility.channel_group_id) \
                              FROM user_group_codex_quota_visibility AS visibility \
                              WHERE visibility.user_group_id=g.id \
                              ORDER BY visibility.channel_group_id),'[]') \
                        AS visible_codex_quota_group_ids, \
                    g.filter_fast_mode,g.system_role, \
                    count(CASE WHEN u.deleted_at IS NULL AND u.is_system=0 THEN u.id END) \
                        AS member_count, \
                    g.created_at,g.updated_at \
             FROM user_groups AS g \
             LEFT JOIN users AS u ON u.user_group_id=g.id \
             WHERE g.deleted_at IS NULL",
        " GROUP BY g.id ORDER BY (g.system_role IS NULL),g.system_role,g.name,g.id",
        " AND g.id=? GROUP BY g.id"
    );

    admin_resource!(
        admin_models,
        admin_model,
        ControlPlaneModelRow,
        ControlPlaneModel,
        "SELECT id,source_model_id,display_name,provider_name,enabled,price_unit_tokens, \
                    input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price, \
                    price_effective_at,advanced_billing,last_synced_at,created_at,updated_at \
             FROM models WHERE deleted_at IS NULL",
        " ORDER BY id",
        " AND id=?"
    );

    pub async fn admin_api_keys(
        &self,
        user_id: Option<Uuid>,
        filter: ApiKeyListFilter,
    ) -> Result<PageResult<ControlPlaneApiKey>, RepositoryError> {
        let page = filter.page.window(("api_keys", user_id, &filter.status))?;
        let mut reader = self.read().await?;
        let total = filtered_admin_api_keys(
            "count(*)",
            user_id,
            filter.status.as_deref(),
            page.pattern(),
        )
        .build_query_scalar()
        .fetch_one(&mut *reader)
        .await?;
        let mut query = filtered_admin_api_keys(
            ADMIN_API_KEY_COLUMNS,
            user_id,
            filter.status.as_deref(),
            page.pattern(),
        );
        page.push_sqlite(&mut query, "k.created_at", "k.id");
        let items = query
            .build_query_as::<ControlPlaneApiKeyRow>()
            .fetch_all(&mut *reader)
            .await?
            .into_iter()
            .map(ControlPlaneApiKeyRow::into_view)
            .collect::<Result<Vec<_>, _>>()?;
        Ok(page.finish(items, Some(total), |item| (item.created_at, item.id)))
    }

    pub async fn admin_api_key(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneApiKey>, RepositoryError> {
        let mut reader = self.read().await?;
        let mut query = QueryBuilder::new(format!(
            "SELECT {ADMIN_API_KEY_COLUMNS} {ADMIN_API_KEY_FROM} AND k.id = "
        ));
        query.push_bind(SqliteUuid(id));
        let row = query
            .build_query_as::<ControlPlaneApiKeyRow>()
            .fetch_optional(&mut *reader)
            .await?;
        row.map(ControlPlaneApiKeyRow::into_view).transpose()
    }

    admin_resource!(
        admin_api_key_policies,
        admin_api_key_policy,
        ControlPlaneApiKeyPolicyRow,
        ControlPlaneApiKeyPolicy,
        "SELECT id,name,allowed_group_ids,allowed_channel_ids,enabled,created_at,updated_at \
             FROM api_key_policies",
        " ORDER BY id",
        " WHERE id=?"
    );

    admin_resource!(
        admin_proxies,
        admin_proxy,
        ControlPlaneProxyRow,
        ControlPlaneProxy,
        "SELECT id,name,proxy_url,no_proxy_hosts,enabled, \
                    (username IS NOT NULL OR password IS NOT NULL) AS credential_configured, \
                    created_at,updated_at \
             FROM proxies",
        " ORDER BY id",
        " WHERE id=?"
    );

    pub async fn admin_config_templates(
        &self,
    ) -> Result<Vec<ControlPlaneConfigTemplate>, RepositoryError> {
        Ok(sqlx::query_as::<_, ControlPlaneConfigTemplateRow>(
            "SELECT id,name,description, \
                    CASE WHEN json_type(document,'$.api_format')='text' \
                         THEN json_extract(document,'$.api_format') END AS api_format, \
                    enabled,created_at,updated_at \
             FROM config_templates ORDER BY id",
        )
        .fetch_all(&mut *self.read().await?)
        .await?
        .into_iter()
        .map(ControlPlaneConfigTemplateRow::into_view)
        .collect())
    }

    /// Used by proxy diagnostics on behalf of the parent backend facade.
    pub async fn proxy_record(&self, id: Uuid) -> Result<Option<ProxyRecord>, RepositoryError> {
        let mut reader = self.read().await?;
        let row = sqlx::query_as::<_, ProxyRecordRow>(
            "SELECT id,name,proxy_url,username,password,no_proxy_hosts,enabled \
             FROM proxies WHERE id=?",
        )
        .bind(SqliteUuid(id))
        .fetch_optional(&mut *reader)
        .await?;
        row.map(ProxyRecordRow::into_record).transpose()
    }

    pub async fn control_plane_config_template_detail(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneConfigTemplateDetail>, RepositoryError> {
        let mut reader = self.read().await?;
        let row = sqlx::query_as::<_, ControlPlaneConfigTemplateDetailRow>(
            "SELECT id,name,description, \
                    CASE WHEN json_type(document,'$.api_format')='text' \
                         THEN json_extract(document,'$.api_format') END AS api_format, \
                    document,enabled,created_at,updated_at \
             FROM config_templates WHERE id=?",
        )
        .bind(SqliteUuid(id))
        .fetch_optional(&mut *reader)
        .await?;
        row.map(ControlPlaneConfigTemplateDetailRow::into_view)
            .transpose()
    }

    pub async fn audit_logs(
        &self,
        options: PageOptions,
    ) -> Result<PageResult<ConsoleAuditLog>, RepositoryError> {
        let page = options.window("audit_logs")?;
        let mut reader = self.read().await?;
        let mut query = QueryBuilder::new(format!(
            "SELECT {AUDIT_LOG_COLUMNS} FROM audit_logs WHERE TRUE"
        ));
        push_search(
            &mut query,
            page.pattern(),
            &["action", "object_type", "object_id", "correlation_id"],
        );
        page.push_sqlite(&mut query, "occurred_at", "id");
        let items = query
            .build_query_as::<ConsoleAuditLogRow>()
            .fetch_all(&mut *reader)
            .await?
            .into_iter()
            .map(ConsoleAuditLogRow::into_view)
            .collect::<Result<Vec<_>, _>>()?;
        Ok(page.finish(items, None, |item| (item.occurred_at, item.id)))
    }

    pub async fn own_api_keys(
        &self,
        user_id: Uuid,
        filter: ApiKeyListFilter,
    ) -> Result<PageResult<ConsoleApiKey>, RepositoryError> {
        let page = filter
            .page
            .window(("own_api_keys", user_id, &filter.status))?;
        let mut reader = self.read().await?;
        let total = filtered_own_api_keys(
            "count(*)",
            user_id,
            filter.status.as_deref(),
            page.pattern(),
        )
        .build_query_scalar()
        .fetch_one(&mut *reader)
        .await?;
        let mut query = filtered_own_api_keys(
            OWN_API_KEY_COLUMNS,
            user_id,
            filter.status.as_deref(),
            page.pattern(),
        );
        page.push_sqlite(&mut query, "k.created_at", "k.id");
        let items = query
            .build_query_as::<ConsoleApiKeyRow>()
            .fetch_all(&mut *reader)
            .await?
            .into_iter()
            .map(ConsoleApiKeyRow::into_view)
            .collect::<Result<Vec<_>, _>>()?;
        Ok(page.finish(items, Some(total), |item| (item.created_at, item.id)))
    }

    pub async fn own_api_key(
        &self,
        user_id: Uuid,
        id: Uuid,
    ) -> Result<Option<ConsoleApiKey>, RepositoryError> {
        let mut reader = self.read().await?;
        let row = sqlx::query_as::<_, ConsoleApiKeyRow>(
            "SELECT id,name,secret_value AS secret,status,expires_at, \
                    permissions,allowed_group_ids,allowed_channel_ids,requests_per_minute, \
                    max_concurrent_requests,quota_limit_amount,quota_used_amount,created_at,updated_at \
             FROM api_keys WHERE id=? AND user_id=? AND is_system=0 AND deleted_at IS NULL",
        )
        .bind(SqliteUuid(id))
        .bind(SqliteUuid(user_id))
        .fetch_optional(&mut *reader)
        .await?;
        row.map(ConsoleApiKeyRow::into_view).transpose()
    }

    pub async fn model_source_versions(&self) -> Result<ModelSourceVersions, RepositoryError> {
        let mut reader = self.read().await?;
        let rows = sqlx::query_as::<_, (String, SqliteUuid, SqliteTimestamp)>(
            "SELECT source_model_id,id,updated_at FROM models WHERE deleted_at IS NULL",
        )
        .fetch_all(&mut *reader)
        .await?;
        Ok(rows
            .into_iter()
            .map(|(source, id, updated_at)| (source, (id.0, updated_at.0)))
            .collect())
    }
}

#[derive(FromRow)]
pub(super) struct UserSettingsRow {
    pub(super) websocket_enabled: bool,
    pub(super) updated_at: SqliteTimestamp,
}

impl UserSettingsRow {
    pub(super) fn into_view(self) -> UserSettingsView {
        UserSettingsView {
            websocket_enabled: self.websocket_enabled,
            updated_at: self.updated_at.0,
        }
    }
}

#[derive(FromRow)]
pub(super) struct ControlPlaneUserRow {
    pub(super) id: SqliteUuid,
    pub(super) email: Option<String>,
    pub(super) display_name: String,
    pub(super) role: String,
    pub(super) status: String,
    pub(super) can_reissue_invitation: bool,
    pub(super) password_change_required: bool,
    pub(super) temporary_password_expires_at: Option<SqliteTimestamp>,
    pub(super) user_group_id: SqliteUuid,
    pub(super) default_api_key_policy_id: Option<SqliteUuid>,
    pub(super) effective_api_key_policy_id: Option<SqliteUuid>,
    pub(super) websocket_enabled: bool,
    pub(super) balance_amount: SqliteAmount,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ControlPlaneUserRow {
    pub(super) fn into_view(self) -> Result<ControlPlaneUser, RepositoryError> {
        Ok(ControlPlaneUser {
            id: self.id.0,
            email: self.email,
            display_name: self.display_name,
            role: self.role,
            status: self.status,
            can_reissue_invitation: self.can_reissue_invitation,
            password_change_required: self.password_change_required,
            temporary_password_expires_at: self.temporary_password_expires_at.map(|value| value.0),
            user_group_id: self.user_group_id.0,
            default_api_key_policy_id: self.default_api_key_policy_id.map(|value| value.0),
            effective_api_key_policy_id: self.effective_api_key_policy_id.map(|value| value.0),
            websocket_enabled: self.websocket_enabled,
            balance_amount: self.balance_amount.0,
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        })
    }
}

#[derive(FromRow)]
pub(super) struct ControlPlaneUserGroupRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) description: Option<String>,
    pub(super) default_api_key_policy_id: Option<SqliteUuid>,
    pub(super) visible_codex_quota_group_ids: String,
    pub(super) filter_fast_mode: bool,
    pub(super) system_role: Option<String>,
    pub(super) member_count: i64,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ControlPlaneUserGroupRow {
    pub(super) fn into_view(self) -> Result<ControlPlaneUserGroup, RepositoryError> {
        Ok(ControlPlaneUserGroup {
            id: self.id.0,
            name: self.name,
            description: self.description,
            default_api_key_policy_id: self.default_api_key_policy_id.map(|value| value.0),
            visible_codex_quota_group_ids: uuid_list(&self.visible_codex_quota_group_ids)?,
            filter_fast_mode: self.filter_fast_mode,
            system_role: self.system_role,
            member_count: self.member_count,
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        })
    }
}

#[derive(FromRow)]
pub(super) struct ControlPlaneModelRow {
    pub(super) id: SqliteUuid,
    pub(super) source_model_id: String,
    pub(super) display_name: String,
    pub(super) provider_name: Option<String>,
    pub(super) enabled: bool,
    pub(super) price_unit_tokens: i64,
    pub(super) input_unit_price: SqliteUnitPrice,
    pub(super) cached_input_unit_price: SqliteUnitPrice,
    pub(super) cache_write_unit_price: SqliteUnitPrice,
    pub(super) output_unit_price: SqliteUnitPrice,
    pub(super) price_effective_at: SqliteTimestamp,
    pub(super) advanced_billing: String,
    pub(super) last_synced_at: Option<SqliteTimestamp>,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ControlPlaneModelRow {
    pub(super) fn into_view(self) -> Result<ControlPlaneModel, RepositoryError> {
        Ok(ControlPlaneModel {
            id: self.id.0,
            source_model_id: self.source_model_id,
            display_name: self.display_name,
            provider_name: self.provider_name,
            enabled: self.enabled,
            price_unit_tokens: self.price_unit_tokens,
            input_unit_price: self.input_unit_price.0,
            cached_input_unit_price: self.cached_input_unit_price.0,
            cache_write_unit_price: self.cache_write_unit_price.0,
            output_unit_price: self.output_unit_price.0,
            price_effective_at: self.price_effective_at.0,
            advanced_billing: json_column(&self.advanced_billing)?,
            last_synced_at: self.last_synced_at.map(|value| value.0),
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        })
    }
}

#[derive(FromRow)]
pub(super) struct ControlPlaneApiKeyRow {
    pub(super) id: SqliteUuid,
    pub(super) user_id: SqliteUuid,
    pub(super) user_status: String,
    pub(super) name: String,
    pub(super) secret: String,
    pub(super) status: String,
    pub(super) expires_at: Option<SqliteTimestamp>,
    pub(super) permissions: String,
    pub(super) allowed_group_ids: String,
    pub(super) allowed_channel_ids: String,
    pub(super) requests_per_minute: Option<i32>,
    pub(super) max_concurrent_requests: Option<i32>,
    pub(super) quota_limit_amount: Option<SqliteAmount>,
    pub(super) quota_used_amount: SqliteAmount,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ControlPlaneApiKeyRow {
    pub(super) fn into_view(self) -> Result<ControlPlaneApiKey, RepositoryError> {
        Ok(ControlPlaneApiKey {
            id: self.id.0,
            user_id: self.user_id.0,
            user_status: self.user_status,
            name: self.name,
            secret: self.secret,
            status: self.status,
            expires_at: self.expires_at.map(|value| value.0),
            permissions: string_list(&self.permissions)?,
            allowed_group_ids: uuid_list(&self.allowed_group_ids)?,
            allowed_channel_ids: uuid_list(&self.allowed_channel_ids)?,
            requests_per_minute: self.requests_per_minute,
            max_concurrent_requests: self.max_concurrent_requests,
            quota_limit_amount: self.quota_limit_amount.map(|value| value.0),
            quota_used_amount: self.quota_used_amount.0,
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        })
    }
}

#[derive(FromRow)]
pub(super) struct ControlPlaneApiKeyPolicyRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) allowed_group_ids: String,
    pub(super) allowed_channel_ids: String,
    pub(super) enabled: bool,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ControlPlaneApiKeyPolicyRow {
    pub(super) fn into_view(self) -> Result<ControlPlaneApiKeyPolicy, RepositoryError> {
        Ok(ControlPlaneApiKeyPolicy {
            id: self.id.0,
            name: self.name,
            allowed_group_ids: uuid_list(&self.allowed_group_ids)?,
            allowed_channel_ids: uuid_list(&self.allowed_channel_ids)?,
            enabled: self.enabled,
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        })
    }
}

#[derive(FromRow)]
pub(super) struct ControlPlaneProxyRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) proxy_url: String,
    pub(super) no_proxy_hosts: String,
    pub(super) enabled: bool,
    pub(super) credential_configured: bool,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ControlPlaneProxyRow {
    pub(super) fn into_view(self) -> Result<ControlPlaneProxy, RepositoryError> {
        Ok(ControlPlaneProxy {
            id: self.id.0,
            name: self.name,
            proxy_url: audit_proxy_url(&self.proxy_url),
            no_proxy_hosts: string_list(&self.no_proxy_hosts)?,
            enabled: self.enabled,
            credential_configured: self.credential_configured,
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        })
    }
}

#[derive(FromRow)]
pub(super) struct ControlPlaneConfigTemplateRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) description: Option<String>,
    pub(super) api_format: Option<String>,
    pub(super) enabled: bool,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ControlPlaneConfigTemplateRow {
    pub(super) fn into_view(self) -> ControlPlaneConfigTemplate {
        ControlPlaneConfigTemplate {
            id: self.id.0,
            name: self.name,
            description: self.description,
            api_format: self.api_format,
            enabled: self.enabled,
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        }
    }
}

#[derive(FromRow)]
pub(super) struct ControlPlaneConfigTemplateDetailRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) description: Option<String>,
    pub(super) api_format: Option<String>,
    pub(super) document: String,
    pub(super) enabled: bool,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ControlPlaneConfigTemplateDetailRow {
    pub(super) fn into_view(self) -> Result<ControlPlaneConfigTemplateDetail, RepositoryError> {
        Ok(ControlPlaneConfigTemplateDetail {
            id: self.id.0,
            name: self.name,
            description: self.description,
            api_format: self.api_format,
            document: json_column(&self.document)?,
            enabled: self.enabled,
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        })
    }
}

#[derive(FromRow)]
pub(super) struct ConsoleAuditLogRow {
    pub(super) id: SqliteUuid,
    pub(super) occurred_at: SqliteTimestamp,
    pub(super) actor_user_id: Option<SqliteUuid>,
    pub(super) actor_type: String,
    pub(super) actor_role: Option<String>,
    pub(super) action: String,
    pub(super) object_type: String,
    pub(super) object_id: SqliteUuid,
    pub(super) before_redacted: Option<String>,
    pub(super) after_redacted: Option<String>,
    pub(super) correlation_id: Option<String>,
    pub(super) reason: Option<String>,
}

impl ConsoleAuditLogRow {
    pub(super) fn into_view(self) -> Result<ConsoleAuditLog, RepositoryError> {
        Ok(ConsoleAuditLog {
            id: self.id.0,
            occurred_at: self.occurred_at.0,
            actor_user_id: self.actor_user_id.map(|value| value.0),
            actor_type: self.actor_type,
            actor_role: self.actor_role,
            action: self.action,
            object_type: self.object_type,
            object_id: self.object_id.0,
            before_redacted: json_column_optional(self.before_redacted)?,
            after_redacted: json_column_optional(self.after_redacted)?,
            correlation_id: self.correlation_id,
            reason: self.reason,
        })
    }
}

#[derive(FromRow)]
pub(super) struct ConsoleApiKeyRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) secret: String,
    pub(super) status: String,
    pub(super) expires_at: Option<SqliteTimestamp>,
    pub(super) permissions: String,
    pub(super) allowed_group_ids: String,
    pub(super) allowed_channel_ids: String,
    pub(super) requests_per_minute: Option<i32>,
    pub(super) max_concurrent_requests: Option<i32>,
    pub(super) quota_limit_amount: Option<SqliteAmount>,
    pub(super) quota_used_amount: SqliteAmount,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl ConsoleApiKeyRow {
    pub(super) fn into_view(self) -> Result<ConsoleApiKey, RepositoryError> {
        Ok(ConsoleApiKey {
            id: self.id.0,
            name: self.name,
            secret: self.secret,
            status: self.status,
            expires_at: self.expires_at.map(|value| value.0),
            permissions: string_list(&self.permissions)?,
            allowed_group_ids: uuid_list(&self.allowed_group_ids)?,
            allowed_channel_ids: uuid_list(&self.allowed_channel_ids)?,
            requests_per_minute: self.requests_per_minute,
            max_concurrent_requests: self.max_concurrent_requests,
            quota_limit_amount: self.quota_limit_amount.map(|value| value.0),
            quota_used_amount: self.quota_used_amount.0,
            created_at: self.created_at.0,
            updated_at: self.updated_at.0,
        })
    }
}

pub(super) fn uuid_array_text(values: &[Uuid]) -> Result<String, RepositoryError> {
    json_text(&values.iter().map(Uuid::to_string).collect::<Vec<_>>())
}

// ---------------------------------------------------------------------------
// Self-service API-key options and ownership
// ---------------------------------------------------------------------------

impl SqliteControlPlaneRepository {
    pub async fn own_api_key_options(
        &self,
        user_id: Uuid,
    ) -> Result<SelfApiKeyOptions, RepositoryError> {
        let mut reader = self.read().await?;
        let mut transaction = reader.begin().await?;
        let policy = sqlx::query_as::<_, SelfApiKeyPolicyRow>(
            "SELECT p.id,p.name,p.allowed_group_ids,p.enabled \
             FROM users AS u \
             JOIN user_groups AS g ON g.id=u.user_group_id AND g.deleted_at IS NULL \
             JOIN api_key_policies AS p \
               ON p.id=COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) \
             WHERE u.id=? AND u.status='active' AND u.deleted_at IS NULL",
        )
        .bind(SqliteUuid(user_id))
        .fetch_optional(&mut *transaction)
        .await?
        .map(SelfApiKeyPolicyRow::into_policy)
        .transpose()?;
        let topology = crate::persistence::upstream_topology::sqlite_load(&mut transaction).await?;
        let (groups, channels) = authorization::options(&topology, policy.as_ref());
        Ok(SelfApiKeyOptions {
            policy_id: policy.as_ref().map(|p| p.id),
            policy_name: policy.as_ref().map(|p| p.name.clone()),
            policy_enabled: policy.as_ref().is_some_and(|p| p.enabled),
            groups,
            channels,
        })
    }
}

#[derive(FromRow)]
pub(super) struct SelfApiKeyPolicyRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) allowed_group_ids: String,
    pub(super) enabled: bool,
}

impl SelfApiKeyPolicyRow {
    pub(super) fn into_policy(self) -> Result<SelfApiKeyPolicy, RepositoryError> {
        Ok(SelfApiKeyPolicy {
            id: self.id.0,
            name: self.name,
            allowed_group_ids: uuid_list(&self.allowed_group_ids)?,
            enabled: self.enabled,
        })
    }
}

pub(super) fn same_uuid_set(left: &[Uuid], right: &[Uuid]) -> bool {
    left.len() == right.len()
        && left.iter().copied().collect::<HashSet<_>>()
            == right.iter().copied().collect::<HashSet<_>>()
}

pub(super) fn validate_target_lists(
    allowed_group_ids: &[Uuid],
    allowed_channel_ids: &[Uuid],
    allow_empty: bool,
) -> Result<(), RepositoryError> {
    if (!allow_empty && allowed_group_ids.is_empty() && allowed_channel_ids.is_empty())
        || allowed_group_ids
            .iter()
            .copied()
            .collect::<HashSet<_>>()
            .len()
            != allowed_group_ids.len()
        || allowed_channel_ids
            .iter()
            .copied()
            .collect::<HashSet<_>>()
            .len()
            != allowed_channel_ids.len()
    {
        return Err(RepositoryError::Validation);
    }
    Ok(())
}

pub(super) fn validate_api_key_limits(
    requests_per_minute: Option<i32>,
    max_concurrent_requests: Option<i32>,
    quota_limit_amount: Option<Decimal>,
) -> Result<(), RepositoryError> {
    if requests_per_minute.is_some_and(|value| value <= 0)
        || max_concurrent_requests.is_some_and(|value| value <= 0)
        || quota_limit_amount.is_some_and(|value| value.is_sign_negative())
    {
        return Err(RepositoryError::Validation);
    }
    Ok(())
}

pub(super) fn validate_self_api_key_input(
    name: &str,
    allowed_group_ids: &[Uuid],
    allowed_channel_ids: &[Uuid],
    requests_per_minute: Option<i32>,
    max_concurrent_requests: Option<i32>,
    quota_limit_amount: Option<Decimal>,
    allow_empty_targets: bool,
) -> Result<(), RepositoryError> {
    if name.trim().is_empty() {
        return Err(RepositoryError::Validation);
    }
    validate_target_lists(allowed_group_ids, allowed_channel_ids, allow_empty_targets)?;
    validate_api_key_limits(
        requests_per_minute,
        max_concurrent_requests,
        quota_limit_amount,
    )
}

pub(super) fn validate_admin_api_key_input(
    name: &str,
    permissions: &[String],
    allowed_group_ids: &[Uuid],
    allowed_channel_ids: &[Uuid],
    requests_per_minute: Option<i32>,
    max_concurrent_requests: Option<i32>,
    quota_limit_amount: Option<Decimal>,
) -> Result<(), RepositoryError> {
    if name.trim().is_empty()
        || permissions.is_empty()
        || permissions.iter().collect::<HashSet<_>>().len() != permissions.len()
    {
        return Err(RepositoryError::Validation);
    }
    validate_target_lists(allowed_group_ids, allowed_channel_ids, false)?;
    validate_api_key_limits(
        requests_per_minute,
        max_concurrent_requests,
        quota_limit_amount,
    )
}
