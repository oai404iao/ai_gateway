use super::*;

#[derive(FromRow)]
pub(crate) struct SelfApiKeyPolicy {
    pub(crate) id: Uuid,
    pub(crate) name: String,
    pub(crate) allowed_group_ids: Vec<Uuid>,
    pub(crate) enabled: bool,
}

#[derive(FromRow)]
pub(crate) struct SelfApiKeyCurrent {
    pub(crate) allowed_group_ids: Vec<Uuid>,
    pub(crate) allowed_channel_ids: Vec<Uuid>,
}

pub(super) async fn load_optional_self_api_key_policy(
    transaction: &mut Transaction<'_, Postgres>,
    user_id: Uuid,
) -> Result<Option<SelfApiKeyPolicy>, RepositoryError> {
    sqlx::query_scalar::<_, Uuid>(
        "SELECT id FROM users \
         WHERE id=$1 AND status='active' AND deleted_at IS NULL AND NOT is_system \
         FOR UPDATE",
    )
    .bind(user_id)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::DefaultApiKeyPolicyRequired)?;
    let policy = sqlx::query_as::<_, SelfApiKeyPolicy>(
        "SELECT p.id,p.name,p.allowed_group_ids,p.enabled \
         FROM users AS u \
         JOIN user_groups AS g ON g.id=u.user_group_id AND g.deleted_at IS NULL \
         JOIN api_key_policies AS p \
           ON p.id=COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) \
         WHERE u.id=$1 AND u.status='active' AND u.deleted_at IS NULL \
         FOR UPDATE OF p",
    )
    .bind(user_id)
    .fetch_optional(&mut **transaction)
    .await?;
    Ok(policy)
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
    quota_limit_amount: Option<rust_decimal::Decimal>,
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
    quota_limit_amount: Option<rust_decimal::Decimal>,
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
    quota_limit_amount: Option<rust_decimal::Decimal>,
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

pub(super) async fn api_key_soft_delete(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    owner_id: Option<Uuid>,
    deleted_by: Uuid,
    expected_updated_at: DateTime<Utc>,
    action: &'static str,
) -> Result<MutationResult, RepositoryError> {
    let before = if let Some(owner_id) = owner_id {
        key_audit_for_user(transaction, id, owner_id).await?
    } else {
        key_audit(transaction, id).await?
    };
    if !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }

    let secret = deleted_api_key_secret(id);
    let updated_at = if let Some(owner_id) = owner_id {
        sqlx::query_scalar(
            "UPDATE api_keys SET \
             status='revoked',secret_value=$4,deleted_at=now(),deleted_by=$3 \
             WHERE id=$1 AND user_id=$2 AND updated_at=$5 \
               AND deleted_at IS NULL AND NOT is_system \
             RETURNING updated_at",
        )
        .bind(id)
        .bind(owner_id)
        .bind(deleted_by)
        .bind(&secret)
        .bind(expected_updated_at)
        .fetch_optional(&mut **transaction)
        .await?
    } else {
        sqlx::query_scalar(
            "UPDATE api_keys SET \
             status='revoked',secret_value=$3,deleted_at=now(),deleted_by=$2 \
             WHERE id=$1 AND updated_at=$4 \
               AND deleted_at IS NULL AND NOT is_system \
             RETURNING updated_at",
        )
        .bind(id)
        .bind(deleted_by)
        .bind(&secret)
        .bind(expected_updated_at)
        .fetch_optional(&mut **transaction)
        .await?
    }
    .ok_or(RepositoryError::Conflict)?;

    let after = if let Some(owner_id) = owner_id {
        key_audit_for_user(transaction, id, owner_id).await?
    } else {
        key_audit(transaction, id).await?
    };
    Ok(MutationResult {
        id,
        object_type: "api_key",
        action,
        before_redacted: before,
        after_redacted: after,
        created_secret: None,
        reason: Some("API key deleted and secret erased".into()),
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn key_audit_for_user(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    user_id: Uuid,
) -> Result<Value, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object('id',id,'user_id',user_id,'name',name,'status',status,'expires_at',expires_at,'permissions',permissions,'allowed_group_ids',allowed_group_ids,'allowed_channel_ids',allowed_channel_ids,'requests_per_minute',requests_per_minute,'max_concurrent_requests',max_concurrent_requests,'quota_limit_amount',quota_limit_amount,'quota_used_amount',quota_used_amount,'deleted_at',deleted_at,'deleted_by',deleted_by,'created_at',created_at,'updated_at',updated_at) FROM api_keys WHERE id=$1 AND user_id=$2 AND NOT is_system FOR UPDATE",
    )
    .bind(id)
    .bind(user_id)
    .fetch_optional(&mut **transaction)
    .await?;
    value.ok_or(RepositoryError::NotFound)
}

pub(super) async fn key_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object('id',id,'user_id',user_id,'name',name,'status',status,'expires_at',expires_at,'permissions',permissions,'allowed_group_ids',allowed_group_ids,'allowed_channel_ids',allowed_channel_ids,'requests_per_minute',requests_per_minute,'max_concurrent_requests',max_concurrent_requests,'quota_limit_amount',quota_limit_amount,'quota_used_amount',quota_used_amount,'deleted_at',deleted_at,'deleted_by',deleted_by,'created_at',created_at,'updated_at',updated_at) FROM api_keys WHERE id=$1 AND NOT is_system FOR UPDATE",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?;
    let Some(value) = value else {
        return Err(RepositoryError::NotFound);
    };
    Ok(value)
}
pub(crate) async fn user_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object( \
            'id',u.id, \
            'email',u.email, \
            'display_name',u.display_name, \
            'role',u.role, \
            'status',u.status, \
            'can_reissue_invitation',(u.password_hash IS NULL AND u.email IS NOT NULL AND u.status IN ('invited','suspended','disabled')), \
            'password_change_required',u.password_change_required, \
            'temporary_password_expires_at',u.temporary_password_expires_at, \
            'user_group_id',u.user_group_id, \
            'user_group_system_role',g.system_role, \
            'default_api_key_policy_id',u.default_api_key_policy_id, \
            'effective_api_key_policy_id',COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id), \
            'balance_amount',u.balance_amount, \
            'deleted_at',u.deleted_at, \
            'deleted_by',u.deleted_by, \
            'created_at',u.created_at, \
            'updated_at',u.updated_at \
         ) FROM users AS u \
         JOIN user_groups AS g ON g.id=u.user_group_id \
         WHERE u.id=$1 AND NOT u.is_system FOR UPDATE OF u,g",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?;
    value.ok_or(RepositoryError::NotFound)
}
pub(super) async fn user_group_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let exists =
        sqlx::query_scalar::<_, bool>("SELECT true FROM user_groups WHERE id=$1 FOR UPDATE")
            .bind(id)
            .fetch_optional(&mut **transaction)
            .await?;
    if exists.is_none() {
        return Err(RepositoryError::NotFound);
    }
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object( \
            'id',g.id, \
            'name',g.name, \
            'description',g.description, \
            'default_api_key_policy_id',g.default_api_key_policy_id, \
            'visible_codex_quota_group_ids',ARRAY( \
                SELECT visibility.channel_group_id \
                FROM user_group_codex_quota_visibility AS visibility \
                WHERE visibility.user_group_id=g.id \
                ORDER BY visibility.channel_group_id \
            ), \
            'system_role',g.system_role, \
            'member_count',count(u.id) FILTER (WHERE u.deleted_at IS NULL AND NOT u.is_system), \
            'deleted_at',g.deleted_at, \
            'deleted_by',g.deleted_by, \
            'created_at',g.created_at, \
            'updated_at',g.updated_at \
         ) \
         FROM user_groups AS g \
         LEFT JOIN users AS u ON u.user_group_id=g.id \
         WHERE g.id=$1 \
         GROUP BY g.id",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?;
    value.ok_or(RepositoryError::NotFound)
}
pub(super) async fn model_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object('id',id,'source_model_id',source_model_id,'display_name',display_name,'provider_name',provider_name,'enabled',enabled,'price_unit_tokens',price_unit_tokens,'input_unit_price',input_unit_price,'cached_input_unit_price',cached_input_unit_price,'cache_write_unit_price',cache_write_unit_price,'output_unit_price',output_unit_price,'price_effective_at',price_effective_at,'advanced_billing',advanced_billing,'last_synced_at',last_synced_at,'deleted_at',deleted_at,'deleted_by',deleted_by,'created_at',created_at,'updated_at',updated_at) FROM models WHERE id=$1 FOR UPDATE",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?;
    value.ok_or(RepositoryError::NotFound)
}

pub(super) async fn capability_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    sqlx::query_scalar::<_, Value>(
        "SELECT jsonb_build_object(
         'id',id,'channel_id',channel_id,'operation',operation,
         'enabled',enabled,'available_models',available_models,
         'request_compression',request_compression,'test_model',test_model,
         'test_pricing_model_id',test_pricing_model_id,'auto_disabled',auto_disabled,
         'auto_disable_reason',auto_disable_reason,'auto_disable_at',auto_disable_at,
         'auto_disable_allowed',auto_disable_allowed,
         'status_statistics_enabled',status_statistics_enabled,
         'config_template_id',config_template_id,
         'billing_multiplier',billing_multiplier,'revision',revision,
         'created_at',created_at,'updated_at',updated_at,'deleted_at',deleted_at)
         FROM channel_capabilities WHERE id=$1 FOR UPDATE",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)
}
pub(super) async fn model_routing_profile_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    sqlx::query_scalar::<_, Value>(
        "SELECT jsonb_build_object( \
             'id',profile.id, \
             'model_id',profile.model_id, \
             'client_model',model.source_model_id, \
             'created_at',profile.created_at, \
             'updated_at',profile.updated_at) \
         FROM model_routing_profiles AS profile \
         JOIN models AS model ON model.id=profile.model_id \
         WHERE profile.id=$1 FOR UPDATE OF profile",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)
}
pub(super) async fn proxy_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object('id',id,'name',name,'proxy_url',regexp_replace(regexp_replace(proxy_url, '^([^:/?#]+://)[^/?#]*@', E'\\\\1'), '[?#].*$', ''),'no_proxy_hosts',no_proxy_hosts,'enabled',enabled,'credential_configured',(username IS NOT NULL OR password IS NOT NULL),'created_at',created_at,'updated_at',updated_at) FROM proxies WHERE id=$1 FOR UPDATE",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?;
    let Some(value) = value else {
        return Err(RepositoryError::NotFound);
    };
    Ok(value)
}
pub(super) async fn config_template_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object('id',id,'name',name,'description',description,'enabled',enabled,'created_at',created_at,'updated_at',updated_at) FROM config_templates WHERE id=$1 FOR UPDATE",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?;
    let Some(value) = value else {
        return Err(RepositoryError::NotFound);
    };
    Ok(value)
}
pub(super) async fn api_key_policy_audit(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT json_build_object('id',id,'name',name,'allowed_group_ids',allowed_group_ids,'allowed_channel_ids',allowed_channel_ids,'enabled',enabled,'created_at',created_at,'updated_at',updated_at) FROM api_key_policies WHERE id=$1 FOR UPDATE",
    )
    .bind(id)
    .fetch_optional(&mut **transaction)
    .await?;
    value.ok_or(RepositoryError::NotFound)
}

pub(super) async fn api_key_policy_insert(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: ApiKeyPolicyInput,
    create: bool,
    expected_updated_at: Option<DateTime<Utc>>,
) -> Result<MutationResult, RepositoryError> {
    if input.name.trim().is_empty() {
        return Err(RepositoryError::Validation);
    }
    validate_target_lists(&input.allowed_group_ids, &input.allowed_channel_ids, false)?;
    let before = if create {
        json!({})
    } else {
        api_key_policy_audit(transaction, id).await?
    };
    let updated_at = if create {
        sqlx::query_scalar(
            "INSERT INTO api_key_policies \
             (id,name,allowed_group_ids,allowed_channel_ids,enabled) \
             VALUES ($1,$2,$3,$4,$5) RETURNING updated_at",
        )
        .bind(id)
        .bind(&input.name)
        .bind(&input.allowed_group_ids)
        .bind(&input.allowed_channel_ids)
        .bind(input.enabled)
        .fetch_one(&mut **transaction)
        .await?
    } else {
        sqlx::query_scalar(
            "UPDATE api_key_policies \
             SET name=$2,allowed_group_ids=$3,allowed_channel_ids=$4,enabled=$5 \
             WHERE id=$1 AND updated_at=$6 RETURNING updated_at",
        )
        .bind(id)
        .bind(&input.name)
        .bind(&input.allowed_group_ids)
        .bind(&input.allowed_channel_ids)
        .bind(input.enabled)
        .bind(expected_updated_at.expect("PUT version"))
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?
    };
    authorization::pg_write(
        transaction,
        id,
        GrantOwner::Policy,
        &before,
        &input.allowed_group_ids,
        &input.allowed_channel_ids,
    )
    .await?;
    Ok(MutationResult {
        id,
        object_type: "api_key_policy",
        action: if create { "create" } else { "update" },
        before_redacted: before,
        after_redacted: api_key_policy_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

pub(super) fn default_user_group_id(role: &str) -> Result<Uuid, RepositoryError> {
    match role {
        "user" => Ok(DEFAULT_USER_GROUP_ID),
        "admin" => Ok(DEFAULT_ADMIN_GROUP_ID),
        _ => Err(RepositoryError::Validation),
    }
}

pub(super) async fn ensure_api_key_owner_exists(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<(), RepositoryError> {
    let exists = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS( \
            SELECT 1 FROM users \
            WHERE id=$1 AND deleted_at IS NULL AND NOT is_system \
        )",
    )
    .bind(id)
    .fetch_one(&mut **transaction)
    .await?;
    if exists {
        Ok(())
    } else {
        Err(RepositoryError::Validation)
    }
}

pub(super) async fn ensure_user_group_exists(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<(), RepositoryError> {
    let exists = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS( \
            SELECT 1 FROM user_groups WHERE id=$1 AND deleted_at IS NULL \
        )",
    )
    .bind(id)
    .fetch_one(&mut **transaction)
    .await?;
    if exists {
        Ok(())
    } else {
        Err(RepositoryError::Validation)
    }
}

pub(super) async fn resolve_user_group_id(
    transaction: &mut Transaction<'_, Postgres>,
    requested: Option<Uuid>,
    role: &str,
) -> Result<Uuid, RepositoryError> {
    let id = requested.unwrap_or(default_user_group_id(role)?);
    ensure_user_group_exists(transaction, id).await?;
    Ok(id)
}

pub(super) async fn ensure_enabled_policy(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<(), RepositoryError> {
    let enabled = sqlx::query_scalar::<_, bool>("SELECT enabled FROM api_key_policies WHERE id=$1")
        .bind(id)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Validation)?;
    if enabled {
        Ok(())
    } else {
        Err(RepositoryError::Validation)
    }
}

pub(super) async fn replace_user_group_codex_quota_visibility(
    transaction: &mut Transaction<'_, Postgres>,
    user_group_id: Uuid,
    channel_group_ids: &[Uuid],
) -> Result<(), RepositoryError> {
    let unique_ids = channel_group_ids.iter().copied().collect::<HashSet<_>>();
    if unique_ids.len() != channel_group_ids.len() {
        return Err(RepositoryError::Validation);
    }
    if !channel_group_ids.is_empty() {
        let valid_count = sqlx::query_scalar::<_, i64>(
            "SELECT count(*) \
             FROM routing_groups g \
             WHERE g.id=ANY($1) AND g.deleted_at IS NULL",
        )
        .bind(channel_group_ids)
        .fetch_one(&mut **transaction)
        .await?;
        if valid_count != channel_group_ids.len() as i64 {
            return Err(RepositoryError::Validation);
        }
    }

    sqlx::query("DELETE FROM user_group_codex_quota_visibility WHERE user_group_id=$1")
        .bind(user_group_id)
        .execute(&mut **transaction)
        .await?;
    if !channel_group_ids.is_empty() {
        sqlx::query(
            "INSERT INTO user_group_codex_quota_visibility \
             (user_group_id,channel_group_id) \
             SELECT $1,selected.channel_group_id \
             FROM unnest($2::uuid[]) AS selected(channel_group_id)",
        )
        .bind(user_group_id)
        .bind(channel_group_ids)
        .execute(&mut **transaction)
        .await?;
    }
    Ok(())
}

pub(super) async fn user_group_insert(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: UserGroupInput,
    create: bool,
    expected_updated_at: Option<DateTime<Utc>>,
) -> Result<MutationResult, RepositoryError> {
    if input.name.trim().is_empty()
        || input.name.len() > 100
        || input
            .description
            .as_ref()
            .is_some_and(|description| description.len() > 500)
    {
        return Err(RepositoryError::Validation);
    }
    let before = if create {
        json!({})
    } else {
        user_group_audit(transaction, id).await?
    };
    if !create && !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }
    if let Some(policy_id) = input.default_api_key_policy_id {
        let current_policy_id = before["default_api_key_policy_id"]
            .as_str()
            .and_then(|value| Uuid::parse_str(value).ok());
        if create || current_policy_id != Some(policy_id) {
            ensure_enabled_policy(transaction, policy_id).await?;
        }
    }
    let updated_at = if create {
        sqlx::query_scalar(
            "INSERT INTO user_groups \
             (id,name,description,default_api_key_policy_id) \
             VALUES ($1,$2,$3,$4) RETURNING updated_at",
        )
        .bind(id)
        .bind(&input.name)
        .bind(&input.description)
        .bind(input.default_api_key_policy_id)
        .fetch_one(&mut **transaction)
        .await?
    } else {
        sqlx::query_scalar(
            "UPDATE user_groups SET \
             name=$2,description=$3,default_api_key_policy_id=$4 \
             WHERE id=$1 AND updated_at=$5 AND deleted_at IS NULL \
             RETURNING updated_at",
        )
        .bind(id)
        .bind(&input.name)
        .bind(&input.description)
        .bind(input.default_api_key_policy_id)
        .bind(expected_updated_at.expect("PUT version"))
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?
    };
    replace_user_group_codex_quota_visibility(
        transaction,
        id,
        &input.visible_codex_quota_group_ids,
    )
    .await?;
    Ok(MutationResult {
        id,
        object_type: "user_group",
        action: if create { "create" } else { "update" },
        before_redacted: before,
        after_redacted: user_group_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn user_group_soft_delete(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    deleted_by: Uuid,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    let before = user_group_audit(transaction, id).await?;
    if !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }
    let current_updated_at: DateTime<Utc> = serde_json::from_value(before["updated_at"].clone())
        .map_err(|_| RepositoryError::Validation)?;
    if current_updated_at != expected_updated_at {
        return Err(RepositoryError::Conflict);
    }
    if !before["system_role"].is_null() {
        return Err(RepositoryError::ProtectedUserGroup);
    }

    let reassigned_users = sqlx::query(
        "UPDATE users SET user_group_id=CASE role \
             WHEN 'admin' THEN $2 ELSE $3 END \
         WHERE user_group_id=$1 AND deleted_at IS NULL AND NOT is_system",
    )
    .bind(id)
    .bind(DEFAULT_ADMIN_GROUP_ID)
    .bind(DEFAULT_USER_GROUP_ID)
    .execute(&mut **transaction)
    .await?;

    let disabled_codes = sqlx::query(
        "UPDATE registration_invitation_codes SET enabled=false \
         WHERE user_group_id=$1 AND enabled",
    )
    .bind(id)
    .execute(&mut **transaction)
    .await?;
    sqlx::query("DELETE FROM user_group_codex_quota_visibility WHERE user_group_id=$1")
        .bind(id)
        .execute(&mut **transaction)
        .await?;

    let updated_at = sqlx::query_scalar(
        "UPDATE user_groups SET deleted_at=now(),deleted_by=$2 \
         WHERE id=$1 AND updated_at=$3 AND deleted_at IS NULL \
         RETURNING updated_at",
    )
    .bind(id)
    .bind(deleted_by)
    .bind(expected_updated_at)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;

    Ok(MutationResult {
        id,
        object_type: "user_group",
        action: "delete",
        before_redacted: before,
        after_redacted: user_group_audit(transaction, id).await?,
        created_secret: None,
        reason: Some(format!(
            "{} users reassigned; {} registration invitation codes disabled",
            reassigned_users.rows_affected(),
            disabled_codes.rows_affected()
        )),
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn user_create(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: UserInput,
) -> Result<MutationResult, RepositoryError> {
    let user_group_id =
        resolve_user_group_id(transaction, input.user_group_id, &input.role).await?;
    if let Some(policy_id) = input.default_api_key_policy_id {
        ensure_enabled_policy(transaction, policy_id).await?;
    }
    let updated_at = sqlx::query_scalar(
        "INSERT INTO users \
         (id,email,display_name,role,status,balance_amount,user_group_id,default_api_key_policy_id) \
         VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING updated_at",
    )
    .bind(id)
    .bind(&input.email)
    .bind(&input.display_name)
    .bind(&input.role)
    .bind(&input.status)
    .bind(input.balance_amount)
    .bind(user_group_id)
    .bind(input.default_api_key_policy_id)
    .fetch_one(&mut **transaction)
    .await?;
    Ok(MutationResult {
        id,
        object_type: "user",
        action: "create",
        before_redacted: json!({}),
        after_redacted: user_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn user_update(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: UserUpdateInput,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    if input.is_empty() {
        return Err(RepositoryError::Validation);
    }

    let before = user_audit(transaction, id).await?;
    if !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }
    validate_user_update(transaction, &before, &input).await?;

    let email_changed = input
        .email
        .as_ref()
        .is_some_and(|email| before["email"].as_str() != email.as_deref());
    let role_changed = input
        .role
        .as_deref()
        .is_some_and(|role| before["role"].as_str() != Some(role));
    let status_changed = input
        .status
        .as_deref()
        .is_some_and(|status| before["status"].as_str() != Some(status));
    let invalidates_sessions = email_changed || role_changed || status_changed;
    let resolved_group_id = if let Some(group_id) = input.user_group_id {
        Some(group_id)
    } else if role_changed && before["user_group_system_role"].as_str() == before["role"].as_str() {
        Some(default_user_group_id(
            input.role.as_deref().ok_or(RepositoryError::Validation)?,
        )?)
    } else {
        None
    };
    if let Some(group_id) = resolved_group_id {
        ensure_user_group_exists(transaction, group_id).await?;
    }

    let UserUpdateInput {
        display_name,
        email,
        role,
        status,
        balance_amount,
        user_group_id: _,
        default_api_key_policy_id,
    } = input;
    let email_present = email.is_some();
    let email = email.flatten();
    let policy_present = default_api_key_policy_id.is_some();
    let default_api_key_policy_id = default_api_key_policy_id.flatten();

    let updated_at = sqlx::query_scalar(
        "UPDATE users SET \
         email=CASE WHEN $2 THEN $3::varchar ELSE email END, \
         display_name=COALESCE($4,display_name), \
         role=COALESCE($5,role), \
         status=COALESCE($6,status), \
         balance_amount=COALESCE($7,balance_amount), \
         user_group_id=COALESCE($8,user_group_id), \
         default_api_key_policy_id=CASE WHEN $9 THEN $10::uuid ELSE default_api_key_policy_id END, \
         auth_version=auth_version+CASE WHEN $11 THEN 1 ELSE 0 END \
         WHERE id=$1 AND updated_at=$12 AND deleted_at IS NULL RETURNING updated_at",
    )
    .bind(id)
    .bind(email_present)
    .bind(email)
    .bind(display_name)
    .bind(role)
    .bind(status)
    .bind(balance_amount)
    .bind(resolved_group_id)
    .bind(policy_present)
    .bind(default_api_key_policy_id)
    .bind(invalidates_sessions)
    .bind(expected_updated_at)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;

    if invalidates_sessions {
        sqlx::query(
            "UPDATE user_sessions SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL",
        )
        .bind(id)
        .execute(&mut **transaction)
        .await?;
    }

    Ok(MutationResult {
        id,
        object_type: "user",
        action: "update",
        before_redacted: before,
        after_redacted: user_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn validate_user_update(
    transaction: &mut Transaction<'_, Postgres>,
    before: &Value,
    input: &UserUpdateInput,
) -> Result<(), RepositoryError> {
    if input
        .display_name
        .as_ref()
        .is_some_and(|name| name.trim().is_empty() || name.len() > 200)
        || input.email.as_ref().is_some_and(|email| {
            email.as_ref().is_some_and(|email| {
                let email = email.trim();
                email.is_empty()
                    || email.len() > 320
                    || email.bytes().any(|byte| byte.is_ascii_whitespace())
                    || !email.contains('@')
            })
        })
        || input
            .role
            .as_deref()
            .is_some_and(|role| !matches!(role, "user" | "admin"))
    {
        return Err(RepositoryError::Validation);
    }

    if let Some(next_status) = input.status.as_deref() {
        let current_status = before["status"]
            .as_str()
            .ok_or(RepositoryError::Validation)?;
        validate_user_status_transition(
            current_status,
            next_status,
            before["can_reissue_invitation"].as_bool() == Some(true),
        )?;
    }

    if let Some(Some(policy_id)) = input.default_api_key_policy_id {
        let current_policy_id = before["default_api_key_policy_id"]
            .as_str()
            .and_then(|value| Uuid::parse_str(value).ok());
        if current_policy_id != Some(policy_id) {
            ensure_enabled_policy(transaction, policy_id).await?;
        }
    }
    if let Some(group_id) = input.user_group_id {
        ensure_user_group_exists(transaction, group_id).await?;
    }

    Ok(())
}

pub(super) fn validate_user_status_transition(
    current_status: &str,
    next_status: &str,
    can_reissue_invitation: bool,
) -> Result<(), RepositoryError> {
    if !matches!(next_status, "active" | "suspended" | "disabled") {
        return Err(RepositoryError::Validation);
    }
    if current_status != next_status
        && !matches!(current_status, "active" | "suspended" | "disabled")
    {
        return Err(RepositoryError::Validation);
    }
    if next_status == "active" && current_status != "active" && can_reissue_invitation {
        return Err(RepositoryError::Validation);
    }
    Ok(())
}

pub(super) async fn user_soft_delete(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    deleted_by: Uuid,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    if id == deleted_by {
        return Err(RepositoryError::CannotDeleteSelf);
    }
    let before = user_audit(transaction, id).await?;
    if !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }
    let current_updated_at: DateTime<Utc> = serde_json::from_value(before["updated_at"].clone())
        .map_err(|_| RepositoryError::Validation)?;
    if current_updated_at != expected_updated_at {
        return Err(RepositoryError::Conflict);
    }
    if before["role"].as_str() == Some("admin") && before["status"].as_str() == Some("active") {
        let remaining = sqlx::query_scalar::<_, i64>(
            "SELECT count(*) FROM users \
             WHERE role='admin' AND status='active' AND NOT is_system \
               AND deleted_at IS NULL AND id<>$1",
        )
        .bind(id)
        .fetch_one(&mut **transaction)
        .await?;
        if remaining == 0 {
            return Err(RepositoryError::LastAdministrator);
        }
    }

    let deleted_name = format!("Deleted user {}", id.simple());
    let updated_at = sqlx::query_scalar(
        "UPDATE users SET \
         email=NULL,display_name=$2,role='user',status='disabled',password_hash=NULL, \
         password_change_required=false,temporary_password_issued_at=NULL, \
         temporary_password_expires_at=NULL, \
         auth_version=auth_version+1,user_group_id=$3,default_api_key_policy_id=NULL, \
         deleted_at=now(),deleted_by=$4 \
         WHERE id=$1 AND updated_at=$5 AND deleted_at IS NULL AND NOT is_system \
         RETURNING updated_at",
    )
    .bind(id)
    .bind(deleted_name)
    .bind(DEFAULT_USER_GROUP_ID)
    .bind(deleted_by)
    .bind(expected_updated_at)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    sqlx::query(
        "UPDATE user_sessions SET revoked_at=now() \
         WHERE user_id=$1 AND revoked_at IS NULL",
    )
    .bind(id)
    .execute(&mut **transaction)
    .await?;
    sqlx::query(
        "UPDATE user_invitations SET revoked_at=now() \
         WHERE user_id=$1 AND accepted_at IS NULL AND revoked_at IS NULL",
    )
    .bind(id)
    .execute(&mut **transaction)
    .await?;
    sqlx::query(
        "UPDATE api_keys SET \
         status='revoked', \
         secret_value='deleted-api-key-' || id::text, \
         deleted_at=now(), \
         deleted_by=$2 \
         WHERE user_id=$1 AND deleted_at IS NULL AND NOT is_system",
    )
    .bind(id)
    .bind(deleted_by)
    .execute(&mut **transaction)
    .await?;

    Ok(MutationResult {
        id,
        object_type: "user",
        action: "delete",
        before_redacted: before,
        after_redacted: user_audit(transaction, id).await?,
        created_secret: None,
        reason: Some("user anonymized and API keys deleted".into()),
        updated_at,
        correlation_id: None,
    })
}
pub(super) async fn model_insert(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: ModelInput,
    create: bool,
    expected_updated_at: Option<DateTime<Utc>>,
) -> Result<MutationResult, RepositoryError> {
    if input
        .source_payload
        .as_ref()
        .is_some_and(|payload| payload.as_object().is_none())
    {
        return Err(RepositoryError::Validation);
    }
    if input.advanced_billing.as_ref().is_some_and(|billing| {
        crate::domain::CompiledAdvancedBilling::compile(billing.clone()).is_err()
    }) {
        return Err(RepositoryError::Validation);
    }
    let advanced_billing_present = input.advanced_billing.is_some();
    let advanced_billing = serde_json::to_value(input.advanced_billing.unwrap_or_default())
        .expect("advanced billing serializes");
    let source_payload_present = input.source_payload.is_some();
    let source_payload = input.source_payload.unwrap_or_else(empty_object);
    let before = if create {
        json!({})
    } else {
        model_audit(transaction, id).await?
    };
    if !create && !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }
    let updated_at = if create {
        sqlx::query_scalar("INSERT INTO models (id,source_model_id,display_name,provider_name,enabled,currency,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at,advanced_billing,source_payload) VALUES ($1,$2,$3,$4,$5,'USD',$6,$7,$8,$9,$10,$11,$12,$13) RETURNING updated_at")
            .bind(id)
            .bind(&input.source_model_id)
            .bind(&input.display_name)
            .bind(&input.provider_name)
            .bind(input.enabled)
            .bind(input.price_unit_tokens)
            .bind(input.input_unit_price)
            .bind(input.cached_input_unit_price)
            .bind(input.cache_write_unit_price)
            .bind(input.output_unit_price)
            .bind(input.price_effective_at)
            .bind(&advanced_billing)
            .bind(&source_payload)
            .fetch_one(&mut **transaction)
            .await?
    } else {
        sqlx::query_scalar("UPDATE models SET source_model_id=$2,display_name=$3,provider_name=$4,enabled=$5,currency='USD',price_unit_tokens=$6,input_unit_price=$7,cached_input_unit_price=$8,cache_write_unit_price=$9,output_unit_price=$10,price_effective_at=$11,advanced_billing=CASE WHEN $12 THEN $13 ELSE advanced_billing END,source_payload=CASE WHEN $14 THEN $15 ELSE source_payload END WHERE id=$1 AND updated_at=$16 AND deleted_at IS NULL RETURNING updated_at")
            .bind(id)
            .bind(&input.source_model_id)
            .bind(&input.display_name)
            .bind(&input.provider_name)
            .bind(input.enabled)
            .bind(input.price_unit_tokens)
            .bind(input.input_unit_price)
            .bind(input.cached_input_unit_price)
            .bind(input.cache_write_unit_price)
            .bind(input.output_unit_price)
            .bind(input.price_effective_at)
            .bind(advanced_billing_present)
            .bind(&advanced_billing)
            .bind(source_payload_present)
            .bind(&source_payload)
            .bind(expected_updated_at.expect("PUT version"))
            .fetch_optional(&mut **transaction)
            .await?
            .ok_or(RepositoryError::Conflict)?
    };
    Ok(MutationResult {
        id,
        object_type: "model",
        action: if create { "create" } else { "update" },
        before_redacted: before,
        after_redacted: model_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn model_soft_delete(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    deleted_by: Uuid,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    let before = model_audit(transaction, id).await?;
    if !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }
    let current_updated_at: DateTime<Utc> = serde_json::from_value(before["updated_at"].clone())
        .map_err(|_| RepositoryError::Validation)?;
    if current_updated_at != expected_updated_at {
        return Err(RepositoryError::Conflict);
    }

    let disabled_operation_rules = sqlx::query(
        "UPDATE model_operation_rules AS rule \
         SET enabled=false \
         FROM model_routing_profiles AS profile \
         WHERE profile.model_id=$1 \
           AND rule.model_routing_profile_id=profile.id \
           AND rule.enabled",
    )
    .bind(id)
    .execute(&mut **transaction)
    .await?
    .rows_affected();
    // Deleted pricing models cannot be edited again; withdraw their candidates
    // now so they cannot permanently pin otherwise removable capabilities.
    sqlx::query(
        "DELETE FROM model_capability_tiers WHERE rule_id IN ( \
         SELECT rule.id FROM model_operation_rules rule \
         JOIN model_routing_profiles profile ON profile.id=rule.model_routing_profile_id \
         WHERE profile.model_id=$1)",
    )
    .bind(id)
    .execute(&mut **transaction)
    .await?;
    let cleared_scheduled_tests = sqlx::query(
        "UPDATE channel_capabilities \
         SET test_model=NULL,test_pricing_model_id=NULL,revision=gen_random_uuid() \
         WHERE test_pricing_model_id=$1 AND deleted_at IS NULL",
    )
    .bind(id)
    .execute(&mut **transaction)
    .await?
    .rows_affected();
    let updated_at = sqlx::query_scalar(
        "UPDATE models \
         SET enabled=false,deleted_at=now(),deleted_by=$2 \
         WHERE id=$1 AND updated_at=$3 AND deleted_at IS NULL \
         RETURNING updated_at",
    )
    .bind(id)
    .bind(deleted_by)
    .bind(expected_updated_at)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;

    Ok(MutationResult {
        id,
        object_type: "model",
        action: "delete",
        before_redacted: before,
        after_redacted: model_audit(transaction, id).await?,
        created_secret: None,
        reason: Some(format!(
            "{disabled_operation_rules} operation rules disabled; \
             {cleared_scheduled_tests} scheduled test references cleared"
        )),
        updated_at,
        correlation_id: None,
    })
}

pub(in crate::persistence) async fn import_model(
    transaction: &mut Transaction<'_, Postgres>,
    input: ModelsDevModel,
    synced_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    if input.source_payload.as_object().is_none() {
        return Err(RepositoryError::Validation);
    }
    let id = Uuid::new_v4();
    let advanced_billing =
        serde_json::to_value(&input.advanced_billing).expect("advanced billing serializes");
    let updated_at = sqlx::query_scalar("INSERT INTO models (id,source_model_id,display_name,provider_name,enabled,currency,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at,advanced_billing,source_payload,last_synced_at) VALUES ($1,$2,$3,$4,true,'USD',1000000,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT (source_model_id) WHERE deleted_at IS NULL DO NOTHING RETURNING updated_at")
        .bind(id)
        .bind(&input.model_id)
        .bind(&input.display_name)
        .bind(&input.provider_name)
        .bind(input.input_unit_price)
        .bind(input.cached_input_unit_price)
        .bind(input.cache_write_unit_price)
        .bind(input.output_unit_price)
        .bind(synced_at)
        .bind(&advanced_billing)
        .bind(&input.source_payload)
        .bind(synced_at)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?;
    Ok(MutationResult {
        id,
        object_type: "model",
        action: "import",
        before_redacted: json!({}),
        after_redacted: model_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}
/// Refreshes catalog-owned price facts, long-context tiers, and any available
/// service tiers or request multipliers for a local source model. Display name,
/// provider label, enabled state, and unmatched local billing rules remain
/// administrator-managed.
pub(super) async fn sync_model_price(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: ModelsDevModel,
    synced_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    if input.source_payload.as_object().is_none() {
        return Err(RepositoryError::Validation);
    }
    let current_advanced_billing: Value = sqlx::query_scalar(
        "SELECT advanced_billing
         FROM models
         WHERE id=$1 AND source_model_id=$2 AND deleted_at IS NULL
         FOR UPDATE",
    )
    .bind(id)
    .bind(&input.model_id)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    let before = model_audit(transaction, id).await?;
    let advanced_billing =
        merge_synced_advanced_billing(current_advanced_billing, input.advanced_billing)?;
    let updated_at = sqlx::query_scalar(
        "UPDATE models
         SET currency='USD',
             price_unit_tokens=1000000,
             input_unit_price=$3,
             cached_input_unit_price=$4,
             cache_write_unit_price=$5,
             output_unit_price=$6,
             price_effective_at=$7,
             advanced_billing=$8,
             source_payload=$9,
             last_synced_at=$7
         WHERE id=$1 AND source_model_id=$2 AND deleted_at IS NULL
         RETURNING updated_at",
    )
    .bind(id)
    .bind(&input.model_id)
    .bind(input.input_unit_price)
    .bind(input.cached_input_unit_price)
    .bind(input.cache_write_unit_price)
    .bind(input.output_unit_price)
    .bind(synced_at)
    .bind(&advanced_billing)
    .bind(&input.source_payload)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    Ok(MutationResult {
        id,
        object_type: "model",
        action: "price_sync",
        before_redacted: before,
        after_redacted: model_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

pub(super) fn merge_synced_advanced_billing(
    current: Value,
    synced: crate::domain::AdvancedBilling,
) -> Result<Value, RepositoryError> {
    let mut merged = serde_json::from_value::<crate::domain::AdvancedBilling>(current)
        .map_err(|_| RepositoryError::Validation)?;
    merged.long_context_tiers = synced.long_context_tiers;
    if !synced.request_multipliers.is_empty() {
        merged.request_multipliers.retain(|current| {
            !synced.request_multipliers.iter().any(|catalog| {
                current.json_pointer == catalog.json_pointer && current.value == catalog.value
            })
        });
        merged
            .request_multipliers
            .extend(synced.request_multipliers);
    }
    if !synced.service_tiers.is_empty() {
        for catalog in synced.service_tiers {
            if let Some(existing) = merged
                .service_tiers
                .iter_mut()
                .find(|tier| tier.id == catalog.id)
            {
                existing.multiplier = catalog.multiplier;
            } else {
                merged.service_tiers.push(catalog);
            }
        }
    }
    crate::domain::CompiledAdvancedBilling::compile(merged.clone())
        .map_err(|_| RepositoryError::Validation)?;
    serde_json::to_value(merged).map_err(|_| RepositoryError::Validation)
}

pub(super) async fn channel_recover(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    let before = capability_audit(transaction, id).await?;
    if !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }
    let current_updated_at: DateTime<Utc> = serde_json::from_value(before["updated_at"].clone())
        .map_err(|_| RepositoryError::Validation)?;
    if current_updated_at != expected_updated_at || before["auto_disabled"].as_bool() != Some(true)
    {
        return Err(RepositoryError::Conflict);
    }
    let reason = "manually recovered by administrator".to_owned();
    let updated_at = sqlx::query_scalar(
        "UPDATE channel_capabilities
         SET auto_disabled=false, auto_disable_reason=NULL,auto_disable_at=NULL,revision=gen_random_uuid()
         WHERE id=$1 AND updated_at=$2 AND auto_disabled AND deleted_at IS NULL
         RETURNING updated_at",
    )
    .bind(id)
    .bind(expected_updated_at)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    Ok(MutationResult {
        id,
        object_type: "channel_capability",
        action: "manual_recover",
        before_redacted: before,
        after_redacted: capability_audit(transaction, id).await?,
        created_secret: None,
        reason: Some(reason),
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn model_routing_profile_insert(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: ModelRuleCreateInput,
) -> Result<MutationResult, RepositoryError> {
    let model_enabled = sqlx::query_scalar::<_, bool>(
        "SELECT enabled FROM models \
         WHERE id=$1 AND deleted_at IS NULL FOR UPDATE",
    )
    .bind(input.model_id)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    if !model_enabled {
        return Err(RepositoryError::Validation);
    }
    let already_exists = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM model_routing_profiles WHERE model_id=$1)",
    )
    .bind(input.model_id)
    .fetch_one(&mut **transaction)
    .await?;
    if already_exists {
        return Err(RepositoryError::Conflict);
    }
    let updated_at = sqlx::query_scalar(
        "INSERT INTO model_routing_profiles (id,model_id) VALUES ($1,$2) \
         ON CONFLICT (model_id) DO NOTHING \
         RETURNING updated_at",
    )
    .bind(id)
    .bind(input.model_id)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    Ok(MutationResult {
        id,
        object_type: "model_rule",
        action: "create",
        before_redacted: json!({}),
        after_redacted: model_routing_profile_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn proxy_insert(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: ProxyCreateInput,
) -> Result<MutationResult, RepositoryError> {
    let updated_at = sqlx::query_scalar("INSERT INTO proxies (id,name,proxy_url,username,password,no_proxy_hosts,enabled) VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING updated_at")
        .bind(id)
        .bind(&input.name)
        .bind(&input.proxy_url)
        .bind(&input.username)
        .bind(&input.password)
        .bind(&input.no_proxy_hosts)
        .bind(input.enabled)
        .fetch_one(&mut **transaction)
        .await?;
    Ok(MutationResult {
        id,
        object_type: "proxy",
        action: "create",
        before_redacted: json!({}),
        after_redacted: proxy_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}
pub(super) async fn proxy_update(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: ProxyInput,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    let before = proxy_audit(transaction, id).await?;
    let username_present = input.username.is_some();
    let password_present = input.password.is_some();
    let updated_at = sqlx::query_scalar("UPDATE proxies SET name=$2,proxy_url=$3,username=CASE WHEN $4 THEN $5 ELSE username END,password=CASE WHEN $6 THEN $7 ELSE password END,no_proxy_hosts=$8,enabled=$9 WHERE id=$1 AND updated_at=$10 RETURNING updated_at")
        .bind(id)
        .bind(&input.name)
        .bind(&input.proxy_url)
        .bind(username_present)
        .bind(input.username.flatten())
        .bind(password_present)
        .bind(input.password.flatten())
        .bind(&input.no_proxy_hosts)
        .bind(input.enabled)
        .bind(expected_updated_at)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?;
    Ok(MutationResult {
        id,
        object_type: "proxy",
        action: "update",
        before_redacted: before,
        after_redacted: proxy_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}
pub(super) async fn proxy_delete(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    let before = proxy_audit(transaction, id).await?;
    let current_updated_at: DateTime<Utc> = serde_json::from_value(before["updated_at"].clone())
        .map_err(|_| RepositoryError::Validation)?;
    if current_updated_at != expected_updated_at {
        return Err(RepositoryError::Conflict);
    }
    let in_use = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM upstream_accesses WHERE proxy_id=$1) \
             OR EXISTS(SELECT 1 FROM codex_oauth_credentials WHERE proxy_id=$1) \
             OR EXISTS(SELECT 1 FROM codex_oauth_flows WHERE proxy_id=$1)",
    )
    .bind(id)
    .fetch_one(&mut **transaction)
    .await?;
    if in_use {
        return Err(RepositoryError::ProxyInUse);
    }
    let deleted = sqlx::query("DELETE FROM proxies WHERE id=$1 AND updated_at=$2")
        .bind(id)
        .bind(expected_updated_at)
        .execute(&mut **transaction)
        .await?;
    if deleted.rows_affected() != 1 {
        return Err(RepositoryError::Conflict);
    }
    Ok(MutationResult {
        id,
        object_type: "proxy",
        action: "delete",
        before_redacted: before,
        after_redacted: json!({}),
        created_secret: None,
        reason: None,
        updated_at: expected_updated_at,
        correlation_id: None,
    })
}
pub(super) async fn config_template_insert(
    transaction: &mut Transaction<'_, Postgres>,
    id: Uuid,
    input: impl Into<ConfigTemplateMutationInput>,
    create: bool,
    expected_updated_at: Option<DateTime<Utc>>,
) -> Result<MutationResult, RepositoryError> {
    let input = input.into();
    if create && input.document.is_none() {
        return Err(RepositoryError::Validation);
    }
    let document_present = input.document.is_some();
    let document = input.document.unwrap_or_else(empty_object);
    let before = if create {
        json!({})
    } else {
        config_template_audit(transaction, id).await?
    };
    let updated_at = if create {
        sqlx::query_scalar("INSERT INTO config_templates (id,name,description,document,enabled) VALUES ($1,$2,$3,$4,$5) RETURNING updated_at")
            .bind(id)
            .bind(&input.name)
            .bind(&input.description)
            .bind(&document)
            .bind(input.enabled)
            .fetch_one(&mut **transaction)
            .await?
    } else {
        sqlx::query_scalar("UPDATE config_templates SET name=$2,description=$3,document=CASE WHEN $4 THEN $5 ELSE document END,enabled=$6 WHERE id=$1 AND updated_at=$7 RETURNING updated_at")
            .bind(id)
            .bind(&input.name)
            .bind(&input.description)
            .bind(document_present)
            .bind(&document)
            .bind(input.enabled)
            .bind(expected_updated_at.expect("PUT version"))
            .fetch_optional(&mut **transaction)
            .await?
            .ok_or(RepositoryError::Conflict)?
    };
    Ok(MutationResult {
        id,
        object_type: "config_template",
        action: if create { "create" } else { "update" },
        before_redacted: before,
        after_redacted: config_template_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at,
        correlation_id: None,
    })
}

#[cfg(test)]
mod synced_advanced_billing_tests {
    use rust_decimal::Decimal;
    use serde_json::json;

    use super::merge_synced_advanced_billing;
    use crate::domain::{
        AdvancedBilling, BillingWeekday, LongContextTier, RequestBillingMultiplier,
        ServiceTierConfig, TimeBillingMultiplier,
    };

    #[test]
    fn sync_preserves_local_request_and_time_multipliers() {
        let current = serde_json::to_value(AdvancedBilling {
            long_context_tiers: vec![],
            request_multipliers: vec![RequestBillingMultiplier {
                json_pointer: "/reasoning/effort".into(),
                value: json!("high"),
                multiplier: Decimal::from(2),
            }],
            time_multipliers: vec![TimeBillingMultiplier {
                label: "peak".into(),
                weekdays: vec![
                    BillingWeekday::Monday,
                    BillingWeekday::Tuesday,
                    BillingWeekday::Wednesday,
                    BillingWeekday::Thursday,
                    BillingWeekday::Friday,
                ],
                start_time: "01:00".into(),
                end_time: "04:00".into(),
                multiplier: Decimal::from(2),
            }],
            service_tiers: vec![
                ServiceTierConfig {
                    id: "priority".into(),
                    enabled: false,
                    multiplier: Decimal::new(15, 1),
                    description: Some("Fast lane".into()),
                },
                ServiceTierConfig {
                    id: "flex".into(),
                    enabled: true,
                    multiplier: Decimal::new(5, 1),
                    description: None,
                },
            ],
            ..AdvancedBilling::default()
        })
        .unwrap();
        let merged = merge_synced_advanced_billing(
            current,
            AdvancedBilling {
                long_context_tiers: vec![LongContextTier {
                    input_tokens_threshold: 128_000,
                    input_unit_price: Decimal::from(3),
                    cached_input_unit_price: Decimal::new(3, 1),
                    cache_write_unit_price: Decimal::ZERO,
                    output_unit_price: Some(Decimal::from(6)),
                }],
                service_tiers: vec![
                    ServiceTierConfig {
                        id: "priority".into(),
                        enabled: true,
                        multiplier: Decimal::from(2),
                        description: None,
                    },
                    ServiceTierConfig {
                        id: "scale".into(),
                        enabled: true,
                        multiplier: Decimal::new(12, 1),
                        description: None,
                    },
                ],
                ..AdvancedBilling::default()
            },
        )
        .unwrap();
        let merged: AdvancedBilling = serde_json::from_value(merged).unwrap();

        assert_eq!(merged.long_context_tiers[0].input_tokens_threshold, 128_000);
        assert_eq!(merged.request_multipliers.len(), 1);
        assert_eq!(
            merged.request_multipliers[0].json_pointer,
            "/reasoning/effort"
        );
        assert_eq!(merged.time_multipliers.len(), 1);
        assert_eq!(merged.time_multipliers[0].label, "peak");
        assert_eq!(
            merged.time_multipliers[0].weekdays,
            vec![
                BillingWeekday::Monday,
                BillingWeekday::Tuesday,
                BillingWeekday::Wednesday,
                BillingWeekday::Thursday,
                BillingWeekday::Friday,
            ]
        );
        assert_eq!(
            merged.service_tiers,
            vec![
                ServiceTierConfig {
                    id: "priority".into(),
                    enabled: false,
                    multiplier: Decimal::from(2),
                    description: Some("Fast lane".into()),
                },
                ServiceTierConfig {
                    id: "flex".into(),
                    enabled: true,
                    multiplier: Decimal::new(5, 1),
                    description: None,
                },
                ServiceTierConfig {
                    id: "scale".into(),
                    enabled: true,
                    multiplier: Decimal::new(12, 1),
                    description: None,
                },
            ]
        );
    }
}
