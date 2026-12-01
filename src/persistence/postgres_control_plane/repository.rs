use super::*;

macro_rules! admin_resource {
    ($list:ident, $detail:ident, $view:ty, $select:literal, $list_tail:literal, $detail_tail:literal) => {
        pub async fn $list(&self) -> Result<Vec<$view>, RepositoryError> {
            Ok(sqlx::query_as(concat!($select, $list_tail))
                .fetch_all(&self.pool)
                .await?)
        }

        pub async fn $detail(&self, id: Uuid) -> Result<Option<$view>, RepositoryError> {
            Ok(sqlx::query_as(concat!($select, $detail_tail))
                .bind(id)
                .fetch_optional(&self.pool)
                .await?)
        }
    };
}

pub(super) const ADMIN_USER_COLUMNS: &str = "u.id,u.email,u.display_name,u.role,u.status, \
                    (u.password_hash IS NULL AND u.email IS NOT NULL AND u.status IN ('invited','suspended','disabled')) AS can_reissue_invitation, \
                    u.password_change_required,u.temporary_password_expires_at, \
                    u.user_group_id,u.default_api_key_policy_id, \
                    COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) AS effective_api_key_policy_id, \
                    u.websocket_enabled,u.balance_amount,u.created_at,u.updated_at";
pub(super) const ADMIN_USER_FROM: &str = "FROM users AS u \
             JOIN user_groups AS g ON g.id=u.user_group_id AND g.deleted_at IS NULL \
             WHERE NOT u.is_system AND u.deleted_at IS NULL";

pub(super) fn filtered_admin_users(
    columns: &str,
    filter: &UserListFilter,
    pattern: Option<&str>,
) -> QueryBuilder<Postgres> {
    let mut query = QueryBuilder::new(format!("SELECT {columns} {ADMIN_USER_FROM}"));
    if let Some(role) = filter.role {
        query.push(" AND u.role = ").push_bind(role.as_str());
    }
    if let Some(status) = &filter.status {
        query.push(" AND u.status = ").push_bind(status.clone());
    }
    if let Some(group_id) = filter.user_group_id {
        query.push(" AND u.user_group_id = ").push_bind(group_id);
    }
    push_search(&mut query, pattern, &["u.email", "u.display_name"]);
    query
}

pub(super) const ADMIN_API_KEY_COLUMNS: &str = "k.id, k.user_id, u.status AS user_status, k.name, k.secret_value AS secret, k.status, k.expires_at, k.permissions, k.allowed_group_ids, k.allowed_channel_ids, k.requests_per_minute, k.max_concurrent_requests, k.quota_limit_amount, k.quota_used_amount, k.created_at, k.updated_at";
pub(super) const ADMIN_API_KEY_FROM: &str = "FROM api_keys k JOIN users u ON u.id=k.user_id WHERE NOT k.is_system AND k.deleted_at IS NULL AND u.deleted_at IS NULL";

pub(super) fn filtered_admin_api_keys(
    columns: &str,
    user_id: Option<Uuid>,
    status: Option<&str>,
    pattern: Option<&str>,
) -> QueryBuilder<Postgres> {
    let mut query = QueryBuilder::new(format!("SELECT {columns} {ADMIN_API_KEY_FROM}"));
    if let Some(user_id) = user_id {
        query.push(" AND k.user_id = ").push_bind(user_id);
    }
    if let Some(status) = status {
        query.push(" AND k.status = ").push_bind(status.to_owned());
    }
    push_search(
        &mut query,
        pattern,
        &["k.name", "u.email", "u.display_name"],
    );
    query
}

pub(super) const AUDIT_LOG_COLUMNS: &str = "id,occurred_at,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id,reason";

pub(super) const OWN_API_KEY_COLUMNS: &str = "id,name,secret_value AS secret,status,expires_at, \
                    permissions,allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests, \
                    quota_limit_amount,quota_used_amount,created_at,updated_at";

pub(super) fn filtered_own_api_keys(
    columns: &str,
    user_id: Uuid,
    status: Option<&str>,
    pattern: Option<&str>,
) -> QueryBuilder<Postgres> {
    let mut query = QueryBuilder::new(format!(
        "SELECT {columns} FROM api_keys AS k WHERE NOT k.is_system AND k.deleted_at IS NULL AND k.user_id = "
    ));
    query.push_bind(user_id);
    if let Some(status) = status {
        query.push(" AND k.status = ").push_bind(status.to_owned());
    }
    push_search(&mut query, pattern, &["k.name"]);
    query
}

pub(super) fn push_search(
    query: &mut QueryBuilder<Postgres>,
    pattern: Option<&str>,
    columns: &[&str],
) {
    if let Some(pattern) = pattern {
        query.push(" AND (");
        let mut terms = query.separated(" OR ");
        for column in columns {
            terms
                .push(format!("{column} ILIKE "))
                .push_bind_unseparated(pattern.to_owned())
                .push_unseparated(" ESCAPE '\\'");
        }
        terms.push_unseparated(")");
    }
}

impl PostgresControlPlaneRepository {
    pub async fn topology(
        &self,
    ) -> Result<crate::persistence::UpstreamTopologyRecords, RepositoryError> {
        let mut transaction = self.pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *transaction)
            .await?;
        let topology = crate::persistence::upstream_topology::pg_load(&mut transaction).await?;
        transaction.commit().await?;
        Ok(topology)
    }

    pub async fn routing_profiles(
        &self,
    ) -> Result<
        Vec<crate::persistence::upstream_topology::profiles::RoutingProfileView>,
        RepositoryError,
    > {
        let mut connection = self.pool.acquire().await?;
        crate::persistence::upstream_topology::profiles::postgres(&mut connection).await
    }

    pub async fn upstream_credentials(
        &self,
    ) -> Result<Vec<crate::persistence::UpstreamCredentialView>, RepositoryError> {
        let mut tx = self.pool.begin().await?;
        let records = crate::persistence::upstream_credentials::pg_records(&mut tx).await?;
        let bindings = crate::persistence::upstream_credentials::pg_bindings(&mut tx).await?;
        tx.commit().await?;
        Ok(records
            .iter()
            .filter(|record| record.deleted_at.is_none())
            .map(|record| record.view(&bindings))
            .collect())
    }

    pub async fn upstream_credential_detail(
        &self,
        id: Uuid,
    ) -> Result<Option<crate::persistence::UpstreamCredentialDetail>, RepositoryError> {
        let mut tx = self.pool.begin().await?;
        let record = crate::persistence::upstream_credentials::pg_records(&mut tx)
            .await?
            .into_iter()
            .find(|record| record.id == id && record.deleted_at.is_none());
        let bindings = crate::persistence::upstream_credentials::pg_bindings(&mut tx).await?;
        tx.commit().await?;
        Ok(
            record.map(|record| crate::persistence::UpstreamCredentialDetail {
                credential: record.view(&bindings),
                secret: record.secret,
            }),
        )
    }

    #[must_use]
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    /// Ensures the hidden, administrator-owned identity used solely by
    /// periodic upstream test request logs. Its API key secret is generated at
    /// first startup and never returned through a management API.
    pub async fn ensure_system_probe_identity(
        &self,
    ) -> Result<SystemProbeIdentity, RepositoryError> {
        let mut transaction = self.begin_serializable().await?;
        let user_created = sqlx::query_scalar::<_, bool>(
            "INSERT INTO users
             (id,email,display_name,role,status,balance_amount,user_group_id,is_system)
             VALUES ($1,NULL,$2,'admin','active',0,$3,true)
             ON CONFLICT DO NOTHING
             RETURNING true",
        )
        .bind(SYSTEM_PROBE_USER_ID)
        .bind(SYSTEM_PROBE_DISPLAY_NAME)
        .bind(DEFAULT_ADMIN_GROUP_ID)
        .fetch_optional(&mut *transaction)
        .await?
        .unwrap_or(false);
        let key_created = sqlx::query_scalar::<_, bool>(
            "INSERT INTO api_keys
             (id,user_id,name,secret_value,status,permissions,
              allowed_group_ids,allowed_channel_ids,is_system)
             VALUES (
                 $1,$2,$3,$4,'active',
                 ARRAY['proxy','models.read']::text[],
                 ARRAY[]::uuid[],ARRAY[]::uuid[],true
             )
             ON CONFLICT DO NOTHING
             RETURNING true",
        )
        .bind(SYSTEM_PROBE_API_KEY_ID)
        .bind(SYSTEM_PROBE_USER_ID)
        .bind(SYSTEM_PROBE_API_KEY_NAME)
        .bind(generate_api_key_secret())
        .fetch_optional(&mut *transaction)
        .await?
        .unwrap_or(false);

        let valid = sqlx::query_scalar::<_, bool>(
            "SELECT EXISTS(
                 SELECT 1
                 FROM api_keys AS key
                 JOIN users AS user_account ON user_account.id=key.user_id
                 WHERE key.id=$1
                   AND key.user_id=$2
                   AND key.is_system
                   AND key.deleted_at IS NULL
                   AND user_account.is_system
                   AND user_account.status='active'
                   AND user_account.role='admin'
                   AND user_account.deleted_at IS NULL
             )",
        )
        .bind(SYSTEM_PROBE_API_KEY_ID)
        .bind(SYSTEM_PROBE_USER_ID)
        .fetch_one(&mut *transaction)
        .await?;
        if !valid {
            return Err(RepositoryError::Validation);
        }
        if user_created || key_created {
            sqlx::query(
                "INSERT INTO audit_logs
                 (id,actor_type,action,object_type,object_id,before_redacted,after_redacted)
                 VALUES ($1,'system','initialize','system_probe_identity',$2,'{}',$3)",
            )
            .bind(Uuid::new_v4())
            .bind(SYSTEM_PROBE_API_KEY_ID)
            .bind(json!({
                "user_id": SYSTEM_PROBE_USER_ID,
                "api_key_id": SYSTEM_PROBE_API_KEY_ID,
            }))
            .execute(&mut *transaction)
            .await?;
        }
        transaction.commit().await?;
        Ok(SystemProbeIdentity {
            user_id: SYSTEM_PROBE_USER_ID,
            api_key_id: SYSTEM_PROBE_API_KEY_ID,
        })
    }

    /// Inserts the first database-backed system policy from bootstrap TOML.
    ///
    /// Existing rows are never overwritten; later runtime reads use the
    /// database as the sole source of truth.
    pub async fn ensure_system_settings(
        &self,
        input: SystemSettingsInput,
    ) -> Result<(), RepositoryError> {
        validate_system_settings_input(&input)?;
        let value = serde_json::to_value(&input).expect("system settings serialize");
        let mut transaction = self.begin_serializable().await?;
        let inserted = sqlx::query_scalar::<_, DateTime<Utc>>(
            "INSERT INTO system_settings (setting_key,value) VALUES ($1,$2) \
             ON CONFLICT (setting_key) DO NOTHING RETURNING updated_at",
        )
        .bind(FORWARDING_SETTINGS_KEY)
        .bind(&value)
        .fetch_optional(&mut *transaction)
        .await?;
        if inserted.is_some() {
            sqlx::query(
                "INSERT INTO audit_logs \
                 (id,actor_type,action,object_type,object_id,before_redacted,after_redacted) \
                 VALUES ($1,'system','initialize','system_settings',$2,'{}',$3)",
            )
            .bind(Uuid::new_v4())
            .bind(forwarding_settings_object_id())
            .bind(system_settings_audit_value(&value))
            .execute(&mut *transaction)
            .await?;
        }
        transaction.commit().await?;
        Ok(())
    }

    pub async fn load(&self) -> Result<ControlPlaneRecords, RepositoryError> {
        let mut transaction = self.pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *transaction)
            .await?;
        let records = Self::load_transaction(&mut transaction).await?;
        transaction.commit().await?;
        Ok(records)
    }

    /// Loads every record needed to build one coherent data-plane snapshot.
    pub async fn load_runtime(&self) -> Result<RuntimeConfigRecords, RepositoryError> {
        let mut transaction = self.pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *transaction)
            .await?;
        let records = Self::load_runtime_transaction(&mut transaction).await?;
        transaction.commit().await?;
        Ok(records)
    }

    pub(crate) async fn load_runtime_transaction(
        transaction: &mut Transaction<'_, Postgres>,
    ) -> Result<RuntimeConfigRecords, RepositoryError> {
        Ok(RuntimeConfigRecords {
            plugin_records: crate::persistence::plugins::postgres::load(transaction).await?,
            control_plane: Self::load_transaction(transaction).await?,
            system_settings: Self::load_system_settings_transaction(transaction).await?,
        })
    }

    pub(crate) async fn load_system_settings_transaction(
        transaction: &mut Transaction<'_, Postgres>,
    ) -> Result<SystemSettingsRecord, RepositoryError> {
        sqlx::query_as::<_, SystemSettingsRecord>(
            "SELECT setting_key,value,updated_at FROM system_settings WHERE setting_key=$1",
        )
        .bind(FORWARDING_SETTINGS_KEY)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::NotFound)
    }

    pub async fn system_settings(&self) -> Result<SystemSettingsView, RepositoryError> {
        let record = sqlx::query_as::<_, SystemSettingsRecord>(
            "SELECT setting_key,value,updated_at FROM system_settings WHERE setting_key=$1",
        )
        .bind(FORWARDING_SETTINGS_KEY)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(RepositoryError::NotFound)?;
        system_settings_view(record)
    }

    pub async fn user_settings(
        &self,
        user_id: Uuid,
    ) -> Result<Option<UserSettingsView>, RepositoryError> {
        sqlx::query_as::<_, UserSettingsView>(
            "SELECT websocket_enabled,updated_at
             FROM users
             WHERE id=$1 AND status='active' AND deleted_at IS NULL",
        )
        .bind(user_id)
        .fetch_optional(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub(crate) async fn update_user_settings(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        user_id: Uuid,
        input: UserSettingsInput,
    ) -> Result<Option<UserSettingsView>, RepositoryError> {
        sqlx::query_as::<_, UserSettingsView>(
            "UPDATE users
             SET websocket_enabled=$2
             WHERE id=$1 AND status='active' AND deleted_at IS NULL
             RETURNING websocket_enabled,updated_at",
        )
        .bind(user_id)
        .bind(input.websocket_enabled)
        .fetch_optional(&mut **transaction)
        .await
        .map_err(RepositoryError::from)
    }

    pub(crate) async fn load_transaction(
        transaction: &mut Transaction<'_, Postgres>,
    ) -> Result<ControlPlaneRecords, RepositoryError> {
        crate::persistence::upstream_topology::pg_load_control_plane(transaction).await
    }

    pub(crate) async fn begin_serializable(
        &self,
    ) -> Result<Transaction<'_, Postgres>, RepositoryError> {
        let mut transaction = self.pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL SERIALIZABLE")
            .execute(&mut *transaction)
            .await?;
        Ok(transaction)
    }

    pub(crate) async fn active_user_exists(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        id: Uuid,
    ) -> Result<bool, RepositoryError> {
        Ok(sqlx::query_scalar::<_, bool>(
            "SELECT EXISTS( \
                SELECT 1 FROM users \
                WHERE id=$1 AND status='active' AND deleted_at IS NULL \
            )",
        )
        .bind(id)
        .fetch_one(&mut **transaction)
        .await?)
    }

    pub(crate) async fn active_admin_exists(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        id: Uuid,
    ) -> Result<bool, RepositoryError> {
        Ok(sqlx::query_scalar::<_, bool>(
            "SELECT EXISTS( \
                SELECT 1 FROM users \
                WHERE id=$1 AND status='active' AND role='admin' AND deleted_at IS NULL \
            )",
        )
        .bind(id)
        .fetch_one(&mut **transaction)
        .await?)
    }

    /// Applies an idempotent system-owned temporary disable only when the
    /// current persisted policy still matches the supplied sanitized failure
    /// trigger. The caller owns snapshot publication after a returned change.
    pub(crate) async fn automatically_disable_channel(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        id: Uuid,
        trigger: &AutomaticDisableTrigger,
    ) -> Result<Option<MutationResult>, RepositoryError> {
        let settings = system_settings_input_for_update(transaction).await?;
        if !automatic_disable_matches(&settings, trigger) {
            return Ok(None);
        }

        let before = capability_audit(transaction, id).await?;
        if !before["deleted_at"].is_null() {
            return Ok(None);
        }
        if before["enabled"].as_bool() != Some(true)
            || before["auto_disable_allowed"].as_bool() != Some(true)
            || before["auto_disabled"].as_bool() == Some(true)
        {
            return Ok(None);
        }
        let reason = automatic_disable_reason(trigger);
        let updated_at = sqlx::query_scalar(
            "UPDATE channel_capabilities
             SET auto_disabled=true, auto_disable_reason=$2, auto_disable_at=now(),
                 revision=gen_random_uuid()
             WHERE id=$1 AND deleted_at IS NULL
             RETURNING updated_at",
        )
        .bind(id)
        .bind(&reason)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::NotFound)?;
        Ok(Some(MutationResult {
            id,
            object_type: "channel_capability",
            action: "auto_disable",
            before_redacted: before,
            after_redacted: capability_audit(transaction, id).await?,
            created_secret: None,
            reason: Some(reason),
            updated_at,
            correlation_id: None,
        }))
    }

    /// Clears a temporary automatic disable after a successful scheduled
    /// upstream test when automatic recovery remains enabled in the current
    /// persisted settings. The caller owns snapshot publication after a
    /// returned change.
    pub(crate) async fn automatically_recover_channel(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        id: Uuid,
    ) -> Result<Option<MutationResult>, RepositoryError> {
        let settings = system_settings_input_for_update(transaction).await?;
        if !settings.scheduled_testing.auto_recover {
            return Ok(None);
        }

        let before = capability_audit(transaction, id).await?;
        if !before["deleted_at"].is_null() {
            return Ok(None);
        }
        if before["enabled"].as_bool() != Some(true)
            || before["auto_disabled"].as_bool() != Some(true)
        {
            return Ok(None);
        }
        let reason = "scheduled test succeeded".to_owned();
        let updated_at = sqlx::query_scalar(
            "UPDATE channel_capabilities
             SET auto_disabled=false, auto_disable_reason=NULL, auto_disable_at=NULL,
                 revision=gen_random_uuid()
             WHERE id=$1 AND deleted_at IS NULL
             RETURNING updated_at",
        )
        .bind(id)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::NotFound)?;
        Ok(Some(MutationResult {
            id,
            object_type: "channel_capability",
            action: "auto_recover",
            before_redacted: before,
            after_redacted: capability_audit(transaction, id).await?,
            created_secret: None,
            reason: Some(reason),
            updated_at,
            correlation_id: None,
        }))
    }

    pub async fn admin_users(
        &self,
        filter: UserListFilter,
    ) -> Result<PageResult<ControlPlaneUser>, RepositoryError> {
        let page =
            filter
                .page
                .window(("users", filter.role, &filter.status, filter.user_group_id))?;
        let total = filtered_admin_users("count(*)", &filter, page.pattern())
            .build_query_scalar()
            .fetch_one(&self.pool)
            .await?;
        let mut query = filtered_admin_users(ADMIN_USER_COLUMNS, &filter, page.pattern());
        page.push_postgres(&mut query, "u.created_at", "u.id");
        let items = query
            .build_query_as::<ControlPlaneUser>()
            .fetch_all(&self.pool)
            .await?;
        Ok(page.finish(items, Some(total), |item| (item.created_at, item.id)))
    }

    pub async fn admin_user(&self, id: Uuid) -> Result<Option<ControlPlaneUser>, RepositoryError> {
        let mut query = QueryBuilder::new(format!(
            "SELECT {ADMIN_USER_COLUMNS} {ADMIN_USER_FROM} AND u.id = "
        ));
        query.push_bind(id);
        let row = query
            .build_query_as::<ControlPlaneUser>()
            .fetch_optional(&self.pool)
            .await?;
        Ok(row)
    }

    admin_resource!(
        admin_user_groups,
        admin_user_group,
        ControlPlaneUserGroup,
        "SELECT g.id,g.name,g.description,g.default_api_key_policy_id, \
                    ARRAY( \
                        SELECT visibility.channel_group_id \
                        FROM user_group_codex_quota_visibility AS visibility \
                        WHERE visibility.user_group_id=g.id \
                        ORDER BY visibility.channel_group_id \
                    ) AS visible_codex_quota_group_ids, \
                    g.filter_fast_mode, \
                    g.system_role, \
                    count(u.id) FILTER (WHERE u.deleted_at IS NULL AND NOT u.is_system) AS member_count, \
                    g.created_at,g.updated_at \
             FROM user_groups AS g \
             LEFT JOIN users AS u ON u.user_group_id=g.id \
             WHERE g.deleted_at IS NULL",
        " GROUP BY g.id ORDER BY g.system_role NULLS LAST,g.name,g.id",
        " AND g.id=$1 GROUP BY g.id"
    );

    admin_resource!(
        admin_models,
        admin_model,
        ControlPlaneModel,
        "SELECT id,source_model_id,display_name,provider_name,enabled,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at,advanced_billing,last_synced_at,created_at,updated_at FROM models WHERE deleted_at IS NULL",
        " ORDER BY id",
        " AND id=$1"
    );

    pub async fn admin_api_keys(
        &self,
        user_id: Option<Uuid>,
        filter: ApiKeyListFilter,
    ) -> Result<PageResult<ControlPlaneApiKey>, RepositoryError> {
        let page = filter.page.window(("api_keys", user_id, &filter.status))?;
        let total = filtered_admin_api_keys(
            "count(*)",
            user_id,
            filter.status.as_deref(),
            page.pattern(),
        )
        .build_query_scalar()
        .fetch_one(&self.pool)
        .await?;
        let mut query = filtered_admin_api_keys(
            ADMIN_API_KEY_COLUMNS,
            user_id,
            filter.status.as_deref(),
            page.pattern(),
        );
        page.push_postgres(&mut query, "k.created_at", "k.id");
        let items = query
            .build_query_as::<ControlPlaneApiKey>()
            .fetch_all(&self.pool)
            .await?;
        Ok(page.finish(items, Some(total), |item| (item.created_at, item.id)))
    }

    pub async fn admin_api_key(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneApiKey>, RepositoryError> {
        let mut query = QueryBuilder::new(format!(
            "SELECT {ADMIN_API_KEY_COLUMNS} {ADMIN_API_KEY_FROM} AND k.id = "
        ));
        query.push_bind(id);
        let row = query
            .build_query_as::<ControlPlaneApiKey>()
            .fetch_optional(&self.pool)
            .await?;
        Ok(row)
    }

    admin_resource!(
        admin_api_key_policies,
        admin_api_key_policy,
        ControlPlaneApiKeyPolicy,
        "SELECT id,name,allowed_group_ids,allowed_channel_ids,enabled,created_at,updated_at FROM api_key_policies",
        " ORDER BY id",
        " WHERE id=$1"
    );

    admin_resource!(
        admin_proxies,
        admin_proxy,
        ControlPlaneProxy,
        "SELECT id,name,regexp_replace(regexp_replace(proxy_url, '^([^:/?#]+://)[^/?#]*@', E'\\\\1'), '[?#].*$', '') AS proxy_url,no_proxy_hosts,enabled,(username IS NOT NULL OR password IS NOT NULL) AS credential_configured,created_at,updated_at FROM proxies",
        " ORDER BY id",
        " WHERE id=$1"
    );

    pub async fn admin_config_templates(
        &self,
    ) -> Result<Vec<ControlPlaneConfigTemplate>, RepositoryError> {
        Ok(sqlx::query_as(
            "SELECT id,name,description,document->>'api_format' AS api_format,enabled,created_at,updated_at FROM config_templates ORDER BY id",
        )
        .fetch_all(&self.pool)
        .await?)
    }

    pub(crate) async fn proxy_record(
        &self,
        id: Uuid,
    ) -> Result<Option<ProxyRecord>, RepositoryError> {
        sqlx::query_as::<_, ProxyRecord>(
            "SELECT id,name,proxy_url,username,password,no_proxy_hosts,enabled \
             FROM proxies WHERE id=$1",
        )
        .bind(id)
        .fetch_optional(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub async fn control_plane_config_template_detail(
        &self,
        id: Uuid,
    ) -> Result<Option<ControlPlaneConfigTemplateDetail>, RepositoryError> {
        sqlx::query_as::<_, ControlPlaneConfigTemplateDetail>(
            "SELECT id,name,description,document->>'api_format' AS api_format,document,enabled,created_at,updated_at FROM config_templates WHERE id=$1",
        )
        .bind(id)
        .fetch_optional(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub async fn audit_logs(
        &self,
        options: PageOptions,
    ) -> Result<PageResult<ConsoleAuditLog>, RepositoryError> {
        let page = options.window("audit_logs")?;
        let mut query = QueryBuilder::new(format!(
            "SELECT {AUDIT_LOG_COLUMNS} FROM audit_logs WHERE TRUE"
        ));
        push_search(
            &mut query,
            page.pattern(),
            &["action", "object_type", "object_id::text", "correlation_id"],
        );
        page.push_postgres(&mut query, "occurred_at", "id");
        let items = query
            .build_query_as::<ConsoleAuditLog>()
            .fetch_all(&self.pool)
            .await?;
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
        let total = filtered_own_api_keys(
            "count(*)",
            user_id,
            filter.status.as_deref(),
            page.pattern(),
        )
        .build_query_scalar()
        .fetch_one(&self.pool)
        .await?;
        let mut query = filtered_own_api_keys(
            OWN_API_KEY_COLUMNS,
            user_id,
            filter.status.as_deref(),
            page.pattern(),
        );
        page.push_postgres(&mut query, "k.created_at", "k.id");
        let items = query
            .build_query_as::<ConsoleApiKey>()
            .fetch_all(&self.pool)
            .await?;
        Ok(page.finish(items, Some(total), |item| (item.created_at, item.id)))
    }

    pub async fn own_api_key(
        &self,
        user_id: Uuid,
        id: Uuid,
    ) -> Result<Option<ConsoleApiKey>, RepositoryError> {
        sqlx::query_as::<_, ConsoleApiKey>(
            "SELECT id,name,secret_value AS secret,status,expires_at, \
                    permissions,allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests, \
                    quota_limit_amount,quota_used_amount,created_at,updated_at \
             FROM api_keys \
             WHERE id=$1 AND user_id=$2 AND NOT is_system AND deleted_at IS NULL",
        )
        .bind(id)
        .bind(user_id)
        .fetch_optional(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub async fn own_api_key_options(
        &self,
        user_id: Uuid,
    ) -> Result<SelfApiKeyOptions, RepositoryError> {
        let mut transaction = self.pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *transaction)
            .await?;
        let policy = sqlx::query_as::<_, SelfApiKeyPolicy>(
            "SELECT p.id,p.name,p.allowed_group_ids,p.enabled \
             FROM users AS u \
             JOIN user_groups AS g ON g.id=u.user_group_id AND g.deleted_at IS NULL \
             JOIN api_key_policies AS p \
               ON p.id=COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) \
             WHERE u.id=$1 AND u.status='active' AND u.deleted_at IS NULL",
        )
        .bind(user_id)
        .fetch_optional(&mut *transaction)
        .await?;
        let topology = crate::persistence::upstream_topology::pg_load(&mut transaction).await?;
        let (groups, channels) = authorization::options(&topology, policy.as_ref());
        Ok(SelfApiKeyOptions {
            policy_id: policy.as_ref().map(|p| p.id),
            policy_name: policy.as_ref().map(|p| p.name.clone()),
            policy_enabled: policy.as_ref().is_some_and(|p| p.enabled),
            groups,
            channels,
        })
    }

    pub(crate) async fn create_own_api_key(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        user_id: Uuid,
        input: SelfApiKeyCreate,
    ) -> Result<MutationResult, RepositoryError> {
        validate_self_api_key_input(
            &input.name,
            &input.allowed_group_ids,
            &input.allowed_channel_ids,
            input.requests_per_minute,
            input.max_concurrent_requests,
            input.quota_limit_amount,
            false,
        )?;
        let policy = load_optional_self_api_key_policy(transaction, user_id).await?;
        let id = Uuid::new_v4();
        let secret = generate_api_key_secret();
        let permissions = ["proxy", "models.read"];
        let updated_at = sqlx::query_scalar(
            "INSERT INTO api_keys \
             (id,user_id,name,secret_value,status,expires_at,permissions, \
              allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests, \
              quota_limit_amount) \
             VALUES ($1,$2,$3,$4,'active',$5,$6,$7,$8,$9,$10,$11) \
             RETURNING updated_at",
        )
        .bind(id)
        .bind(user_id)
        .bind(&input.name)
        .bind(&secret)
        .bind(input.expires_at)
        .bind(permissions)
        .bind(&input.allowed_group_ids)
        .bind(&input.allowed_channel_ids)
        .bind(input.requests_per_minute)
        .bind(input.max_concurrent_requests)
        .bind(input.quota_limit_amount)
        .fetch_one(&mut **transaction)
        .await?;
        authorization::pg_write(
            transaction,
            id,
            GrantOwner::SelfKey(policy.as_ref()),
            &json!({}),
            &input.allowed_group_ids,
            &input.allowed_channel_ids,
        )
        .await?;
        Ok(MutationResult {
            id,
            object_type: "api_key",
            action: "self_create",
            before_redacted: json!({}),
            after_redacted: key_audit(transaction, id).await?,
            created_secret: Some(secret),
            reason: None,
            updated_at,
            correlation_id: None,
        })
    }

    pub(crate) async fn update_own_api_key(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        user_id: Uuid,
        id: Uuid,
        input: SelfApiKeyUpdate,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<MutationResult, RepositoryError> {
        if !matches!(input.status.as_str(), "active" | "disabled") {
            return Err(RepositoryError::Validation);
        }
        let current = sqlx::query_as::<_, SelfApiKeyCurrent>(
            "SELECT allowed_group_ids,allowed_channel_ids \
             FROM api_keys \
             WHERE id=$1 AND user_id=$2 AND deleted_at IS NULL FOR UPDATE",
        )
        .bind(id)
        .bind(user_id)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::NotFound)?;
        let targets_changed = !same_uuid_set(&current.allowed_group_ids, &input.allowed_group_ids)
            || !same_uuid_set(&current.allowed_channel_ids, &input.allowed_channel_ids);
        validate_self_api_key_input(
            &input.name,
            &input.allowed_group_ids,
            &input.allowed_channel_ids,
            input.requests_per_minute,
            input.max_concurrent_requests,
            input.quota_limit_amount,
            !targets_changed,
        )?;
        let policy = if targets_changed {
            load_optional_self_api_key_policy(transaction, user_id).await?
        } else {
            None
        };
        let before = key_audit_for_user(transaction, id, user_id).await?;
        let updated_at = sqlx::query_scalar(
            "UPDATE api_keys \
             SET name=$3,status=$4,expires_at=$5, \
                 allowed_group_ids=$6,allowed_channel_ids=$7,requests_per_minute=$8, \
                 max_concurrent_requests=$9,quota_limit_amount=$10 \
             WHERE id=$1 AND user_id=$2 AND updated_at=$11 \
               AND status <> 'revoked' AND deleted_at IS NULL \
             RETURNING updated_at",
        )
        .bind(id)
        .bind(user_id)
        .bind(&input.name)
        .bind(&input.status)
        .bind(input.expires_at)
        .bind(&input.allowed_group_ids)
        .bind(&input.allowed_channel_ids)
        .bind(input.requests_per_minute)
        .bind(input.max_concurrent_requests)
        .bind(input.quota_limit_amount)
        .bind(expected_updated_at)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?;
        if targets_changed {
            authorization::pg_write(
                transaction,
                id,
                GrantOwner::SelfKey(policy.as_ref()),
                &before,
                &input.allowed_group_ids,
                &input.allowed_channel_ids,
            )
            .await?;
        }
        Ok(MutationResult {
            id,
            object_type: "api_key",
            action: "self_update",
            before_redacted: before,
            after_redacted: key_audit_for_user(transaction, id, user_id).await?,
            created_secret: None,
            reason: None,
            updated_at,
            correlation_id: None,
        })
    }

    pub(crate) async fn revoke_own_api_key(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        user_id: Uuid,
        id: Uuid,
        reason: String,
    ) -> Result<MutationResult, RepositoryError> {
        if reason.trim().is_empty() {
            return Err(RepositoryError::Validation);
        }
        let before = key_audit_for_user(transaction, id, user_id).await?;
        if !before["deleted_at"].is_null() {
            return Err(RepositoryError::NotFound);
        }
        let updated_at = sqlx::query_scalar(
            "UPDATE api_keys SET status='revoked' \
             WHERE id=$1 AND user_id=$2 AND status <> 'revoked' \
               AND deleted_at IS NULL RETURNING updated_at",
        )
        .bind(id)
        .bind(user_id)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?;
        Ok(MutationResult {
            id,
            object_type: "api_key",
            action: "self_revoke",
            before_redacted: before,
            after_redacted: key_audit_for_user(transaction, id, user_id).await?,
            created_secret: None,
            reason: Some(reason),
            updated_at,
            correlation_id: None,
        })
    }

    pub(crate) async fn delete_own_api_key(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        user_id: Uuid,
        id: Uuid,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<MutationResult, RepositoryError> {
        api_key_soft_delete(
            transaction,
            id,
            Some(user_id),
            user_id,
            expected_updated_at,
            "self_delete",
        )
        .await
    }

    pub(crate) async fn update_users_batch(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        actor: Uuid,
        input: UserBatchUpdateInput,
    ) -> Result<Vec<MutationResult>, RepositoryError> {
        const MAX_BATCH_SIZE: usize = 100;

        if input.items.is_empty()
            || input.items.len() > MAX_BATCH_SIZE
            || input.changes.is_empty()
            || input
                .changes
                .status
                .as_deref()
                .is_some_and(|status| !matches!(status, "active" | "suspended" | "disabled"))
            || input.changes.balance.as_ref().is_some_and(|balance| {
                balance.amount.is_sign_negative()
                    || !matches!(balance.operation.as_str(), "set" | "increase" | "decrease")
            })
        {
            return Err(RepositoryError::Validation);
        }
        let mut ids = HashSet::with_capacity(input.items.len());
        if input.items.iter().any(|item| !ids.insert(item.id)) {
            return Err(RepositoryError::Validation);
        }
        if let Some(group_id) = input.changes.user_group_id {
            ensure_user_group_exists(transaction, group_id).await?;
        }
        if let Some(Some(policy_id)) = input.changes.default_api_key_policy_id {
            ensure_enabled_policy(transaction, policy_id).await?;
        }

        let balance_operation = input
            .changes
            .balance
            .as_ref()
            .map(|balance| balance.operation.as_str());
        let balance_amount = input.changes.balance.as_ref().map(|balance| balance.amount);
        let policy_present = input.changes.default_api_key_policy_id.is_some();
        let policy_id = input.changes.default_api_key_policy_id.flatten();
        let mut results = Vec::with_capacity(input.items.len());

        for item in input.items {
            let before = user_audit(transaction, item.id).await?;
            if !before["deleted_at"].is_null() {
                return Err(RepositoryError::NotFound);
            }
            let current_updated_at: DateTime<Utc> =
                serde_json::from_value(before["updated_at"].clone())
                    .map_err(|_| RepositoryError::Validation)?;
            if current_updated_at != item.updated_at {
                return Err(RepositoryError::Conflict);
            }
            let status_changed = input
                .changes
                .status
                .as_deref()
                .is_some_and(|status| before["status"].as_str() != Some(status));
            if let Some(next_status) = input.changes.status.as_deref() {
                validate_user_status_transition(
                    before["status"]
                        .as_str()
                        .ok_or(RepositoryError::Validation)?,
                    next_status,
                    before["can_reissue_invitation"].as_bool() == Some(true),
                )?;
                if item.id == actor && next_status != "active" {
                    return Err(RepositoryError::CannotDisableSelf);
                }
            }

            let updated_at = sqlx::query_scalar(
                "UPDATE users SET \
                 status=COALESCE($2,status), \
                 balance_amount=CASE $3::text \
                   WHEN 'set' THEN $4 \
                   WHEN 'increase' THEN balance_amount+$4 \
                   WHEN 'decrease' THEN balance_amount-$4 \
                   ELSE balance_amount \
                 END, \
                 user_group_id=COALESCE($5,user_group_id), \
                 default_api_key_policy_id=CASE \
                   WHEN $6 THEN $7::uuid ELSE default_api_key_policy_id \
                 END, \
                 auth_version=auth_version+CASE WHEN $8 THEN 1 ELSE 0 END \
                 WHERE id=$1 AND updated_at=$9 AND deleted_at IS NULL AND NOT is_system \
                 RETURNING updated_at",
            )
            .bind(item.id)
            .bind(&input.changes.status)
            .bind(balance_operation)
            .bind(balance_amount)
            .bind(input.changes.user_group_id)
            .bind(policy_present)
            .bind(policy_id)
            .bind(status_changed)
            .bind(item.updated_at)
            .fetch_optional(&mut **transaction)
            .await?
            .ok_or(RepositoryError::Conflict)?;

            if status_changed {
                sqlx::query(
                    "UPDATE user_sessions SET revoked_at=now() \
                     WHERE user_id=$1 AND revoked_at IS NULL",
                )
                .bind(item.id)
                .execute(&mut **transaction)
                .await?;
            }
            results.push(MutationResult {
                id: item.id,
                object_type: "user",
                action: "batch_update",
                before_redacted: before,
                after_redacted: user_audit(transaction, item.id).await?,
                created_secret: None,
                reason: None,
                updated_at,
                correlation_id: None,
            });
        }
        Ok(results)
    }

    pub(crate) async fn update_channels_batch(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        input: ChannelBatchUpdateInput,
    ) -> Result<Vec<MutationResult>, RepositoryError> {
        input.validate()?;

        let mut results = Vec::with_capacity(input.items.len());
        for item in input.items {
            let before = capability_audit(transaction, item.id).await?;
            if !before["deleted_at"].is_null() {
                return Err(RepositoryError::NotFound);
            }
            let current_updated_at: DateTime<Utc> =
                serde_json::from_value(before["updated_at"].clone())
                    .map_err(|_| RepositoryError::Validation)?;
            if current_updated_at != item.updated_at {
                return Err(RepositoryError::Conflict);
            }
            let model = input.changes.model_to_append(&before);
            if model.is_none() && !input.changes.has_scalar_changes() {
                continue;
            }
            let updated_at = sqlx::query_scalar(
                "UPDATE channel_capabilities SET \
                 enabled=COALESCE($2,enabled), \
                 auto_disable_allowed=COALESCE($3,auto_disable_allowed), \
                 available_models=CASE WHEN $6::text IS NULL THEN available_models ELSE array_append(available_models,$6) END, \
                 billing_multiplier=COALESCE($4,billing_multiplier),revision=gen_random_uuid() \
                 WHERE id=$1 AND updated_at=$5 AND deleted_at IS NULL \
                 RETURNING updated_at",
            )
            .bind(item.id)
            .bind(input.changes.enabled)
            .bind(input.changes.auto_disable_allowed)
            .bind(input.changes.billing_multiplier)
            .bind(item.updated_at)
            .bind(model)
            .fetch_optional(&mut **transaction)
            .await?
            .ok_or(RepositoryError::Conflict)?;
            results.push(MutationResult {
                id: item.id,
                object_type: "channel_capability",
                action: "batch_update",
                before_redacted: before,
                after_redacted: capability_audit(transaction, item.id).await?,
                created_secret: None,
                reason: None,
                updated_at,
                correlation_id: None,
            });
        }
        Ok(results)
    }

    pub(crate) async fn apply_control_plane_mutation(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        mutation: ControlPlaneMutation,
    ) -> Result<MutationResult, RepositoryError> {
        match mutation {
            ControlPlaneMutation::RegisterPluginArtifact(input) => {
                crate::persistence::plugins::postgres::register(transaction, input).await
            }
            ControlPlaneMutation::SavePlugin {
                plugin_id,
                input,
                expected_revision,
            } => {
                crate::persistence::plugins::postgres::save(
                    transaction,
                    &plugin_id,
                    input,
                    expected_revision,
                )
                .await
            }
            ControlPlaneMutation::DeletePluginArtifact {
                plugin_id,
                digest,
                expected_revision,
            } => {
                crate::persistence::plugins::postgres::delete_artifact(
                    transaction,
                    &plugin_id,
                    &digest,
                    expected_revision,
                )
                .await
            }
            ControlPlaneMutation::CreateUpstreamAccess(input) => {
                crate::persistence::upstream_topology::accesses::pg_save(
                    transaction,
                    Uuid::new_v4(),
                    &input,
                    None,
                )
                .await
            }
            ControlPlaneMutation::UpdateUpstreamAccess {
                id,
                input,
                expected_updated_at,
            } => {
                crate::persistence::upstream_topology::accesses::pg_save(
                    transaction,
                    id,
                    &input,
                    Some(expected_updated_at),
                )
                .await
            }
            ControlPlaneMutation::SaveOperationRule {
                id,
                input,
                expected_updated_at,
            } => {
                crate::persistence::upstream_topology::rules::pg_save(
                    transaction,
                    id,
                    &input,
                    expected_updated_at,
                )
                .await
            }
            ControlPlaneMutation::SaveRoutingGroup {
                id,
                input,
                expected,
            } => {
                crate::persistence::upstream_topology::groups::pg_save(
                    transaction,
                    id,
                    &input,
                    expected,
                )
                .await
            }
            ControlPlaneMutation::SaveLogicalChannel {
                id,
                input,
                expected,
            } => {
                crate::persistence::upstream_topology::channels::pg_save(
                    transaction,
                    id,
                    &input,
                    expected,
                )
                .await
            }
            ControlPlaneMutation::SaveChannelCapability {
                id,
                input,
                expected,
            } => {
                crate::persistence::upstream_topology::capabilities::pg_save(
                    transaction,
                    id,
                    &input,
                    expected,
                )
                .await
            }
            ControlPlaneMutation::DeleteRoutingGroup { id, expected } => {
                crate::persistence::upstream_topology::groups::pg_delete(transaction, id, expected)
                    .await
            }
            ControlPlaneMutation::DeleteLogicalChannel { id, expected } => {
                crate::persistence::upstream_topology::channels::pg_delete(
                    transaction,
                    id,
                    expected,
                )
                .await
            }
            ControlPlaneMutation::DeleteChannelCapability { id, expected } => {
                crate::persistence::upstream_topology::capabilities::pg_delete(
                    transaction,
                    id,
                    expected,
                )
                .await
            }
            ControlPlaneMutation::CreateUser(input) => {
                user_create(transaction, Uuid::new_v4(), input).await
            }
            ControlPlaneMutation::UpdateUser {
                id,
                input,
                expected_updated_at,
            } => user_update(transaction, id, input, expected_updated_at).await,
            ControlPlaneMutation::DeleteUser {
                id,
                deleted_by,
                expected_updated_at,
            } => user_soft_delete(transaction, id, deleted_by, expected_updated_at).await,
            ControlPlaneMutation::CreateUserGroup(input) => {
                user_group_insert(transaction, Uuid::new_v4(), input, true, None).await
            }
            ControlPlaneMutation::UpdateUserGroup {
                id,
                input,
                expected_updated_at,
            } => user_group_insert(transaction, id, input, false, Some(expected_updated_at)).await,
            ControlPlaneMutation::DeleteUserGroup {
                id,
                deleted_by,
                expected_updated_at,
            } => user_group_soft_delete(transaction, id, deleted_by, expected_updated_at).await,
            ControlPlaneMutation::CreateModel(input) => {
                model_insert(transaction, Uuid::new_v4(), input, true, None).await
            }
            ControlPlaneMutation::UpdateModel {
                id,
                input,
                expected_updated_at,
            } => model_insert(transaction, id, input, false, Some(expected_updated_at)).await,
            ControlPlaneMutation::DeleteModel {
                id,
                deleted_by,
                expected_updated_at,
            } => model_soft_delete(transaction, id, deleted_by, expected_updated_at).await,
            ControlPlaneMutation::CreateApiKey(input) => {
                ensure_api_key_owner_exists(transaction, input.user_id).await?;
                validate_admin_api_key_input(
                    &input.name,
                    &input.permissions,
                    &input.allowed_group_ids,
                    &input.allowed_channel_ids,
                    input.requests_per_minute,
                    input.max_concurrent_requests,
                    input.quota_limit_amount,
                )?;
                let id = Uuid::new_v4();
                let secret = generate_api_key_secret();
                let updated_at = sqlx::query_scalar("INSERT INTO api_keys (id, user_id, name, secret_value, status, expires_at, permissions, allowed_group_ids, allowed_channel_ids, requests_per_minute, max_concurrent_requests, quota_limit_amount) VALUES ($1,$2,$3,$4,'active',$5,$6,$7,$8,$9,$10,$11) RETURNING updated_at")
                    .bind(id).bind(input.user_id).bind(&input.name).bind(&secret).bind(input.expires_at).bind(&input.permissions).bind(&input.allowed_group_ids).bind(&input.allowed_channel_ids).bind(input.requests_per_minute).bind(input.max_concurrent_requests).bind(input.quota_limit_amount).fetch_one(&mut **transaction).await?;
                authorization::pg_write(
                    transaction,
                    id,
                    GrantOwner::AdminKey,
                    &json!({}),
                    &input.allowed_group_ids,
                    &input.allowed_channel_ids,
                )
                .await?;
                Ok(MutationResult {
                    id,
                    object_type: "api_key",
                    action: "create",
                    before_redacted: json!({}),
                    after_redacted: key_audit(transaction, id).await?,
                    created_secret: Some(secret),
                    reason: None,
                    updated_at,
                    correlation_id: None,
                })
            }
            ControlPlaneMutation::CreateApiKeyPolicy(input) => {
                api_key_policy_insert(transaction, Uuid::new_v4(), input, true, None).await
            }
            ControlPlaneMutation::UpdateApiKeyPolicy {
                id,
                input,
                expected_updated_at,
            } => {
                api_key_policy_insert(transaction, id, input, false, Some(expected_updated_at))
                    .await
            }
            ControlPlaneMutation::UpdateApiKey {
                id,
                input,
                expected_updated_at,
            } => {
                validate_admin_api_key_input(
                    &input.name,
                    &input.permissions,
                    &input.allowed_group_ids,
                    &input.allowed_channel_ids,
                    input.requests_per_minute,
                    input.max_concurrent_requests,
                    input.quota_limit_amount,
                )?;
                let before = key_audit(transaction, id).await?;
                if !before["deleted_at"].is_null() {
                    return Err(RepositoryError::NotFound);
                }
                let updated_at = sqlx::query_scalar("UPDATE api_keys SET name=$2,status=$3,expires_at=$4,permissions=$5,allowed_group_ids=$6,allowed_channel_ids=$7,requests_per_minute=$8,max_concurrent_requests=$9,quota_limit_amount=$10 WHERE id=$1 AND updated_at=$11 AND deleted_at IS NULL AND NOT (status='revoked' AND $3 <> 'revoked') RETURNING updated_at")
                    .bind(id).bind(&input.name).bind(&input.status).bind(input.expires_at).bind(&input.permissions).bind(&input.allowed_group_ids).bind(&input.allowed_channel_ids).bind(input.requests_per_minute).bind(input.max_concurrent_requests).bind(input.quota_limit_amount).bind(expected_updated_at).fetch_optional(&mut **transaction).await?.ok_or(RepositoryError::Conflict)?;
                authorization::pg_write(
                    transaction,
                    id,
                    GrantOwner::AdminKey,
                    &before,
                    &input.allowed_group_ids,
                    &input.allowed_channel_ids,
                )
                .await?;
                Ok(MutationResult {
                    id,
                    object_type: "api_key",
                    action: "update",
                    before_redacted: before,
                    after_redacted: key_audit(transaction, id).await?,
                    created_secret: None,
                    reason: None,
                    updated_at,
                    correlation_id: None,
                })
            }
            ControlPlaneMutation::DeleteApiKey {
                id,
                deleted_by,
                expected_updated_at,
            } => {
                api_key_soft_delete(
                    transaction,
                    id,
                    None,
                    deleted_by,
                    expected_updated_at,
                    "delete",
                )
                .await
            }
            ControlPlaneMutation::RevokeApiKey { id, reason } => {
                if reason.trim().is_empty() {
                    return Err(RepositoryError::Validation);
                }
                let before = key_audit(transaction, id).await?;
                if !before["deleted_at"].is_null() {
                    return Err(RepositoryError::NotFound);
                }
                let updated_at = sqlx::query_scalar(
                    "UPDATE api_keys SET status='revoked' \
                     WHERE id=$1 AND status <> 'revoked' AND deleted_at IS NULL \
                     RETURNING updated_at",
                )
                .bind(id)
                .fetch_optional(&mut **transaction)
                .await?
                .ok_or(RepositoryError::Conflict)?;
                Ok(MutationResult {
                    id,
                    object_type: "api_key",
                    action: "revoke",
                    before_redacted: before,
                    after_redacted: key_audit(transaction, id).await?,
                    created_secret: None,
                    reason: Some(reason),
                    updated_at,
                    correlation_id: None,
                })
            }
            ControlPlaneMutation::RecoverChannel {
                id,
                expected_updated_at,
            } => channel_recover(transaction, id, expected_updated_at).await,
            ControlPlaneMutation::CreateRule(input) => {
                model_routing_profile_insert(transaction, Uuid::new_v4(), input).await
            }
            ControlPlaneMutation::CreateUpstreamCredential(input) => {
                crate::persistence::upstream_credentials::pg_save(
                    transaction,
                    Uuid::new_v4(),
                    input,
                    None,
                )
                .await
            }
            ControlPlaneMutation::UpdateUpstreamCredential {
                id,
                input,
                expected_updated_at,
            } => {
                crate::persistence::upstream_credentials::pg_save(
                    transaction,
                    id,
                    input,
                    Some(expected_updated_at),
                )
                .await
            }
            ControlPlaneMutation::DeleteUpstreamCredential {
                id,
                expected_updated_at,
            } => {
                crate::persistence::upstream_credentials::pg_delete(
                    transaction,
                    id,
                    expected_updated_at,
                )
                .await
            }
            ControlPlaneMutation::CreateProxy(input) => {
                proxy_insert(transaction, Uuid::new_v4(), input).await
            }
            ControlPlaneMutation::UpdateProxy {
                id,
                input,
                expected_updated_at,
            } => proxy_update(transaction, id, input, expected_updated_at).await,
            ControlPlaneMutation::DeleteProxy {
                id,
                expected_updated_at,
            } => proxy_delete(transaction, id, expected_updated_at).await,
            ControlPlaneMutation::CreateConfigTemplate(input) => {
                config_template_insert(transaction, Uuid::new_v4(), input, true, None).await
            }
            ControlPlaneMutation::UpdateConfigTemplate {
                id,
                input,
                expected_updated_at,
            } => {
                config_template_insert(transaction, id, input, false, Some(expected_updated_at))
                    .await
            }
            ControlPlaneMutation::UpdateSystemSettings {
                input,
                expected_updated_at,
            } => system_settings_update(transaction, input, expected_updated_at).await,
        }
    }

    pub async fn model_source_versions(&self) -> Result<ModelSourceVersions, RepositoryError> {
        let rows = sqlx::query_as::<_, (String, Uuid, DateTime<Utc>)>(
            "SELECT source_model_id,id,updated_at FROM models WHERE deleted_at IS NULL",
        )
        .fetch_all(&self.pool)
        .await?;
        Ok(rows
            .into_iter()
            .map(|(source, id, updated_at)| (source, (id, updated_at)))
            .collect())
    }

    /// Applies explicitly selected catalog entries. Existing source-model IDs
    /// receive a price refresh; absent IDs are imported as new local models.
    pub(crate) async fn apply_catalog_models(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        inputs: Vec<SyncedModelInput>,
    ) -> Result<Vec<MutationResult>, RepositoryError> {
        let synced_at = Utc::now();
        let mut results = Vec::with_capacity(inputs.len());
        for input in inputs {
            let local = sqlx::query_as::<_, (Uuid, DateTime<Utc>)>(
                "SELECT id,updated_at FROM models \
                 WHERE source_model_id=$1 AND deleted_at IS NULL FOR UPDATE",
            )
            .bind(&input.model.model_id)
            .fetch_optional(&mut **transaction)
            .await?;
            let model = input.into_reviewed_model(local)?;
            results.push(match local {
                Some((id, _)) => sync_model_price(transaction, id, model, synced_at).await?,
                None => import_model(transaction, model, synced_at).await?,
            });
        }
        Ok(results)
    }

    pub(crate) async fn insert_audit(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        actor: Uuid,
        mutation: &MutationResult,
        correlation_id: Uuid,
    ) -> Result<(), RepositoryError> {
        sqlx::query("INSERT INTO audit_logs (id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id,reason) VALUES ($1,$2,'user','admin',$3,$4,$5,$6,$7,$8,$9)")
            .bind(Uuid::new_v4()).bind(actor).bind(mutation.action).bind(mutation.object_type).bind(mutation.id).bind(&mutation.before_redacted).bind(&mutation.after_redacted).bind(correlation_id.to_string()).bind(&mutation.reason).execute(&mut **transaction).await?;
        Ok(())
    }
    pub(crate) async fn insert_self_audit(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        actor: Uuid,
        mutation: &MutationResult,
        correlation_id: Uuid,
    ) -> Result<(), RepositoryError> {
        sqlx::query("INSERT INTO audit_logs (id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id,reason) VALUES ($1,$2,'user','user',$3,$4,$5,$6,$7,$8,$9)")
            .bind(Uuid::new_v4()).bind(actor).bind(mutation.action).bind(mutation.object_type).bind(mutation.id).bind(&mutation.before_redacted).bind(&mutation.after_redacted).bind(correlation_id.to_string()).bind(&mutation.reason).execute(&mut **transaction).await?;
        Ok(())
    }
    pub(crate) async fn insert_system_audit(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        mutation: &MutationResult,
        correlation_id: Uuid,
    ) -> Result<(), RepositoryError> {
        sqlx::query(
            "INSERT INTO audit_logs
             (id,actor_type,action,object_type,object_id,before_redacted,after_redacted,correlation_id,reason)
             VALUES ($1,'system',$2,$3,$4,$5,$6,$7,$8)",
        )
        .bind(Uuid::new_v4())
        .bind(mutation.action)
        .bind(mutation.object_type)
        .bind(mutation.id)
        .bind(&mutation.before_redacted)
        .bind(&mutation.after_redacted)
        .bind(correlation_id.to_string())
        .bind(&mutation.reason)
        .execute(&mut **transaction)
        .await?;
        Ok(())
    }
    pub(crate) async fn insert_manual_reload_audit(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        actor: Uuid,
        correlation_id: Uuid,
    ) -> Result<(), RepositoryError> {
        sqlx::query("INSERT INTO audit_logs (id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id) VALUES ($1,$2,'user','admin','reload','runtime_config',$3,'{}','{}',$4)")
            .bind(Uuid::new_v4()).bind(actor).bind(Uuid::nil()).bind(correlation_id.to_string()).execute(&mut **transaction).await?;
        Ok(())
    }
}
