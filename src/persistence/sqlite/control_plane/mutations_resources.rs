use super::*;

pub(super) async fn model_insert(
    transaction: &mut Transaction<'static, Sqlite>,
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
    let advanced_billing =
        serde_json::to_value(input.advanced_billing.unwrap_or_default()).expect("serializes");
    let source_payload_present = input.source_payload.is_some();
    let source_payload = input.source_payload.unwrap_or_else(|| json!({}));
    let before = if create {
        json!({})
    } else {
        model_audit(transaction, id).await?
    };
    if !create && !before["deleted_at"].is_null() {
        return Err(RepositoryError::NotFound);
    }
    let updated_at = if create {
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "INSERT INTO models \
             (id,source_model_id,display_name,provider_name,enabled,currency,price_unit_tokens, \
              input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price, \
              price_effective_at,advanced_billing,source_payload) \
             VALUES (?,?,?,?,?,'USD',?,?,?,?,?,?,?,?) RETURNING updated_at",
        )
        .bind(SqliteUuid(id))
        .bind(&input.source_model_id)
        .bind(&input.display_name)
        .bind(&input.provider_name)
        .bind(input.enabled)
        .bind(input.price_unit_tokens)
        .bind(amount_24_12(input.input_unit_price)?)
        .bind(amount_24_12(input.cached_input_unit_price)?)
        .bind(amount_24_12(input.cache_write_unit_price)?)
        .bind(amount_24_12(input.output_unit_price)?)
        .bind(SqliteTimestamp(input.price_effective_at))
        .bind(value_to_text(&advanced_billing)?)
        .bind(value_to_text(&source_payload)?)
        .fetch_one(&mut **transaction)
        .await?
    } else {
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "UPDATE models SET source_model_id=?,display_name=?,provider_name=?,enabled=?, \
                    currency='USD',price_unit_tokens=?,input_unit_price=?, \
                    cached_input_unit_price=?,cache_write_unit_price=?,output_unit_price=?, \
                    price_effective_at=?, \
                    advanced_billing=CASE WHEN ? THEN ? ELSE advanced_billing END, \
                    source_payload=CASE WHEN ? THEN ? ELSE source_payload END, \
                    updated_at=ag_now() \
             WHERE id=? AND updated_at=? AND deleted_at IS NULL RETURNING updated_at",
        )
        .bind(&input.source_model_id)
        .bind(&input.display_name)
        .bind(&input.provider_name)
        .bind(input.enabled)
        .bind(input.price_unit_tokens)
        .bind(amount_24_12(input.input_unit_price)?)
        .bind(amount_24_12(input.cached_input_unit_price)?)
        .bind(amount_24_12(input.cache_write_unit_price)?)
        .bind(amount_24_12(input.output_unit_price)?)
        .bind(SqliteTimestamp(input.price_effective_at))
        .bind(advanced_billing_present)
        .bind(value_to_text(&advanced_billing)?)
        .bind(source_payload_present)
        .bind(value_to_text(&source_payload)?)
        .bind(SqliteUuid(id))
        .bind(SqliteTimestamp(expected_updated_at.expect("PUT version")))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn model_soft_delete(
    transaction: &mut Transaction<'static, Sqlite>,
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
        "UPDATE model_operation_rules SET enabled=0,updated_at=ag_now() \
         WHERE enabled=1 AND model_routing_profile_id IN ( \
             SELECT id FROM model_routing_profiles WHERE model_id=?)",
    )
    .bind(SqliteUuid(id))
    .execute(&mut **transaction)
    .await?
    .rows_affected();
    // Keep model tombstones from permanently pinning route dependencies.
    sqlx::query(
        "DELETE FROM model_capability_tiers WHERE rule_id IN ( \
         SELECT rule.id FROM model_operation_rules rule \
         JOIN model_routing_profiles profile ON profile.id=rule.model_routing_profile_id \
         WHERE profile.model_id=?)",
    )
    .bind(SqliteUuid(id))
    .execute(&mut **transaction)
    .await?;
    let cleared_scheduled_tests = sqlx::query(
        "UPDATE channel_capabilities SET test_model=NULL,test_pricing_model_id=NULL,updated_at=ag_now(),revision=ag_md5_uuid(hex(randomblob(32))) \
         WHERE test_pricing_model_id=? AND deleted_at IS NULL",
    )
    .bind(SqliteUuid(id))
    .execute(&mut **transaction)
    .await?
    .rows_affected();
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE models SET enabled=0,deleted_at=ag_now(),deleted_by=?,updated_at=ag_now() \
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
        object_type: "model",
        action: "delete",
        before_redacted: before,
        after_redacted: model_audit(transaction, id).await?,
        created_secret: None,
        reason: Some(format!(
            "{disabled_operation_rules} operation rules disabled; \
             {cleared_scheduled_tests} scheduled test references cleared"
        )),
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn import_model(
    transaction: &mut Transaction<'static, Sqlite>,
    input: ModelsDevModel,
    synced_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    if input.source_payload.as_object().is_none() {
        return Err(RepositoryError::Validation);
    }
    let id = Uuid::new_v4();
    let advanced_billing =
        serde_json::to_value(&input.advanced_billing).expect("advanced billing serializes");
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "INSERT INTO models \
         (id,source_model_id,display_name,provider_name,enabled,currency,price_unit_tokens, \
          input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price, \
          price_effective_at,advanced_billing,source_payload,last_synced_at) \
         VALUES (?,?,?,?,1,'USD',1000000,?,?,?,?,?,?,?,?) RETURNING updated_at",
    )
    .bind(SqliteUuid(id))
    .bind(&input.model_id)
    .bind(&input.display_name)
    .bind(&input.provider_name)
    .bind(amount_24_12(input.input_unit_price)?)
    .bind(amount_24_12(input.cached_input_unit_price)?)
    .bind(amount_24_12(input.cache_write_unit_price)?)
    .bind(amount_24_12(input.output_unit_price)?)
    .bind(SqliteTimestamp(synced_at))
    .bind(value_to_text(&advanced_billing)?)
    .bind(value_to_text(&input.source_payload)?)
    .bind(SqliteTimestamp(synced_at))
    .fetch_one(&mut **transaction)
    .await?;
    Ok(MutationResult {
        id,
        object_type: "model",
        action: "import",
        before_redacted: json!({}),
        after_redacted: model_audit(transaction, id).await?,
        created_secret: None,
        reason: None,
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

/// Refreshes catalog-owned price facts, long-context tiers, and any available
/// service tiers or request multipliers for a local source model. Display name,
/// provider label, enabled state, and unmatched local billing rules remain
/// administrator-managed.
pub(super) async fn sync_model_price(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
    input: ModelsDevModel,
    synced_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    if input.source_payload.as_object().is_none() {
        return Err(RepositoryError::Validation);
    }
    let current_advanced_billing: String = sqlx::query_scalar(
        "SELECT advanced_billing FROM models \
         WHERE id=? AND source_model_id=? AND deleted_at IS NULL",
    )
    .bind(SqliteUuid(id))
    .bind(&input.model_id)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    let before = model_audit(transaction, id).await?;
    let advanced_billing = merge_synced_advanced_billing(
        parse_json(&current_advanced_billing)?,
        input.advanced_billing,
    )?;
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE models SET currency='USD',price_unit_tokens=1000000,input_unit_price=?, \
                cached_input_unit_price=?,cache_write_unit_price=?,output_unit_price=?, \
                price_effective_at=?,advanced_billing=?,source_payload=?,last_synced_at=?, \
                updated_at=ag_now() \
         WHERE id=? AND source_model_id=? AND deleted_at IS NULL RETURNING updated_at",
    )
    .bind(amount_24_12(input.input_unit_price)?)
    .bind(amount_24_12(input.cached_input_unit_price)?)
    .bind(amount_24_12(input.cache_write_unit_price)?)
    .bind(amount_24_12(input.output_unit_price)?)
    .bind(SqliteTimestamp(synced_at))
    .bind(value_to_text(&advanced_billing)?)
    .bind(value_to_text(&input.source_payload)?)
    .bind(SqliteTimestamp(synced_at))
    .bind(SqliteUuid(id))
    .bind(&input.model_id)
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
        updated_at: updated_at.0,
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

/// Applies explicitly selected catalog entries. Existing source-model IDs
/// receive a price refresh; absent IDs are imported as new local models.
pub(super) async fn apply_catalog_models(
    transaction: &mut Transaction<'static, Sqlite>,
    inputs: Vec<crate::persistence::SyncedModelInput>,
) -> Result<Vec<MutationResult>, RepositoryError> {
    let synced_at = Utc::now();
    let mut results = Vec::with_capacity(inputs.len());
    for input in inputs {
        let local = sqlx::query_as::<_, (SqliteUuid, SqliteTimestamp)>(
            "SELECT id,updated_at FROM models WHERE source_model_id=? AND deleted_at IS NULL",
        )
        .bind(&input.model.model_id)
        .fetch_optional(&mut **transaction)
        .await?
        .map(|(id, updated_at)| (id.0, updated_at.0));
        let model = input.into_reviewed_model(local)?;
        results.push(match local {
            Some((id, _)) => sync_model_price(transaction, id, model, synced_at).await?,
            None => import_model(transaction, model, synced_at).await?,
        });
    }
    Ok(results)
}

pub(super) async fn channel_recover(
    transaction: &mut Transaction<'static, Sqlite>,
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
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE channel_capabilities SET auto_disabled=0,auto_disable_reason=NULL,auto_disable_at=NULL, \
         revision=ag_md5_uuid(hex(randomblob(32))),updated_at=ag_now() \
         WHERE id=? AND updated_at=? AND auto_disabled=1 AND deleted_at IS NULL \
         RETURNING updated_at",
    )
    .bind(SqliteUuid(id))
    .bind(SqliteTimestamp(expected_updated_at))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn model_routing_profile_insert(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
    input: ModelRuleCreateInput,
) -> Result<MutationResult, RepositoryError> {
    let model_enabled = sqlx::query_scalar::<_, bool>(
        "SELECT enabled FROM models WHERE id=? AND deleted_at IS NULL",
    )
    .bind(SqliteUuid(input.model_id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    if !model_enabled {
        return Err(RepositoryError::Validation);
    }
    let already_exists = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM model_routing_profiles WHERE model_id=?)",
    )
    .bind(SqliteUuid(input.model_id))
    .fetch_one(&mut **transaction)
    .await?;
    if already_exists {
        return Err(RepositoryError::Conflict);
    }
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "INSERT INTO model_routing_profiles (id,model_id) VALUES (?,?) \
         ON CONFLICT (model_id) DO NOTHING RETURNING updated_at",
    )
    .bind(SqliteUuid(id))
    .bind(SqliteUuid(input.model_id))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn proxy_insert(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
    input: ProxyCreateInput,
) -> Result<MutationResult, RepositoryError> {
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "INSERT INTO proxies (id,name,proxy_url,username,password,no_proxy_hosts,enabled) \
         VALUES (?,?,?,?,?,?,?) RETURNING updated_at",
    )
    .bind(SqliteUuid(id))
    .bind(&input.name)
    .bind(&input.proxy_url)
    .bind(&input.username)
    .bind(&input.password)
    .bind(json_text(&input.no_proxy_hosts)?)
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn proxy_update(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
    input: ProxyInput,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    let before = proxy_audit(transaction, id).await?;
    let username_present = input.username.is_some();
    let password_present = input.password.is_some();
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE proxies SET name=?,proxy_url=?, \
                username=CASE WHEN ? THEN ? ELSE username END, \
                password=CASE WHEN ? THEN ? ELSE password END, \
                no_proxy_hosts=?,enabled=?,updated_at=ag_now() \
         WHERE id=? AND updated_at=? RETURNING updated_at",
    )
    .bind(&input.name)
    .bind(&input.proxy_url)
    .bind(username_present)
    .bind(input.username.flatten())
    .bind(password_present)
    .bind(input.password.flatten())
    .bind(json_text(&input.no_proxy_hosts)?)
    .bind(input.enabled)
    .bind(SqliteUuid(id))
    .bind(SqliteTimestamp(expected_updated_at))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn proxy_delete(
    transaction: &mut Transaction<'static, Sqlite>,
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
        "SELECT EXISTS(SELECT 1 FROM upstream_accesses WHERE proxy_id=?) \
             OR EXISTS(SELECT 1 FROM codex_oauth_credentials WHERE proxy_id=?) \
             OR EXISTS(SELECT 1 FROM codex_oauth_flows WHERE proxy_id=?)",
    )
    .bind(SqliteUuid(id))
    .bind(SqliteUuid(id))
    .bind(SqliteUuid(id))
    .fetch_one(&mut **transaction)
    .await?;
    if in_use {
        return Err(RepositoryError::ProxyInUse);
    }
    let deleted = sqlx::query("DELETE FROM proxies WHERE id=? AND updated_at=?")
        .bind(SqliteUuid(id))
        .bind(SqliteTimestamp(expected_updated_at))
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
    transaction: &mut Transaction<'static, Sqlite>,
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
    let document = input.document.unwrap_or_else(|| json!({}));
    let before = if create {
        json!({})
    } else {
        config_template_audit(transaction, id).await?
    };
    let updated_at = if create {
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "INSERT INTO config_templates (id,name,description,document,enabled) \
             VALUES (?,?,?,?,?) RETURNING updated_at",
        )
        .bind(SqliteUuid(id))
        .bind(&input.name)
        .bind(&input.description)
        .bind(value_to_text(&document)?)
        .bind(input.enabled)
        .fetch_one(&mut **transaction)
        .await?
    } else {
        sqlx::query_scalar::<_, SqliteTimestamp>(
            "UPDATE config_templates SET name=?,description=?, \
                    document=CASE WHEN ? THEN ? ELSE document END,enabled=?,updated_at=ag_now() \
             WHERE id=? AND updated_at=? RETURNING updated_at",
        )
        .bind(&input.name)
        .bind(&input.description)
        .bind(document_present)
        .bind(value_to_text(&document)?)
        .bind(input.enabled)
        .bind(SqliteUuid(id))
        .bind(SqliteTimestamp(expected_updated_at.expect("PUT version")))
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
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn system_settings_update(
    transaction: &mut Transaction<'static, Sqlite>,
    input: SystemSettingsInput,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    validate_system_settings_input(&input)?;
    let value = serde_json::to_value(&input).expect("system settings serialize");
    let before = system_settings_audit(transaction).await?;
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE system_settings SET value=?,updated_at=ag_now() \
         WHERE setting_key=? AND updated_at=? RETURNING updated_at",
    )
    .bind(value_to_text(&value)?)
    .bind(FORWARDING_SETTINGS_KEY)
    .bind(SqliteTimestamp(expected_updated_at))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::Conflict)?;
    Ok(MutationResult {
        id: forwarding_settings_object_id(),
        object_type: "system_settings",
        action: "update",
        before_redacted: before,
        after_redacted: system_settings_audit(transaction).await?,
        created_secret: None,
        reason: None,
        updated_at: updated_at.0,
        correlation_id: None,
    })
}

pub(super) async fn system_settings_audit(
    transaction: &mut Transaction<'static, Sqlite>,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_as::<_, SystemSettingsRow>(
        "SELECT setting_key,value,updated_at FROM system_settings WHERE setting_key=?",
    )
    .bind(FORWARDING_SETTINGS_KEY)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(system_settings_audit_value(&row.into_record()?.value))
}

pub(super) async fn system_settings_input_for_update(
    transaction: &mut Transaction<'static, Sqlite>,
) -> Result<SystemSettingsInput, RepositoryError> {
    let row = sqlx::query_as::<_, SystemSettingsRow>(
        "SELECT setting_key,value,updated_at FROM system_settings WHERE setting_key=?",
    )
    .bind(FORWARDING_SETTINGS_KEY)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    let settings: SystemSettingsInput = serde_json::from_value(row.into_record()?.value)
        .map_err(|_| RepositoryError::Validation)?;
    validate_system_settings_input(&settings)?;
    Ok(settings)
}

pub(super) fn forwarding_settings_object_id() -> Uuid {
    Uuid::from_u128(0x6ed3_d02b_bda1_4d85_85b9_3f9d_7362_5001)
}

pub(super) fn automatic_disable_matches(
    settings: &SystemSettingsInput,
    trigger: &AutomaticDisableTrigger,
) -> bool {
    if !settings.automatic_disable.enabled {
        return false;
    }
    match trigger {
        AutomaticDisableTrigger::HttpStatus(status) => settings
            .automatic_disable
            .error_status_codes
            .contains(status),
        AutomaticDisableTrigger::ErrorMessageKeyword(keyword) => settings
            .automatic_disable
            .error_message_keywords
            .iter()
            .any(|candidate| candidate.trim().to_lowercase() == keyword.to_lowercase()),
    }
}

pub(super) fn automatic_disable_reason(trigger: &AutomaticDisableTrigger) -> String {
    match trigger {
        AutomaticDisableTrigger::HttpStatus(status) => {
            format!("automatic disable: upstream HTTP status {status}")
        }
        AutomaticDisableTrigger::ErrorMessageKeyword(keyword) => {
            format!("automatic disable: configured error keyword `{keyword}`")
        }
    }
}

pub(super) async fn automatically_disable_channel(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
    trigger: &AutomaticDisableTrigger,
) -> Result<Option<MutationResult>, RepositoryError> {
    let settings = system_settings_input_for_update(transaction).await?;
    if !automatic_disable_matches(&settings, trigger) {
        return Ok(None);
    }
    let before = capability_audit(transaction, id).await?;
    if !before["deleted_at"].is_null()
        || before["enabled"].as_bool() != Some(true)
        || before["auto_disable_allowed"].as_bool() != Some(true)
        || before["auto_disabled"].as_bool() == Some(true)
    {
        return Ok(None);
    }
    let reason = automatic_disable_reason(trigger);
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE channel_capabilities SET auto_disabled=1,auto_disable_reason=?,auto_disable_at=ag_now(), \
         revision=ag_md5_uuid(hex(randomblob(32))),updated_at=ag_now() \
         WHERE id=? AND deleted_at IS NULL RETURNING updated_at",
    )
    .bind(&reason)
    .bind(SqliteUuid(id))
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
        updated_at: updated_at.0,
        correlation_id: None,
    }))
}

pub(super) async fn automatically_recover_channel(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Option<MutationResult>, RepositoryError> {
    let settings = system_settings_input_for_update(transaction).await?;
    if !settings.scheduled_testing.auto_recover {
        return Ok(None);
    }
    let before = capability_audit(transaction, id).await?;
    if !before["deleted_at"].is_null()
        || before["enabled"].as_bool() != Some(true)
        || before["auto_disabled"].as_bool() != Some(true)
    {
        return Ok(None);
    }
    let reason = "scheduled test succeeded".to_owned();
    let updated_at = sqlx::query_scalar::<_, SqliteTimestamp>(
        "UPDATE channel_capabilities SET auto_disabled=0,auto_disable_reason=NULL,auto_disable_at=NULL, \
         revision=ag_md5_uuid(hex(randomblob(32))),updated_at=ag_now() \
         WHERE id=? AND deleted_at IS NULL RETURNING updated_at",
    )
    .bind(SqliteUuid(id))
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
        updated_at: updated_at.0,
        correlation_id: None,
    }))
}

pub(super) async fn capability_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<Value, RepositoryError> {
    let row = sqlx::query_scalar::<_, String>(
        "SELECT json_object( \
             'id',id,'channel_id',channel_id,'operation',operation, \
             'enabled',json(CASE enabled WHEN 1 THEN 'true' ELSE 'false' END), \
             'available_models',json(available_models),'request_compression',request_compression, \
             'test_model',test_model,'test_pricing_model_id',test_pricing_model_id, \
             'auto_disabled',json(CASE auto_disabled WHEN 1 THEN 'true' ELSE 'false' END), \
             'auto_disable_reason',auto_disable_reason,'auto_disable_at',auto_disable_at, \
             'auto_disable_allowed',json(CASE auto_disable_allowed WHEN 1 THEN 'true' ELSE 'false' END), \
             'status_statistics_enabled',json(CASE status_statistics_enabled WHEN 1 THEN 'true' ELSE 'false' END), \
             'config_template_id',config_template_id, \
             'billing_multiplier',json(billing_multiplier),'revision',revision, \
             'created_at',created_at,'updated_at',updated_at,'deleted_at',deleted_at) \
         FROM channel_capabilities WHERE id=?",
    )
    .bind(SqliteUuid(id))
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    serde_json::from_str(&row).map_err(|_| RepositoryError::Validation)
}

// ---------------------------------------------------------------------------
// Bootstrap initialization
// ---------------------------------------------------------------------------

impl SqliteControlPlaneRepository {
    /// Ensures the hidden, administrator-owned identity used solely by periodic
    /// upstream test request logs. Its API key secret is generated at first
    /// startup and never returned through a management API.
    pub async fn ensure_system_probe_identity(
        &self,
    ) -> Result<SystemProbeIdentity, RepositoryError> {
        let mut transaction = self.write().await?;
        let user_created = sqlx::query_scalar::<_, bool>(
            "INSERT INTO users \
             (id,email,display_name,role,status,balance_amount,user_group_id,is_system) \
             VALUES (?,NULL,?,'admin','active',0,?,1) \
             ON CONFLICT DO NOTHING RETURNING 1",
        )
        .bind(SqliteUuid(SYSTEM_PROBE_USER_ID))
        .bind(SYSTEM_PROBE_DISPLAY_NAME)
        .bind(SqliteUuid(DEFAULT_ADMIN_GROUP_ID))
        .fetch_optional(&mut *transaction)
        .await?
        .is_some();
        let key_created = sqlx::query_scalar::<_, i64>(
            "INSERT INTO api_keys \
             (id,user_id,name,secret_value,status,permissions, \
              allowed_group_ids,allowed_channel_ids,is_system) \
             VALUES (?,?,?,?,'active',?,'[]','[]',1) \
             ON CONFLICT DO NOTHING RETURNING 1",
        )
        .bind(SqliteUuid(SYSTEM_PROBE_API_KEY_ID))
        .bind(SqliteUuid(SYSTEM_PROBE_USER_ID))
        .bind(SYSTEM_PROBE_API_KEY_NAME)
        .bind(generate_api_key_secret())
        .bind(json_text(&["proxy", "models.read"])?)
        .fetch_optional(&mut *transaction)
        .await?
        .is_some();
        let valid = sqlx::query_scalar::<_, bool>(
            "SELECT EXISTS( \
                 SELECT 1 FROM api_keys AS key \
                 JOIN users AS user_account ON user_account.id=key.user_id \
                 WHERE key.id=? AND key.user_id=? AND key.is_system=1 \
                   AND key.deleted_at IS NULL AND user_account.is_system=1 \
                   AND user_account.status='active' AND user_account.role='admin' \
                   AND user_account.deleted_at IS NULL)",
        )
        .bind(SqliteUuid(SYSTEM_PROBE_API_KEY_ID))
        .bind(SqliteUuid(SYSTEM_PROBE_USER_ID))
        .fetch_one(&mut *transaction)
        .await?;
        if !valid {
            return Err(RepositoryError::Validation);
        }
        if user_created || key_created {
            sqlx::query(
                "INSERT INTO audit_logs \
                 (id,actor_type,action,object_type,object_id,before_redacted,after_redacted) \
                 VALUES (?,'system','initialize','system_probe_identity',?,'{}',?)",
            )
            .bind(SqliteUuid(Uuid::new_v4()))
            .bind(SqliteUuid(SYSTEM_PROBE_API_KEY_ID))
            .bind(value_to_text(&json!({
                "user_id": SYSTEM_PROBE_USER_ID,
                "api_key_id": SYSTEM_PROBE_API_KEY_ID,
            }))?)
            .execute(&mut *transaction)
            .await?;
        }
        transaction.commit().await?;
        Ok(SystemProbeIdentity {
            user_id: SYSTEM_PROBE_USER_ID,
            api_key_id: SYSTEM_PROBE_API_KEY_ID,
        })
    }

    /// Inserts the first database-backed system policy using the defaults defined in code.
    /// Existing rows are never overwritten.
    pub async fn ensure_system_settings(
        &self,
        input: SystemSettingsInput,
    ) -> Result<(), RepositoryError> {
        validate_system_settings_input(&input)?;
        let value = serde_json::to_value(&input).expect("system settings serialize");
        let mut transaction = self.write().await?;
        let inserted = sqlx::query_scalar::<_, SqliteTimestamp>(
            "INSERT INTO system_settings (setting_key,value) VALUES (?,?) \
             ON CONFLICT (setting_key) DO NOTHING RETURNING updated_at",
        )
        .bind(FORWARDING_SETTINGS_KEY)
        .bind(value_to_text(&value)?)
        .fetch_optional(&mut *transaction)
        .await?;
        if inserted.is_some() {
            sqlx::query(
                "INSERT INTO audit_logs \
                 (id,actor_type,action,object_type,object_id,before_redacted,after_redacted) \
                 VALUES (?,'system','initialize','system_settings',?,'{}',?)",
            )
            .bind(SqliteUuid(Uuid::new_v4()))
            .bind(SqliteUuid(forwarding_settings_object_id()))
            .bind(value_to_text(&system_settings_audit_value(&value))?)
            .execute(&mut *transaction)
            .await?;
        }
        transaction.commit().await?;
        Ok(())
    }
}
