use super::*;

pub(super) struct CompiledRules {
    pub(super) model_rules: HashMap<ModelRouteKey, Arc<CompiledModelRule>>,
    pub(super) routes_by_channel_slot: Vec<Vec<usize>>,
}

#[allow(clippy::too_many_arguments)] // immutable route compilation consumes prebuilt indexes
pub(super) fn compile_rules(
    records: Vec<ModelRuleRecord>,
    models_by_id: &HashMap<Uuid, ModelRecord>,
    all_groups: &HashMap<Uuid, ChannelGroupRecord>,
    all_channels: &HashMap<Uuid, ChannelRecord>,
    channel_slots: &HashMap<Uuid, usize>,
    channels: &HashMap<Uuid, Arc<CompiledChannel>>,
) -> Result<CompiledRules, ConfigError> {
    let mut result = HashMap::new();
    let mut routes_by_channel_slot = vec![Vec::new(); channel_slots.len()];
    let mut ids = HashSet::new();
    for record in records {
        if !ids.insert(record.id) {
            return Err(dup("model rule id"));
        }
        validate_rule(&record)?;
        validate_rule_references(&record, all_groups, all_channels)?;
        if !record.enabled {
            continue;
        }
        if !record.model_enabled {
            continue;
        }
        let format = parse_format(&record.api_format)?;
        let operation = record.api_operation;
        if operation.api_format() != format {
            return Err(ConfigError::Compile(
                "model rule api_operation does not match its api_format".into(),
            ));
        }
        let mut unavailable_candidates = HashMap::<Uuid, Uuid>::new();
        let mut target_candidates = HashSet::new();
        let mut model_capable_candidates = HashSet::new();
        let mut target_candidate_count = 0_usize;
        let mut model_capable_candidate_count = 0_usize;
        let mut tier_channels: HashMap<i32, Vec<CompiledCandidate>> = HashMap::new();
        let mut tier_strategies = HashMap::new();
        let mut candidate_slots = HashMap::<(Uuid, String), usize>::new();
        for tier in &record.routing_tiers {
            let strategy = parse_strategy(&tier.selection_strategy)?;
            tier_strategies.insert(tier.priority, strategy);
            for candidate in &tier.candidates {
                let channel = all_channels.get(&candidate.channel_id).ok_or_else(|| {
                    ConfigError::Compile("enabled model rule references a missing channel".into())
                })?;
                let group = all_groups.get(&channel.channel_group_id).ok_or_else(|| {
                    ConfigError::Compile(
                        "enabled model rule channel belongs to a missing channel group".into(),
                    )
                })?;
                target_candidate_count = target_candidate_count.saturating_add(1);
                target_candidates.insert(candidate.channel_id);
                if !channel.available_models.contains(&candidate.upstream_model) {
                    continue;
                }
                model_capable_candidate_count = model_capable_candidate_count.saturating_add(1);
                validate_effective_channel_prices(&record, channel.billing_multiplier)?;
                model_capable_candidates.insert(candidate.channel_id);
                if group.enabled && channel.enabled && !channel.auto_disabled {
                    let compiled = channels.get(&candidate.channel_id).ok_or_else(|| {
                        ConfigError::Compile("eligible route channel was not compiled".into())
                    })?;
                    let candidate_key = (candidate.channel_id, candidate.upstream_model.clone());
                    let next_candidate_slot = candidate_slots.len();
                    let candidate_slot = *candidate_slots
                        .entry(candidate_key)
                        .or_insert(next_candidate_slot);
                    tier_channels
                        .entry(tier.priority)
                        .or_default()
                        .push(CompiledCandidate::new(
                            candidate_slot,
                            channel_slots[&candidate.channel_id],
                            Arc::clone(compiled),
                            Arc::from(candidate.upstream_model.as_str()),
                            candidate.weight,
                        ));
                } else {
                    unavailable_candidates.insert(candidate.channel_id, channel.channel_group_id);
                }
            }
        }
        let mut priorities = tier_channels.keys().copied().collect::<Vec<_>>();
        priorities.sort_unstable();
        let mut tiers = Vec::with_capacity(priorities.len());
        for priority in priorities {
            let mut tier_candidates = tier_channels
                .remove(&priority)
                .expect("priority was collected");
            tier_candidates.sort_unstable_by(|left, right| {
                left.channel()
                    .id()
                    .cmp(&right.channel().id())
                    .then_with(|| left.upstream_model().cmp(right.upstream_model()))
            });
            let strategy = tier_strategies[&priority];
            let mut aggregate_weight = 0_i64;
            for candidate in &tier_candidates {
                aggregate_weight = aggregate_weight
                    .checked_add(i64::from(candidate.weight()))
                    .ok_or_else(|| {
                        ConfigError::Compile(
                            "route tier aggregate candidate weight overflowed".into(),
                        )
                    })?;
            }
            if aggregate_weight <= 0 {
                return Err(ConfigError::Compile(
                    "route tier aggregate candidate weight must be positive".into(),
                ));
            }
            tiers.push(CompiledRouteTier::new(
                priority,
                strategy,
                Arc::from(tier_candidates),
            ));
        }
        let mut unavailable_candidates = unavailable_candidates
            .into_iter()
            .map(|(channel_id, group_id)| {
                crate::domain::CompiledUnavailableRouteCandidate::new(channel_id, group_id)
            })
            .collect::<Vec<_>>();
        unavailable_candidates
            .sort_unstable_by_key(crate::domain::CompiledUnavailableRouteCandidate::channel_id);
        let mut target_candidate_slots =
            vec![0_u64; channel_slots.len().div_ceil(u64::BITS as usize)];
        for channel_id in &target_candidates {
            let slot = channel_slots[channel_id];
            target_candidate_slots[slot / u64::BITS as usize] |=
                1_u64 << (slot % u64::BITS as usize);
        }
        let mut model_capable_candidate_slots =
            vec![0_u64; channel_slots.len().div_ceil(u64::BITS as usize)];
        for channel_id in &model_capable_candidates {
            let slot = channel_slots[channel_id];
            model_capable_candidate_slots[slot / u64::BITS as usize] |=
                1_u64 << (slot % u64::BITS as usize);
        }
        let key = ModelRouteKey::new(operation, Arc::<str>::from(record.client_model.as_str()));
        let route_slot = result.len();
        let authorization_candidates = if model_capable_candidates.is_empty() {
            &target_candidates
        } else {
            &model_capable_candidates
        };
        for channel_id in authorization_candidates {
            routes_by_channel_slot[channel_slots[channel_id]].push(route_slot);
        }
        let price_snapshot = compile_model_price_snapshot(&record)?;
        let advanced_billing = compile_advanced_billing(&record)?;
        let display_name = models_by_id
            .get(&record.model_id)
            .map(|model| model.display_name.as_str())
            .filter(|name| !name.trim().is_empty())
            .unwrap_or(&record.client_model);
        let rule = Arc::new(CompiledModelRule::new_with_unavailable_candidates(
            route_slot,
            record.id,
            record.model_id,
            Arc::from(record.client_model.as_str()),
            Arc::from(display_name),
            operation,
            price_snapshot,
            advanced_billing,
            Arc::from(tiers),
            Arc::from(unavailable_candidates),
            Arc::from(target_candidate_slots),
            Arc::from(model_capable_candidate_slots),
            target_candidate_count,
            model_capable_candidate_count,
        ));
        if result.insert(key, rule).is_some() {
            return Err(ConfigError::Compile(
                "duplicate enabled model rule for the same client model and API format".into(),
            ));
        }
    }
    Ok(CompiledRules {
        model_rules: result,
        routes_by_channel_slot,
    })
}

pub(super) fn validate_effective_channel_prices(
    record: &ModelRuleRecord,
    billing_multiplier: rust_decimal::Decimal,
) -> Result<(), ConfigError> {
    let max_persisted_unit_price =
        rust_decimal::Decimal::from_i128_with_scale(999_999_999_999_999_999_999_999, 12);
    let advanced_billing = compile_advanced_billing(record)?;
    let maximum_multiplier =
        maximum_effective_billing_multiplier(&advanced_billing, billing_multiplier).ok_or_else(
            || {
                ConfigError::Compile(
                    "advanced billing multiplier overflows the effective model price".into(),
                )
            },
        )?;
    for price in advanced_billing.price_candidates(
        record.input_unit_price,
        record.cached_input_unit_price,
        record.cache_write_unit_price,
        record.output_unit_price,
    ) {
        let Some(effective) = price.checked_mul(maximum_multiplier) else {
            return Err(ConfigError::Compile(
                "advanced billing multiplier overflows the effective model price".into(),
            ));
        };
        if effective.round_dp(12) > max_persisted_unit_price {
            return Err(ConfigError::Compile(
                "effective channel model price exceeds request-log precision".into(),
            ));
        }
    }
    Ok(())
}

pub(super) fn maximum_effective_billing_multiplier(
    advanced_billing: &crate::domain::CompiledAdvancedBilling,
    channel_multiplier: rust_decimal::Decimal,
) -> Option<rust_decimal::Decimal> {
    channel_multiplier
        .checked_mul(advanced_billing.maximum_request_multiplier())
        .and_then(|multiplier| {
            multiplier.checked_mul(advanced_billing.maximum_service_tier_multiplier())
        })
        .and_then(|multiplier| multiplier.checked_mul(advanced_billing.maximum_time_multiplier()))
}

pub(super) fn compile_advanced_billing(
    record: &ModelRuleRecord,
) -> Result<crate::domain::CompiledAdvancedBilling, ConfigError> {
    let advanced_billing =
        serde_json::from_value::<AdvancedBilling>(record.advanced_billing.clone())
            .map_err(|_| ConfigError::Compile("invalid advanced billing configuration".into()))?;
    crate::domain::CompiledAdvancedBilling::compile(advanced_billing)
        .map_err(|err| ConfigError::Compile(err.to_string()))
}
pub(super) fn compile_model_price_snapshot(
    record: &ModelRuleRecord,
) -> Result<ModelPriceSnapshot, ConfigError> {
    if record.model_currency != "USD"
        || record.price_unit_tokens <= 0
        || [
            record.input_unit_price,
            record.cached_input_unit_price,
            record.cache_write_unit_price,
            record.output_unit_price,
        ]
        .into_iter()
        .any(|price| price.is_sign_negative())
    {
        return Err(ConfigError::Compile(
            "model protocol rule references invalid price metadata".into(),
        ));
    }
    Ok(ModelPriceSnapshot::new(
        Arc::from(record.model_currency.as_str()),
        record.price_unit_tokens,
        record.price_effective_at,
        record.input_unit_price,
        record.cached_input_unit_price,
        record.cache_write_unit_price,
        record.output_unit_price,
    ))
}
pub(super) fn validate_rule_references(
    record: &ModelRuleRecord,
    groups: &HashMap<Uuid, ChannelGroupRecord>,
    channels: &HashMap<Uuid, ChannelRecord>,
) -> Result<(), ConfigError> {
    for tier in &record.routing_tiers {
        for candidate in &tier.candidates {
            let channel = channels.get(&candidate.channel_id).ok_or_else(|| {
                ConfigError::Compile("model rule references a missing channel".into())
            })?;
            if !groups.contains_key(&channel.channel_group_id) {
                return Err(ConfigError::Compile(
                    "model rule channel belongs to a missing channel group".into(),
                ));
            }
            if channel.api_operation != record.api_operation {
                return Err(ConfigError::Compile(
                    "model rule references a channel for a different operation".into(),
                ));
            }
        }
    }
    Ok(())
}

pub(super) fn compiled_channel_identity(record: &ChannelRecord) -> ChannelIdentity {
    ChannelIdentity {
        logical_channel_id: record.logical_channel_id,
        access_id: record.access_id,
        api_operation: record.api_operation,
        credential_id: record.credential.map(|credential| credential.id),
        credential_revision: record.credential.map(|credential| credential.revision),
        binding_revision: record.credential_binding_revision,
        access_revision: record.access_revision,
        capability_revision: record.capability_revision,
    }
}

pub(super) fn parse_strategy(value: &str) -> Result<SelectionStrategy, ConfigError> {
    SelectionStrategy::parse(value)
        .ok_or_else(|| ConfigError::Compile("unsupported route tier selection strategy".into()))
}
pub(super) fn validate_channel(
    record: &ChannelRecord,
    groups: &HashMap<Uuid, ChannelGroupRecord>,
) -> Result<(), ConfigError> {
    require("channel name", &record.name)?;
    if !groups.contains_key(&record.channel_group_id) {
        return Err(ConfigError::Compile(
            "channel references a missing group".into(),
        ));
    }
    if record.logical_channel_id.is_nil() || record.access_id.is_nil() {
        return Err(ConfigError::Compile(
            "capability is missing its logical channel or access identity".into(),
        ));
    }
    let format = record.api_operation.api_format();
    compile_document(&record.override_document, format)
        .map_err(transform_error("channel override document"))?;
    compile_timeouts(
        record.connect_timeout_ms,
        record.response_header_timeout_ms,
        record.stream_idle_timeout_ms,
    )?;
    if record.billing_multiplier.is_sign_negative() {
        return Err(ConfigError::Compile(
            "channel billing multiplier must be non-negative".into(),
        ));
    }
    if !matches!(
        record.upstream_auth_kind.as_str(),
        "none" | "bearer" | "header" | "host_oauth"
    ) {
        return Err(ConfigError::Compile(
            "unsupported upstream auth kind".into(),
        ));
    }
    crate::domain::CapabilitySettings {
        operation: record.api_operation,
        enabled: record.enabled,
        available_models: record.available_models.clone(),
        request_compression: record.request_compression,
        test_model: record.test_model.clone(),
        test_pricing_model_id: record.test_pricing_model_id,
        auto_disable_allowed: record.auto_disable_allowed,
    }
    .validate(record.connector_kind)
    .map_err(|error| ConfigError::Compile(error.to_string()))?;
    if record.upstream_auth_kind == "host_oauth"
        && (!matches!(record.connector_kind, ConnectorKind::Plugin(_))
            || record.credential.is_none())
    {
        return Err(ConfigError::Compile(
            "invalid host-managed OAuth channel configuration".into(),
        ));
    }
    if record.connector_kind == ConnectorKind::CodexOauth
        && (record.upstream_auth_kind != "none"
            || record.upstream_auth_header_name.is_some()
            || record.upstream_api_key.is_some())
    {
        return Err(ConfigError::Compile(
            "invalid Codex OAuth managed channel configuration".into(),
        ));
    }
    if record.enabled {
        parse_url(&record.base_url)?;
        compile_auth(record)?;
    }
    Ok(())
}
pub(super) fn validate_channel_resources(
    record: &ChannelRecord,
    proxies: &HashMap<Uuid, Arc<CompiledProxy>>,
    templates: &HashMap<Uuid, Arc<CompiledConfigTemplate>>,
) -> Result<(), ConfigError> {
    let format = record.api_operation.api_format();
    if record.proxy_id.is_some_and(|id| !proxies.contains_key(&id)) {
        return Err(ConfigError::Compile(
            "channel references a missing or disabled proxy".into(),
        ));
    }
    if let Some(template_id) = record.config_template_id {
        let template = templates.get(&template_id).ok_or_else(|| {
            ConfigError::Compile("channel references a missing or disabled template".into())
        })?;
        if template
            .api_format()
            .is_some_and(|template_format| template_format != format)
        {
            return Err(ConfigError::Compile(
                "channel references a cross-format template".into(),
            ));
        }
    }
    Ok(())
}
pub(super) fn validate_key(
    record: &ApiKeyRecord,
    groups: &HashMap<Uuid, ChannelGroupRecord>,
    channels: &HashMap<Uuid, ChannelRecord>,
) -> Result<(), ConfigError> {
    require("API key secret", &record.secret_value)?;
    if !matches!(
        record.status.as_str(),
        "active" | "disabled" | "revoked" | "expired"
    ) || !matches!(
        record.user_status.as_str(),
        "active" | "suspended" | "disabled"
    ) {
        return Err(ConfigError::Compile(
            "invalid API key or user status".into(),
        ));
    }
    if record.permissions.is_empty() {
        return Err(ConfigError::Compile(
            "API key must grant permissions".into(),
        ));
    }
    unique(&record.permissions, "API key permissions")?;
    for permission in &record.permissions {
        parse_permission(permission)?;
    }
    unique(&record.allowed_group_ids, "API key allowed_group_ids")?;
    unique(&record.allowed_channel_ids, "API key allowed_channel_ids")?;
    for id in &record.allowed_group_ids {
        if !groups.contains_key(id) {
            return Err(ConfigError::Compile(
                "API key references a missing group".into(),
            ));
        }
    }
    for id in &record.allowed_channel_ids {
        if !channels.contains_key(id) {
            return Err(ConfigError::Compile(
                "API key references a missing channel".into(),
            ));
        }
    }
    positive_policy(record.requests_per_minute, "requests_per_minute")?;
    positive_policy(record.max_concurrent_requests, "max_concurrent_requests")?;
    if record
        .quota_limit_amount
        .is_some_and(|amount| amount.is_sign_negative())
        || record.quota_used_amount.is_sign_negative()
    {
        return Err(ConfigError::Compile(
            "API key quota amounts must be non-negative".into(),
        ));
    }
    Ok(())
}
pub(super) fn positive_policy(value: Option<i32>, name: &str) -> Result<Option<u32>, ConfigError> {
    value
        .map(|value| {
            u32::try_from(value)
                .ok()
                .filter(|value| *value > 0)
                .ok_or_else(|| {
                    ConfigError::Compile(format!("API key {name} must be positive when configured"))
                })
        })
        .transpose()
}
pub(super) fn validate_rule(record: &ModelRuleRecord) -> Result<(), ConfigError> {
    require("model rule client_model", &record.client_model)?;
    parse_format(&record.api_format)?;
    if record.routing_tiers.is_empty() {
        return if record.enabled {
            Err(ConfigError::Compile(
                "enabled model protocol rule must select at least one candidate".into(),
            ))
        } else {
            Ok(())
        };
    }
    let mut priorities = HashSet::with_capacity(record.routing_tiers.len());
    for tier in &record.routing_tiers {
        if tier.priority < 0
            || !priorities.insert(tier.priority)
            || SelectionStrategy::parse(&tier.selection_strategy).is_none()
            || tier.candidates.is_empty()
        {
            return Err(ConfigError::Compile(
                "model rule has invalid routing tier metadata".into(),
            ));
        }
        let mut candidates = HashSet::with_capacity(tier.candidates.len());
        for candidate in &tier.candidates {
            if candidate.weight <= 0
                || candidate.upstream_model.trim().is_empty()
                || candidate.upstream_model.chars().count() > 300
                || !candidates.insert((candidate.channel_id, candidate.upstream_model.as_str()))
            {
                return Err(ConfigError::Compile(
                    "model rule has duplicate candidates or invalid route metadata".into(),
                ));
            }
        }
    }
    Ok(())
}
pub(super) fn compile_auth(channel: &ChannelRecord) -> Result<UpstreamAuth, ConfigError> {
    UpstreamAuth::compile(
        if channel.upstream_auth_kind == "host_oauth" {
            "none"
        } else {
            &channel.upstream_auth_kind
        },
        channel.upstream_auth_header_name.as_deref(),
        channel.upstream_api_key.as_deref(),
    )
    .map_err(|error| ConfigError::Compile(error.to_string()))
}
pub(super) fn parse_format(value: &str) -> Result<ApiFormat, ConfigError> {
    ApiFormat::parse(value).ok_or_else(|| ConfigError::Compile("unsupported API format".into()))
}
pub(super) fn parse_permission(value: &str) -> Result<ApiKeyPermission, ConfigError> {
    match value {
        "proxy" => Ok(ApiKeyPermission::Proxy),
        "models.read" => Ok(ApiKeyPermission::ModelsRead),
        _ => Err(ConfigError::Compile(
            "unsupported API key permission".into(),
        )),
    }
}
pub(super) fn parse_url(value: &str) -> Result<Url, ConfigError> {
    let url = Url::parse(value)
        .map_err(|_| ConfigError::Compile("channel has an invalid base URL".into()))?;
    if !matches!(url.scheme(), "http" | "https")
        || url.host().is_none()
        || url.query().is_some()
        || url.fragment().is_some()
        || !url.username().is_empty()
        || url.password().is_some()
    {
        return Err(ConfigError::Compile(
            "channel base URL must be an http(s) URL without credentials, query, or fragment"
                .into(),
        ));
    }
    Ok(url)
}
pub(super) fn require(field: &str, value: &str) -> Result<(), ConfigError> {
    if value.trim().is_empty() {
        Err(ConfigError::Compile(format!("{field} must not be blank")))
    } else {
        Ok(())
    }
}
pub(super) fn invalid_no_proxy_host() -> ConfigError {
    ConfigError::Compile("proxy no_proxy host pattern is invalid".into())
}
pub(super) fn unique<T: Eq + std::hash::Hash>(items: &[T], field: &str) -> Result<(), ConfigError> {
    if items.iter().collect::<HashSet<_>>().len() != items.len() {
        Err(ConfigError::Compile(format!("duplicate {field} item")))
    } else {
        Ok(())
    }
}
pub(super) fn insert_unique<T>(
    map: &mut HashMap<Uuid, T>,
    id: Uuid,
    value: T,
    field: &str,
) -> Result<(), ConfigError> {
    if map.insert(id, value).is_some() {
        Err(dup(field))
    } else {
        Ok(())
    }
}
pub(super) fn dup(field: &str) -> ConfigError {
    ConfigError::Compile(format!("duplicate {field}"))
}
pub(super) fn validate_server(server: &ServerConfig) -> Result<(), ConfigError> {
    require("server host", &server.host)?;
    if server.shutdown_grace_period_seconds == 0 {
        return Err(ConfigError::Compile(
            "server shutdown_grace_period_seconds must be greater than zero".into(),
        ));
    }
    Ok(())
}
pub(super) fn validate_database(database: &DatabaseConfig) -> Result<(), ConfigError> {
    if database.max_connections == 0 || database.connect_timeout_seconds == 0 {
        return Err(ConfigError::Compile(
            "database limits must be greater than zero".into(),
        ));
    }
    if database.sqlite_path()?.is_some() {
        return Ok(());
    }
    let url = Url::parse(&database.url)
        .map_err(|_| ConfigError::Compile("database URL is invalid".into()))?;
    if url.scheme() != "postgres" && url.scheme() != "postgresql" {
        return Err(ConfigError::Compile(
            "database URL must use postgres".into(),
        ));
    }
    if database
        .password_file
        .as_ref()
        .is_some_and(|path| path.as_os_str().is_empty())
    {
        return Err(ConfigError::Compile(
            "database password_file must not be empty".into(),
        ));
    }
    let url_contains_password = url.password().is_some()
        || url
            .query_pairs()
            .any(|(name, _)| name.eq_ignore_ascii_case("password"));
    if database.password_file.is_some() && url_contains_password {
        return Err(ConfigError::Compile(
            "database password must be configured in either url or password_file, not both".into(),
        ));
    }
    Ok(())
}
pub(super) fn validate_upstream(upstream: &UpstreamConfig) -> Result<(), ConfigError> {
    if upstream.connect_timeout_seconds == 0
        || upstream.response_header_timeout_seconds <= upstream.connect_timeout_seconds
        || upstream.images_response_header_timeout_seconds <= upstream.connect_timeout_seconds
        || upstream.standalone_web_search_response_header_timeout_seconds
            <= upstream.connect_timeout_seconds
        || upstream.stream_idle_timeout_seconds == 0
    {
        return Err(ConfigError::Compile(
            "invalid upstream timeout settings".into(),
        ));
    }
    Ok(())
}
pub(super) fn validate_automatic_disable_config(
    config: &AutomaticDisableConfig,
) -> Result<(), ConfigError> {
    if config
        .error_status_codes
        .iter()
        .any(|status| !(100..=599).contains(status))
        || config
            .error_message_keywords
            .iter()
            .any(|keyword| keyword.trim().is_empty() || keyword.chars().count() > 200)
    {
        return Err(ConfigError::Compile(
            "automatic_disable settings are invalid".into(),
        ));
    }
    Ok(())
}

pub(super) fn validate_request_retry_config(
    config: &RequestRetryConfig,
) -> Result<(), ConfigError> {
    if config.max_retries == 0
        || config.max_retries > MAX_REQUEST_RETRIES
        || !valid_retryable_status_codes(&config.retryable_status_codes)
    {
        return Err(ConfigError::Compile(
            "request_retry settings are invalid".into(),
        ));
    }
    Ok(())
}
pub(super) fn valid_retryable_status_codes(statuses: &[u16]) -> bool {
    statuses.len() <= 100
        && statuses.iter().all(|status| (400..=599).contains(status))
        && statuses.iter().collect::<HashSet<_>>().len() == statuses.len()
}
pub(super) fn validate_scheduled_testing_config(
    config: &ScheduledTestingConfig,
) -> Result<(), ConfigError> {
    if config.interval_minutes == 0
        || config.prompt.trim().is_empty()
        || config.prompt.chars().count() > 4_000
        || !matches!(config.mode.as_str(), "global" | "failure_only")
    {
        return Err(ConfigError::Compile(
            "scheduled_testing settings are invalid".into(),
        ));
    }
    Ok(())
}
pub(super) fn validate_session_affinity_config(
    config: &SessionAffinityConfig,
) -> Result<(), ConfigError> {
    compile_session_affinity_settings(&SystemSessionAffinitySettingsInput {
        enabled: config.enabled,
        max_entries: config.max_entries,
        default_ttl_seconds: config.default_ttl_seconds,
        rules: config.rules.clone(),
    })
    .map(|_| ())
}
pub(super) fn validate_models_sync(config: &ModelsSyncConfig) -> Result<(), ConfigError> {
    let url = Url::parse(&config.api_url).map_err(|_| {
        ConfigError::Compile("models_sync api_url must be a valid HTTPS URL".into())
    })?;
    if url.scheme() != "https"
        || url.host().is_none()
        || url.username() != ""
        || url.password().is_some()
        || url.fragment().is_some()
        || config.request_timeout_seconds == 0
        || config.max_response_bytes == 0
        || config.max_model_metadata_bytes == 0
        || config.max_selections == 0
    {
        return Err(ConfigError::Compile(
            "models_sync settings are invalid".into(),
        ));
    }
    Ok(())
}
pub(super) fn validate_console(
    config: ConsoleFileConfig,
    auth: AuthFileConfig,
) -> Result<Option<ConsoleListenerConfig>, ConfigError> {
    if !config.enabled {
        return Ok(None);
    }
    #[cfg(not(feature = "embedded-console-ui"))]
    if config.ui_enabled {
        return Err(ConfigError::Compile(
            "console ui_enabled requires building with the embedded-console-ui cargo feature"
                .into(),
        ));
    }
    let host = config
        .host
        .ok_or_else(|| ConfigError::Compile("enabled console host is required".into()))?;
    let address = host
        .parse::<std::net::IpAddr>()
        .map_err(|_| ConfigError::Compile("console host must be an IP address".into()))?;
    let port = config
        .port
        .filter(|port| *port != 0)
        .ok_or_else(|| ConfigError::Compile("enabled console port is required".into()))?;
    let issuer = required_auth_value(auth.issuer, "auth issuer")?;
    let audience = required_auth_value(auth.audience, "auth audience")?;
    let key_id = required_auth_value(auth.key_id, "auth key_id")?;
    let signing_key_path = auth
        .signing_key_path
        .filter(|path| !path.as_os_str().is_empty())
        .ok_or_else(|| {
            ConfigError::Compile("enabled console signing_key_path is required".into())
        })?;
    let verification_key_path = auth
        .verification_key_path
        .filter(|path| !path.as_os_str().is_empty())
        .ok_or_else(|| {
            ConfigError::Compile("enabled console verification_key_path is required".into())
        })?;
    let access_token_ttl_seconds = auth
        .access_token_ttl_seconds
        .filter(|ttl| *ttl > 0)
        .ok_or_else(|| {
            ConfigError::Compile("enabled console access token TTL is required".into())
        })?;
    let refresh_token_ttl_seconds = auth
        .refresh_token_ttl_seconds
        .filter(|ttl| *ttl > access_token_ttl_seconds)
        .ok_or_else(|| {
            ConfigError::Compile(
                "console refresh token TTL must be greater than access token TTL".into(),
            )
        })?;
    for origin in &config.allowed_origins {
        validate_console_origin(origin)?;
    }
    unique(&config.allowed_origins, "console allowed origin")?;
    Ok(Some(ConsoleListenerConfig {
        address: SocketAddr::new(address, port),
        allowed_origins: config.allowed_origins,
        auth: AuthConfig {
            issuer,
            audience,
            access_token_ttl_seconds,
            refresh_token_ttl_seconds,
            key_id,
            signing_key_path,
            verification_key_path,
        },
        ui_enabled: config.ui_enabled,
    }))
}

pub(super) fn required_auth_value(
    value: Option<String>,
    field: &str,
) -> Result<String, ConfigError> {
    let value = value
        .ok_or_else(|| ConfigError::Compile(format!("enabled console {field} is required")))?;
    require(field, &value)?;
    Ok(value)
}

pub(super) fn validate_console_origin(origin: &str) -> Result<(), ConfigError> {
    validate_http_origin(origin, "console allowed origin")
}

pub(super) fn validate_http_origin(origin: &str, field: &str) -> Result<(), ConfigError> {
    parse_http_origin(origin, field).map(|_| ())
}

pub(super) fn parse_http_origin(origin: &str, field: &str) -> Result<Url, ConfigError> {
    let parsed =
        Url::parse(origin).map_err(|_| ConfigError::Compile(format!("{field} is invalid")))?;
    if !matches!(parsed.scheme(), "https" | "http")
        || parsed.host().is_none()
        || parsed.username() != ""
        || parsed.password().is_some()
        || parsed.path() != "/"
        || parsed.query().is_some()
        || parsed.fragment().is_some()
        || origin == "*"
    {
        return Err(ConfigError::Compile(format!(
            "{field} must be an HTTP(S) origin without path or credentials"
        )));
    }
    Ok(parsed)
}
