use super::*;

#[derive(FromRow)]
pub(super) struct SelfApiKeyCurrentRow {
    pub(super) allowed_group_ids: String,
    pub(super) allowed_channel_ids: String,
}

impl SelfApiKeyCurrentRow {
    pub(super) fn into_current(self) -> Result<SelfApiKeyCurrent, RepositoryError> {
        Ok(SelfApiKeyCurrent {
            allowed_group_ids: uuid_list(&self.allowed_group_ids)?,
            allowed_channel_ids: uuid_list(&self.allowed_channel_ids)?,
        })
    }
}

pub(super) async fn revoke_own_api_key(
    transaction: &mut Transaction<'static, Sqlite>,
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
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE api_keys SET status='revoked',updated_at=ag_now() \
         WHERE id=? AND user_id=? AND status <> 'revoked' AND deleted_at IS NULL \
         RETURNING updated_at",
    )
    .bind(SqliteUuid(id))
    .bind(SqliteUuid(user_id))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn delete_own_api_key(
    transaction: &mut Transaction<'static, Sqlite>,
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

pub(super) async fn api_key_soft_delete(
    transaction: &mut Transaction<'static, Sqlite>,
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
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "UPDATE api_keys SET status='revoked',secret_value=?,deleted_at=ag_now(), \
                    deleted_by=?,updated_at=ag_now() \
             WHERE id=? AND user_id=? AND updated_at=? \
               AND deleted_at IS NULL AND is_system=0 \
             RETURNING updated_at",
        )
        .bind(&secret)
        .bind(SqliteUuid(deleted_by))
        .bind(SqliteUuid(id))
        .bind(SqliteUuid(owner_id))
        .bind(SqliteTimestamp(expected_updated_at))
        .fetch_optional(&mut **transaction)
        .await?
    } else {
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "UPDATE api_keys SET status='revoked',secret_value=?,deleted_at=ag_now(), \
                    deleted_by=?,updated_at=ag_now() \
             WHERE id=? AND updated_at=? AND deleted_at IS NULL AND is_system=0 \
             RETURNING updated_at",
        )
        .bind(&secret)
        .bind(SqliteUuid(deleted_by))
        .bind(SqliteUuid(id))
        .bind(SqliteTimestamp(expected_updated_at))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

// ---------------------------------------------------------------------------
// Batch updates
// ---------------------------------------------------------------------------

pub(super) async fn update_users_batch(
    transaction: &mut Transaction<'static, Sqlite>,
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
        .map(|balance| balance.operation.clone());
    let balance_amount = input.changes.balance.as_ref().map(|balance| balance.amount);
    let policy_present = input.changes.default_api_key_policy_id.is_some();
    let policy_id = input.changes.default_api_key_policy_id.flatten();
    let mut results = Vec::new();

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
        let current_balance =
            sqlx::query_scalar::<_, SqliteAmount>("SELECT balance_amount FROM users WHERE id=?")
                .bind(SqliteUuid(item.id))
                .fetch_one(&mut **transaction)
                .await?
                .0;
        let next_balance = match (balance_operation.as_deref(), balance_amount) {
            (Some("set"), Some(amount)) => Some(amount),
            (Some("increase"), Some(amount)) => Some(
                current_balance
                    .checked_add(amount)
                    .ok_or(RepositoryError::Validation)?,
            ),
            (Some("decrease"), Some(amount)) => Some(
                current_balance
                    .checked_sub(amount)
                    .ok_or(RepositoryError::Validation)?,
            ),
            _ => None,
        };
        let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
            "UPDATE users SET \
                 status=COALESCE(?,status), \
                 balance_amount=COALESCE(?,balance_amount), \
                 user_group_id=COALESCE(?,user_group_id), \
                 default_api_key_policy_id=CASE WHEN ? THEN ? ELSE default_api_key_policy_id END, \
                 auth_version=auth_version+CASE WHEN ? THEN 1 ELSE 0 END, \
                 updated_at=ag_now() \
             WHERE id=? AND updated_at=? AND deleted_at IS NULL AND is_system=0 \
             RETURNING updated_at",
        )
        .bind(&input.changes.status)
        .bind(next_balance.map(amount_24_8).transpose()?)
        .bind(input.changes.user_group_id.map(SqliteUuid))
        .bind(policy_present)
        .bind(policy_id.map(SqliteUuid))
        .bind(status_changed)
        .bind(SqliteUuid(item.id))
        .bind(SqliteTimestamp(item.updated_at))
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?;
        if status_changed {
            revoke_live_sessions(transaction, item.id).await?;
        }
        results.push(MutationResult {
            id: item.id,
            object_type: "user",
            action: "batch_update",
            before_redacted: before,
            after_redacted: user_audit(transaction, item.id).await?,
            created_secret: None,
            reason: None,
            updated_at: updated_at.0,
            correlation_id: None,
        });
    }
    Ok(results)
}

pub(super) async fn update_channels_batch(
    transaction: &mut Transaction<'static, Sqlite>,
    input: ChannelBatchUpdateInput,
) -> Result<Vec<MutationResult>, RepositoryError> {
    input.validate()?;

    let mut results = Vec::new();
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
        let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
            "UPDATE channel_capabilities SET \
                 enabled=COALESCE(?,enabled), \
                 auto_disable_allowed=COALESCE(?,auto_disable_allowed), \
                 available_models=CASE WHEN ? IS NULL THEN available_models ELSE json_insert(available_models,'$[#]',?) END, \
                 billing_multiplier=COALESCE(?,billing_multiplier), \
                 revision=ag_md5_uuid(hex(randomblob(32))),updated_at=ag_now() \
             WHERE id=? AND updated_at=? AND deleted_at IS NULL \
             RETURNING updated_at",
        )
        .bind(input.changes.enabled)
        .bind(input.changes.auto_disable_allowed)
        .bind(model)
        .bind(model)
        .bind(
            input
                .changes
                .billing_multiplier
                .map(amount_24_12)
                .transpose()?,
        )
        .bind(SqliteUuid(item.id))
        .bind(SqliteTimestamp(item.updated_at))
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
            updated_at: updated_at.0,
            correlation_id: None,
        });
    }
    Ok(results)
}

pub(super) async fn ensure_user_group_exists(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<(), RepositoryError> {
    let exists = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM user_groups WHERE id=? AND deleted_at IS NULL)",
    )
    .bind(SqliteUuid(id))
    .fetch_one(&mut **transaction)
    .await?;
    if exists {
        Ok(())
    } else {
        Err(RepositoryError::Validation)
    }
}

pub(super) async fn ensure_enabled_policy(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<(), RepositoryError> {
    let enabled = sqlx::query_scalar::<_, bool>("SELECT enabled FROM api_key_policies WHERE id=?")
        .bind(SqliteUuid(id))
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Validation)?;
    if enabled {
        Ok(())
    } else {
        Err(RepositoryError::Validation)
    }
}

pub(super) async fn revoke_live_sessions(
    transaction: &mut Transaction<'static, Sqlite>,
    user_id: Uuid,
) -> Result<(), RepositoryError> {
    sqlx::query(
        "UPDATE user_sessions SET revoked_at=ag_now() \
         WHERE user_id=? AND revoked_at IS NULL",
    )
    .bind(SqliteUuid(user_id))
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

// ---------------------------------------------------------------------------
// Administrative mutations
// ---------------------------------------------------------------------------

pub(super) async fn apply_control_plane_mutation(
    transaction: &mut Transaction<'static, Sqlite>,
    mutation: ControlPlaneMutation,
) -> Result<MutationResult, RepositoryError> {
    match mutation {
        ControlPlaneMutation::RegisterPluginArtifact(input) => {
            crate::persistence::plugins::sqlite::register(transaction, input).await
        }
        ControlPlaneMutation::SavePlugin {
            plugin_id,
            input,
            expected_revision,
        } => {
            crate::persistence::plugins::sqlite::save(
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
            crate::persistence::plugins::sqlite::delete_artifact(
                transaction,
                &plugin_id,
                &digest,
                expected_revision,
            )
            .await
        }
        ControlPlaneMutation::CreateUpstreamAccess(input) => {
            crate::persistence::upstream_topology::accesses::sqlite_save(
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
            crate::persistence::upstream_topology::accesses::sqlite_save(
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
            crate::persistence::upstream_topology::rules::sqlite_save(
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
            crate::persistence::upstream_topology::groups::sqlite_save(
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
            crate::persistence::upstream_topology::channels::sqlite_save(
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
            crate::persistence::upstream_topology::capabilities::sqlite_save(
                transaction,
                id,
                &input,
                expected,
            )
            .await
        }
        ControlPlaneMutation::DeleteRoutingGroup { id, expected } => {
            crate::persistence::upstream_topology::groups::sqlite_delete(transaction, id, expected)
                .await
        }
        ControlPlaneMutation::DeleteLogicalChannel { id, expected } => {
            crate::persistence::upstream_topology::channels::sqlite_delete(
                transaction,
                id,
                expected,
            )
            .await
        }
        ControlPlaneMutation::DeleteChannelCapability { id, expected } => {
            crate::persistence::upstream_topology::capabilities::sqlite_delete(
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
            let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
                "INSERT INTO api_keys \
                 (id,user_id,name,secret_value,status,expires_at,permissions, \
                  allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests, \
                  quota_limit_amount) \
                 VALUES (?,?,?,?,'active',?,?,?,?,?,?,?) RETURNING updated_at",
            )
            .bind(SqliteUuid(id))
            .bind(SqliteUuid(input.user_id))
            .bind(&input.name)
            .bind(&secret)
            .bind(input.expires_at.map(SqliteTimestamp))
            .bind(json_text(&input.permissions)?)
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
                updated_at: updated_at.0,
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
        } => api_key_policy_insert(transaction, id, input, false, Some(expected_updated_at)).await,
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
            let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
                "UPDATE api_keys SET name=?,status=?,expires_at=?, \
                        permissions=?,allowed_group_ids=?,allowed_channel_ids=?, \
                        requests_per_minute=?,max_concurrent_requests=?,quota_limit_amount=?, \
                        updated_at=ag_now() \
                 WHERE id=? AND updated_at=? AND deleted_at IS NULL \
                   AND NOT (status='revoked' AND ? <> 'revoked') \
                 RETURNING updated_at",
            )
            .bind(&input.name)
            .bind(&input.status)
            .bind(input.expires_at.map(SqliteTimestamp))
            .bind(json_text(&input.permissions)?)
            .bind(value_to_text(&json!(input.allowed_group_ids))?)
            .bind(value_to_text(&json!(input.allowed_channel_ids))?)
            .bind(input.requests_per_minute)
            .bind(input.max_concurrent_requests)
            .bind(input.quota_limit_amount.map(amount_24_8).transpose()?)
            .bind(SqliteUuid(id))
            .bind(SqliteTimestamp(expected_updated_at))
            .bind(&input.status)
            .fetch_optional(&mut **transaction)
            .await?
            .ok_or(RepositoryError::Conflict)?;
            authorization::sqlite_write(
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
                updated_at: updated_at.0,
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
            let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
                "UPDATE api_keys SET status='revoked',updated_at=ag_now() \
                 WHERE id=? AND status <> 'revoked' AND deleted_at IS NULL \
                 RETURNING updated_at",
            )
            .bind(SqliteUuid(id))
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
                updated_at: updated_at.0,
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
            crate::persistence::sqlite::upstream_credentials::save(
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
            crate::persistence::sqlite::upstream_credentials::save(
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
            crate::persistence::sqlite::upstream_credentials::delete(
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
        } => config_template_insert(transaction, id, input, false, Some(expected_updated_at)).await,
        ControlPlaneMutation::UpdateSystemSettings {
            input,
            expected_updated_at,
        } => system_settings_update(transaction, input, expected_updated_at).await,
    }
}

pub(super) async fn ensure_api_key_owner_exists(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<(), RepositoryError> {
    let exists = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM users \
         WHERE id=? AND deleted_at IS NULL AND is_system=0)",
    )
    .bind(SqliteUuid(id))
    .fetch_one(&mut **transaction)
    .await?;
    if exists {
        Ok(())
    } else {
        Err(RepositoryError::Validation)
    }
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

pub(super) fn default_user_group_id(role: &str) -> Result<Uuid, RepositoryError> {
    match role {
        "user" => Ok(DEFAULT_USER_GROUP_ID),
        "admin" => Ok(DEFAULT_ADMIN_GROUP_ID),
        _ => Err(RepositoryError::Validation),
    }
}

pub(super) async fn user_group_insert(
    transaction: &mut Transaction<'static, Sqlite>,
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
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "INSERT INTO user_groups \
             (id,name,description,default_api_key_policy_id,filter_fast_mode) \
             VALUES (?,?,?,?,?) RETURNING updated_at",
        )
        .bind(SqliteUuid(id))
        .bind(&input.name)
        .bind(&input.description)
        .bind(input.default_api_key_policy_id.map(SqliteUuid))
        .bind(input.filter_fast_mode)
        .fetch_one(&mut **transaction)
        .await?
    } else {
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "UPDATE user_groups SET name=?,description=?,default_api_key_policy_id=?, \
                    filter_fast_mode=?,updated_at=ag_now() \
             WHERE id=? AND updated_at=? AND deleted_at IS NULL RETURNING updated_at",
        )
        .bind(&input.name)
        .bind(&input.description)
        .bind(input.default_api_key_policy_id.map(SqliteUuid))
        .bind(input.filter_fast_mode)
        .bind(SqliteUuid(id))
        .bind(SqliteTimestamp(expected_updated_at.expect("PUT version")))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn replace_user_group_codex_quota_visibility(
    transaction: &mut Transaction<'static, Sqlite>,
    user_group_id: Uuid,
    channel_group_ids: &[Uuid],
) -> Result<(), RepositoryError> {
    let unique_ids = channel_group_ids.iter().copied().collect::<HashSet<_>>();
    if unique_ids.len() != channel_group_ids.len() {
        return Err(RepositoryError::Validation);
    }
    if !channel_group_ids.is_empty() {
        let selected = uuid_array_text(channel_group_ids)?;
        let valid_count = sqlx::query_scalar::<_, i64>(
            "SELECT count(*) FROM routing_groups AS g \
             WHERE EXISTS (SELECT 1 FROM json_each(?) AS allowed \
                           WHERE allowed.value=g.id) \
               AND g.deleted_at IS NULL",
        )
        .bind(&selected)
        .fetch_one(&mut **transaction)
        .await?;
        if valid_count != channel_group_ids.len() as i64 {
            return Err(RepositoryError::Validation);
        }
    }
    sqlx::query("DELETE FROM user_group_codex_quota_visibility WHERE user_group_id=?")
        .bind(SqliteUuid(user_group_id))
        .execute(&mut **transaction)
        .await?;
    for channel_group_id in channel_group_ids {
        sqlx::query(
            "INSERT INTO user_group_codex_quota_visibility (user_group_id,channel_group_id) \
             VALUES (?,?)",
        )
        .bind(SqliteUuid(user_group_id))
        .bind(SqliteUuid(*channel_group_id))
        .execute(&mut **transaction)
        .await?;
    }
    Ok(())
}

pub(super) async fn user_group_soft_delete(
    transaction: &mut Transaction<'static, Sqlite>,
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
        "UPDATE users SET user_group_id=CASE role WHEN 'admin' THEN ? ELSE ? END, \
                updated_at=ag_now() \
         WHERE user_group_id=? AND deleted_at IS NULL AND is_system=0",
    )
    .bind(SqliteUuid(DEFAULT_ADMIN_GROUP_ID))
    .bind(SqliteUuid(DEFAULT_USER_GROUP_ID))
    .bind(SqliteUuid(id))
    .execute(&mut **transaction)
    .await?;
    let disabled_codes = sqlx::query(
        "UPDATE registration_invitation_codes SET enabled=0,updated_at=ag_now() \
         WHERE user_group_id=? AND enabled=1",
    )
    .bind(SqliteUuid(id))
    .execute(&mut **transaction)
    .await?;
    sqlx::query("DELETE FROM user_group_codex_quota_visibility WHERE user_group_id=?")
        .bind(SqliteUuid(id))
        .execute(&mut **transaction)
        .await?;
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE user_groups SET deleted_at=ag_now(),deleted_by=?,updated_at=ag_now() \
         WHERE id=? AND updated_at=? AND deleted_at IS NULL RETURNING updated_at",
    )
    .bind(SqliteUuid(deleted_by))
    .bind(SqliteUuid(id))
    .bind(SqliteTimestamp(expected_updated_at))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn resolve_user_group_id(
    transaction: &mut Transaction<'static, Sqlite>,
    requested: Option<Uuid>,
    role: &str,
) -> Result<Uuid, RepositoryError> {
    let id = requested.unwrap_or(default_user_group_id(role)?);
    ensure_user_group_exists(transaction, id).await?;
    Ok(id)
}

pub(super) async fn user_create(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
    input: UserInput,
) -> Result<MutationResult, RepositoryError> {
    let user_group_id =
        resolve_user_group_id(transaction, input.user_group_id, &input.role).await?;
    if let Some(policy_id) = input.default_api_key_policy_id {
        ensure_enabled_policy(transaction, policy_id).await?;
    }
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "INSERT INTO users \
         (id,email,display_name,role,status,balance_amount,user_group_id,default_api_key_policy_id) \
         VALUES (?,?,?,?,?,?,?,?) RETURNING updated_at",
    )
    .bind(SqliteUuid(id))
    .bind(&input.email)
    .bind(&input.display_name)
    .bind(&input.role)
    .bind(&input.status)
    .bind(amount_24_8(input.balance_amount)?)
    .bind(SqliteUuid(user_group_id))
    .bind(input.default_api_key_policy_id.map(SqliteUuid))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn user_update(
    transaction: &mut Transaction<'static, Sqlite>,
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
        websocket_enabled,
    } = input;
    let email_present = email.is_some();
    let email = email.flatten();
    let policy_present = default_api_key_policy_id.is_some();
    let default_api_key_policy_id = default_api_key_policy_id.flatten();
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE users SET \
             email=CASE WHEN ? THEN ? ELSE email END, \
             display_name=COALESCE(?,display_name), \
             role=COALESCE(?,role), \
             status=COALESCE(?,status), \
             balance_amount=COALESCE(?,balance_amount), \
             user_group_id=COALESCE(?,user_group_id), \
             default_api_key_policy_id=CASE WHEN ? THEN ? ELSE default_api_key_policy_id END, \
             websocket_enabled=COALESCE(?,websocket_enabled), \
             auth_version=auth_version+CASE WHEN ? THEN 1 ELSE 0 END, \
             updated_at=ag_now() \
         WHERE id=? AND updated_at=? AND deleted_at IS NULL RETURNING updated_at",
    )
    .bind(email_present)
    .bind(email)
    .bind(display_name)
    .bind(role)
    .bind(status)
    .bind(balance_amount.map(amount_24_8).transpose()?)
    .bind(resolved_group_id.map(SqliteUuid))
    .bind(policy_present)
    .bind(default_api_key_policy_id.map(SqliteUuid))
    .bind(websocket_enabled)
    .bind(invalidates_sessions)
    .bind(SqliteUuid(id))
    .bind(SqliteTimestamp(expected_updated_at))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    if invalidates_sessions {
        revoke_live_sessions(transaction, id).await?;
    }
    Ok(MutationResult {
        id,
        object_type: "user",
        action: "update",
        before_redacted: before,
        after_redacted: user_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn validate_user_update(
    transaction: &mut Transaction<'static, Sqlite>,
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

pub(super) async fn user_soft_delete(
    transaction: &mut Transaction<'static, Sqlite>,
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
             WHERE role='admin' AND status='active' AND is_system=0 \
               AND deleted_at IS NULL AND id<>?",
        )
        .bind(SqliteUuid(id))
        .fetch_one(&mut **transaction)
        .await?;
        if remaining == 0 {
            return Err(RepositoryError::LastAdministrator);
        }
    }
    let deleted_name = format!("Deleted user {}", id.simple());
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE users SET \
             email=NULL,display_name=?,role='user',status='disabled',password_hash=NULL, \
             password_change_required=0,temporary_password_issued_at=NULL, \
             temporary_password_expires_at=NULL,auth_version=auth_version+1, \
             user_group_id=?,default_api_key_policy_id=NULL,deleted_at=ag_now(),deleted_by=?, \
             updated_at=ag_now() \
         WHERE id=? AND updated_at=? AND deleted_at IS NULL AND is_system=0 \
         RETURNING updated_at",
    )
    .bind(&deleted_name)
    .bind(SqliteUuid(DEFAULT_USER_GROUP_ID))
    .bind(SqliteUuid(deleted_by))
    .bind(SqliteUuid(id))
    .bind(SqliteTimestamp(expected_updated_at))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    revoke_live_sessions(transaction, id).await?;
    sqlx::query(
        "UPDATE user_invitations SET revoked_at=ag_now() \
         WHERE user_id=? AND accepted_at IS NULL AND revoked_at IS NULL",
    )
    .bind(SqliteUuid(id))
    .execute(&mut **transaction)
    .await?;
    sqlx::query(
        "UPDATE api_keys SET status='revoked',secret_value='deleted-api-key-' || id, \
                deleted_at=ag_now(),deleted_by=?,updated_at=ag_now() \
         WHERE user_id=? AND deleted_at IS NULL AND is_system=0",
    )
    .bind(SqliteUuid(deleted_by))
    .bind(SqliteUuid(id))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn api_key_policy_insert(
    transaction: &mut Transaction<'static, Sqlite>,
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
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "INSERT INTO api_key_policies \
             (id,name,allowed_group_ids,allowed_channel_ids,enabled) \
             VALUES (?,?,?,?,?) RETURNING updated_at",
        )
        .bind(SqliteUuid(id))
        .bind(&input.name)
        .bind(value_to_text(&json!(input.allowed_group_ids))?)
        .bind(value_to_text(&json!(input.allowed_channel_ids))?)
        .bind(input.enabled)
        .fetch_one(&mut **transaction)
        .await?
    } else {
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "UPDATE api_key_policies \
             SET name=?,allowed_group_ids=?,allowed_channel_ids=?,enabled=?,updated_at=ag_now() \
             WHERE id=? AND updated_at=? RETURNING updated_at",
        )
        .bind(&input.name)
        .bind(value_to_text(&json!(input.allowed_group_ids))?)
        .bind(value_to_text(&json!(input.allowed_channel_ids))?)
        .bind(input.enabled)
        .bind(SqliteUuid(id))
        .bind(SqliteTimestamp(expected_updated_at.expect("PUT version")))
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::Conflict)?
    };
    authorization::sqlite_write(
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}
