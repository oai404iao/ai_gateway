use super::*;

#[derive(FromRow)]
pub(super) struct KeyAuditRow {
    pub(super) id: SqliteUuid,
    pub(super) user_id: SqliteUuid,
    pub(super) name: String,
    pub(super) status: String,
    pub(super) expires_at: Option<SqliteTimestamp>,
    pub(super) permissions: String,
    pub(super) allowed_group_ids: String,
    pub(super) allowed_channel_ids: String,
    pub(super) requests_per_minute: Option<i32>,
    pub(super) max_concurrent_requests: Option<i32>,
    pub(super) quota_limit_amount: Option<SqliteAmount>,
    pub(super) quota_used_amount: SqliteAmount,
    pub(super) deleted_at: Option<SqliteTimestamp>,
    pub(super) deleted_by: Option<SqliteUuid>,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

impl KeyAuditRow {
    pub(super) fn into_value(self) -> Result<Value, RepositoryError> {
        Ok(json!({
            "id": self.id.0,
            "user_id": self.user_id.0,
            "name": self.name,
            "status": self.status,
            "expires_at": self.expires_at.map(|value| value.0),
            "permissions": string_list(&self.permissions)?,
            "allowed_group_ids": uuid_list(&self.allowed_group_ids)?,
            "allowed_channel_ids": uuid_list(&self.allowed_channel_ids)?,
            "requests_per_minute": self.requests_per_minute,
            "max_concurrent_requests": self.max_concurrent_requests,
            "quota_limit_amount": json_option_decimal(self.quota_limit_amount.map(|value| value.0)),
            "quota_used_amount": json_decimal(self.quota_used_amount.0),
            "deleted_at": self.deleted_at.map(|value| value.0),
            "deleted_by": self.deleted_by.map(|value| value.0),
            "created_at": self.created_at.0,
            "updated_at": self.updated_at.0,
        }))
    }
}

pub(super) const KEY_AUDIT_COLUMNS: &str = "id,user_id,name,status,expires_at,permissions, \
     allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests, \
     quota_limit_amount,quota_used_amount,deleted_at,deleted_by,created_at,updated_at";

pub(super) async fn key_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, KeyAuditRow>(sqlx::AssertSqlSafe(format!(
        "SELECT {KEY_AUDIT_COLUMNS} FROM api_keys WHERE id=? AND is_system=0"
    )))
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    row.into_value()
}

pub(super) async fn key_audit_for_user(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
    user_id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, KeyAuditRow>(sqlx::AssertSqlSafe(format!(
        "SELECT {KEY_AUDIT_COLUMNS} FROM api_keys WHERE id=? AND user_id=? AND is_system=0"
    )))
    .bind(SqliteUuid(id))
    .bind(SqliteUuid(user_id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    row.into_value()
}

#[derive(FromRow)]
pub(super) struct UserAuditRow {
    pub(super) id: SqliteUuid,
    pub(super) email: Option<String>,
    pub(super) display_name: String,
    pub(super) role: String,
    pub(super) status: String,
    pub(super) password_hash: Option<String>,
    pub(super) password_change_required: bool,
    pub(super) temporary_password_expires_at: Option<SqliteTimestamp>,
    pub(super) user_group_id: SqliteUuid,
    pub(super) user_group_system_role: Option<String>,
    pub(super) default_api_key_policy_id: Option<SqliteUuid>,
    pub(super) effective_api_key_policy_id: Option<SqliteUuid>,
    pub(super) websocket_enabled: bool,
    pub(super) balance_amount: SqliteAmount,
    pub(super) deleted_at: Option<SqliteTimestamp>,
    pub(super) deleted_by: Option<SqliteUuid>,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

pub(super) async fn user_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, UserAuditRow>(
        "SELECT u.id,u.email,u.display_name,u.role,u.status,u.password_hash, \
                u.password_change_required,u.temporary_password_expires_at,u.user_group_id, \
                g.system_role AS user_group_system_role,u.default_api_key_policy_id, \
                COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) \
                    AS effective_api_key_policy_id, \
                u.websocket_enabled,u.balance_amount,u.deleted_at,u.deleted_by, \
                u.created_at,u.updated_at \
         FROM users AS u \
         JOIN user_groups AS g ON g.id=u.user_group_id \
         WHERE u.id=? AND u.is_system=0",
    )
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(json!({
        "id": row.id.0,
        "email": row.email,
        "display_name": row.display_name,
        "role": row.role,
        "status": row.status,
        "can_reissue_invitation": row.password_hash.is_none()
            && row.email.is_some()
            && matches!(row.status.as_str(), "invited" | "suspended" | "disabled"),
        "password_change_required": row.password_change_required,
        "temporary_password_expires_at": row.temporary_password_expires_at.map(|value| value.0),
        "user_group_id": row.user_group_id.0,
        "user_group_system_role": row.user_group_system_role,
        "default_api_key_policy_id": row.default_api_key_policy_id.map(|value| value.0),
        "effective_api_key_policy_id": row.effective_api_key_policy_id.map(|value| value.0),
        "websocket_enabled": row.websocket_enabled,
        "balance_amount": json_decimal(row.balance_amount.0),
        "deleted_at": row.deleted_at.map(|value| value.0),
        "deleted_by": row.deleted_by.map(|value| value.0),
        "created_at": row.created_at.0,
        "updated_at": row.updated_at.0,
    }))
}

pub(super) async fn user_group_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, UserGroupAuditRow>(
        "SELECT g.id,g.name,g.description,g.default_api_key_policy_id, \
                COALESCE((SELECT json_group_array(visibility.channel_group_id) \
                          FROM user_group_codex_quota_visibility AS visibility \
                          WHERE visibility.user_group_id=g.id \
                          ORDER BY visibility.channel_group_id),'[]') \
                    AS visible_codex_quota_group_ids, \
                g.filter_fast_mode,g.system_role, \
                count(CASE WHEN u.deleted_at IS NULL AND u.is_system=0 THEN u.id END) AS member_count, \
                g.deleted_at,g.deleted_by,g.created_at,g.updated_at \
         FROM user_groups AS g \
         LEFT JOIN users AS u ON u.user_group_id=g.id \
         WHERE g.id=? GROUP BY g.id",
    )
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(json!({
        "id": row.id.0,
        "name": row.name,
        "description": row.description,
        "default_api_key_policy_id": row.default_api_key_policy_id.map(|value| value.0),
        "visible_codex_quota_group_ids": uuid_list(&row.visible_codex_quota_group_ids)?,
        "filter_fast_mode": row.filter_fast_mode,
        "system_role": row.system_role,
        "member_count": row.member_count,
        "deleted_at": row.deleted_at.map(|value| value.0),
        "deleted_by": row.deleted_by.map(|value| value.0),
        "created_at": row.created_at.0,
        "updated_at": row.updated_at.0,
    }))
}

#[derive(FromRow)]
pub(super) struct UserGroupAuditRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) description: Option<String>,
    pub(super) default_api_key_policy_id: Option<SqliteUuid>,
    pub(super) visible_codex_quota_group_ids: String,
    pub(super) filter_fast_mode: bool,
    pub(super) system_role: Option<String>,
    pub(super) member_count: i64,
    pub(super) deleted_at: Option<SqliteTimestamp>,
    pub(super) deleted_by: Option<SqliteUuid>,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

pub(super) async fn model_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, ModelAuditRow>(
        "SELECT id,source_model_id,display_name,provider_name,enabled,price_unit_tokens, \
                input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price, \
                price_effective_at,advanced_billing,last_synced_at,deleted_at,deleted_by, \
                created_at,updated_at \
         FROM models WHERE id=?",
    )
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(json!({
        "id": row.id.0,
        "source_model_id": row.source_model_id,
        "display_name": row.display_name,
        "provider_name": row.provider_name,
        "enabled": row.enabled,
        "price_unit_tokens": row.price_unit_tokens,
        "input_unit_price": json_decimal(row.input_unit_price.0),
        "cached_input_unit_price": json_decimal(row.cached_input_unit_price.0),
        "cache_write_unit_price": json_decimal(row.cache_write_unit_price.0),
        "output_unit_price": json_decimal(row.output_unit_price.0),
        "price_effective_at": row.price_effective_at.0,
        "advanced_billing": json_column(&row.advanced_billing)?,
        "last_synced_at": row.last_synced_at.map(|value| value.0),
        "deleted_at": row.deleted_at.map(|value| value.0),
        "deleted_by": row.deleted_by.map(|value| value.0),
        "created_at": row.created_at.0,
        "updated_at": row.updated_at.0,
    }))
}

#[derive(FromRow)]
pub(super) struct ModelAuditRow {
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
    pub(super) deleted_at: Option<SqliteTimestamp>,
    pub(super) deleted_by: Option<SqliteUuid>,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

pub(super) async fn model_routing_profile_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, RoutingProfileAuditRow>(
        "SELECT profile.id,profile.model_id,model.source_model_id AS client_model, \
                profile.created_at,profile.updated_at \
         FROM model_routing_profiles AS profile \
         JOIN models AS model ON model.id=profile.model_id \
         WHERE profile.id=?",
    )
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(json!({
        "id": row.id.0,
        "model_id": row.model_id.0,
        "client_model": row.client_model,
        "created_at": row.created_at.0,
        "updated_at": row.updated_at.0,
    }))
}

#[derive(FromRow)]
pub(super) struct RoutingProfileAuditRow {
    pub(super) id: SqliteUuid,
    pub(super) model_id: SqliteUuid,
    pub(super) client_model: String,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

pub(super) async fn proxy_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, ProxyAuditRow>(
        "SELECT id,name,proxy_url,no_proxy_hosts,enabled, \
                (username IS NOT NULL OR password IS NOT NULL) AS credential_configured, \
                created_at,updated_at \
         FROM proxies WHERE id=?",
    )
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(json!({
        "id": row.id.0,
        "name": row.name,
        "proxy_url": audit_proxy_url(&row.proxy_url),
        "no_proxy_hosts": string_list(&row.no_proxy_hosts)?,
        "enabled": row.enabled,
        "credential_configured": row.credential_configured,
        "created_at": row.created_at.0,
        "updated_at": row.updated_at.0,
    }))
}

#[derive(FromRow)]
pub(super) struct ProxyAuditRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) proxy_url: String,
    pub(super) no_proxy_hosts: String,
    pub(super) enabled: bool,
    pub(super) credential_configured: bool,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

pub(super) async fn config_template_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, ConfigTemplateAuditRow>(
        "SELECT id,name,description,enabled,created_at,updated_at \
         FROM config_templates WHERE id=?",
    )
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(json!({
        "id": row.id.0,
        "name": row.name,
        "description": row.description,
        "enabled": row.enabled,
        "created_at": row.created_at.0,
        "updated_at": row.updated_at.0,
    }))
}

#[derive(FromRow)]
pub(super) struct ConfigTemplateAuditRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) description: Option<String>,
    pub(super) enabled: bool,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

pub(super) async fn api_key_policy_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, ApiKeyPolicyAuditRow>(
        "SELECT id,name,allowed_group_ids,allowed_channel_ids,enabled,created_at,updated_at \
         FROM api_key_policies WHERE id=?",
    )
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(json!({
        "id": row.id.0,
        "name": row.name,
        "allowed_group_ids": uuid_list(&row.allowed_group_ids)?,
        "allowed_channel_ids": uuid_list(&row.allowed_channel_ids)?,
        "enabled": row.enabled,
        "created_at": row.created_at.0,
        "updated_at": row.updated_at.0,
    }))
}

#[derive(FromRow)]
pub(super) struct ApiKeyPolicyAuditRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) allowed_group_ids: String,
    pub(super) allowed_channel_ids: String,
    pub(super) enabled: bool,
    pub(super) created_at: SqliteTimestamp,
    pub(super) updated_at: SqliteTimestamp,
}

// ---------------------------------------------------------------------------
// Self-service API-key writes
// ---------------------------------------------------------------------------

pub(super) async fn load_optional_self_api_key_policy(
    transaction: &mut Transaction<'static, Sqlite>,
    user_id: Uuid,
) -> Result<Option<SelfApiKeyPolicy>, RepositoryError> {
    let exists = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM users \
         WHERE id=? AND status='active' AND deleted_at IS NULL AND is_system=0)",
    )
    .bind(SqliteUuid(user_id))
    .fetch_one(&mut **transaction)
    .await?;
    if !exists {
        return Err(RepositoryError::DefaultApiKeyPolicyRequired);
    }
    let row = sqlx::query_as::<_, SelfApiKeyPolicyRow>(
        "SELECT p.id,p.name,p.allowed_group_ids,p.enabled \
         FROM users AS u \
         JOIN user_groups AS g ON g.id=u.user_group_id AND g.deleted_at IS NULL \
         JOIN api_key_policies AS p \
           ON p.id=COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) \
         WHERE u.id=? AND u.status='active' AND u.deleted_at IS NULL",
    )
    .bind(SqliteUuid(user_id))
    .fetch_optional(&mut **transaction)
    .await?;
    row.map(SelfApiKeyPolicyRow::into_policy).transpose()
}

pub(super) async fn create_own_api_key(
    transaction: &mut Transaction<'static, Sqlite>,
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
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "INSERT INTO api_keys \
         (id,user_id,name,secret_value,status,expires_at,permissions, \
          allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests, \
          quota_limit_amount) \
         VALUES (?,?,?,?,'active',?,?,?,?,?,?,?) RETURNING updated_at",
    )
    .bind(SqliteUuid(id))
    .bind(SqliteUuid(user_id))
    .bind(&input.name)
    .bind(&secret)
    .bind(input.expires_at.map(SqliteTimestamp))
    .bind(json_text(&["proxy", "models.read"])?)
    .bind(value_to_text(&json!(input.allowed_group_ids))?)
    .bind(value_to_text(&json!(input.allowed_channel_ids))?)
    .bind(input.requests_per_minute)
    .bind(input.max_concurrent_requests)
    .bind(input.quota_limit_amount.map(amount_24_8).transpose()?)
    .fetch_one(&mut **transaction)
    .await?;
    authorization::sqlite_write(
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn update_own_api_key(
    transaction: &mut Transaction<'static, Sqlite>,
    user_id: Uuid,
    id: Uuid,
    input: SelfApiKeyUpdate,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    if !matches!(input.status.as_str(), "active" | "disabled") {
        return Err(RepositoryError::Validation);
    }
    let current = sqlx::query_as::<_, SelfApiKeyCurrentRow>(
        "SELECT allowed_group_ids,allowed_channel_ids FROM api_keys \
         WHERE id=? AND user_id=? AND deleted_at IS NULL",
    )
    .bind(SqliteUuid(id))
    .bind(SqliteUuid(user_id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    let current = current.into_current()?;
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
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE api_keys SET \
             name=?,status=?,expires_at=?, \
             allowed_group_ids=?,allowed_channel_ids=?,requests_per_minute=?, \
             max_concurrent_requests=?,quota_limit_amount=?,updated_at=ag_now() \
         WHERE id=? AND user_id=? AND updated_at=? \
           AND status <> 'revoked' AND deleted_at IS NULL \
         RETURNING updated_at",
    )
    .bind(&input.name)
    .bind(&input.status)
    .bind(input.expires_at.map(SqliteTimestamp))
    .bind(value_to_text(&json!(input.allowed_group_ids))?)
    .bind(value_to_text(&json!(input.allowed_channel_ids))?)
    .bind(input.requests_per_minute)
    .bind(input.max_concurrent_requests)
    .bind(input.quota_limit_amount.map(amount_24_8).transpose()?)
    .bind(SqliteUuid(id))
    .bind(SqliteUuid(user_id))
    .bind(SqliteTimestamp(expected_updated_at))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    if targets_changed {
        authorization::sqlite_write(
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}
