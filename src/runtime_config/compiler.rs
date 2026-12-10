use super::*;
use crate::application::CodexConnectorService;

pub struct RuntimeConfig {
    current: ArcSwap<CompiledRuntimeConfig>,
    plugins: ConnectorPlugins,
    plugin_catalog: Option<Arc<DirectoryPluginCatalog>>,
    enforce_plugins: bool,
}
impl RuntimeConfig {
    #[must_use]
    pub fn new(initial: CompiledRuntimeConfig) -> Self {
        let initial = Arc::new(initial);
        Self {
            current: ArcSwap::from(initial),
            plugins: Default::default(),
            plugin_catalog: None,
            enforce_plugins: false,
        }
    }
    pub fn new_with_plugins(initial: CompiledRuntimeConfig, plugins: ConnectorPlugins) -> Self {
        Self {
            current: ArcSwap::from(Arc::new(initial.with_plugins(plugins.clone()))),
            plugins,
            plugin_catalog: None,
            enforce_plugins: true,
        }
    }
    pub fn new_with_plugin_catalog(
        initial: CompiledRuntimeConfig,
        catalog: Arc<DirectoryPluginCatalog>,
    ) -> Self {
        Self {
            current: ArcSwap::from(Arc::new(initial)),
            plugins: Default::default(),
            plugin_catalog: Some(catalog),
            enforce_plugins: true,
        }
    }

    pub fn plugin_catalog(&self) -> Option<&Arc<DirectoryPluginCatalog>> {
        self.plugin_catalog.as_ref()
    }

    pub fn plugins(&self) -> ConnectorPlugins {
        self.snapshot().plugins().clone()
    }
    pub fn compile(
        &self,
        records: RuntimeConfigRecords,
    ) -> Result<CompiledRuntimeConfig, ConfigError> {
        if let Some(catalog) = &self.plugin_catalog {
            compile_runtime_config_with_catalog(records, catalog)
        } else if self.enforce_plugins {
            compile_runtime_config_with_plugins(records, &self.plugins)
        } else {
            compile_runtime_config(records)
        }
    }
    #[must_use]
    pub fn snapshot(&self) -> Arc<CompiledRuntimeConfig> {
        self.current.load_full()
    }
    pub fn replace_snapshot(&self, next: Arc<CompiledRuntimeConfig>) {
        self.current.store(next);
    }
}

/// Compiles database control-plane resources with default system settings
/// for direct unit fixtures. Production snapshots use
/// [`compile_runtime_config`] so persisted system settings are included.
pub fn compile_control_plane(
    records: ControlPlaneRecords,
) -> Result<CompiledRuntimeConfig, ConfigError> {
    compile_control_plane_with_system_settings(records, SystemRuntimeSettings::default())
}

/// Compiles one complete database runtime snapshot, including the singleton
/// process-wide policy stored in `system_settings`.
pub fn compile_runtime_config(
    records: RuntimeConfigRecords,
) -> Result<CompiledRuntimeConfig, ConfigError> {
    compile_runtime_config_for_plugins(records, None)
}

pub(super) fn compile_runtime_config_for_plugins(
    records: RuntimeConfigRecords,
    plugins: Option<&ConnectorPlugins>,
) -> Result<CompiledRuntimeConfig, ConfigError> {
    let system_settings = compile_system_settings(records.system_settings)?;
    compile_control_plane_for_plugins(records.control_plane, system_settings, plugins)
}

pub fn compile_runtime_config_with_plugins(
    records: RuntimeConfigRecords,
    plugins: &ConnectorPlugins,
) -> Result<CompiledRuntimeConfig, ConfigError> {
    compile_runtime_config_with_plugin_errors(records, plugins, HashMap::new())
}

fn compile_runtime_config_with_plugin_errors(
    mut records: RuntimeConfigRecords,
    plugins: &ConnectorPlugins,
    mut errors: HashMap<String, &'static str>,
) -> Result<CompiledRuntimeConfig, ConfigError> {
    let mut valid_plugins = Vec::new();
    for manifest in plugins.manifests() {
        let plugin = plugins.get(&manifest.id).expect("registered plugin");
        let preflight = if manifest.id == ConnectorKind::CodexOauth.as_str() {
            CodexConnectorService::validate_plugin(&plugin)
        } else {
            plugin
                .validate_attempt_contract()
                .map_err(|_| "invalid_capabilities")
        };
        match preflight {
            Ok(()) => valid_plugins.push(plugin),
            Err(code) => {
                errors.insert(manifest.id.clone(), code);
            }
        }
    }
    let plugins = ConnectorPlugins::from_plugins(valid_plugins)
        .map_err(|_| ConfigError::Compile("invalid plugin registry".into()))?;
    for channel in &mut records.control_plane.channels {
        let connector = channel.connector_kind;
        if connector == ConnectorKind::OpenAiCompatible {
            continue;
        }
        let operation = channel.api_operation;
        let needs_oauth =
            connector == ConnectorKind::CodexOauth || channel.upstream_auth_kind == "host_oauth";
        let implemented = plugins.get(connector.as_str()).is_some_and(|plugin| {
            plugin
                .attempt_descriptor(operation.as_str())
                .is_ok_and(|descriptor| {
                    needs_oauth
                        == (descriptor.auth_mode
                            == ai_gateway_connector_sdk::AttemptAuthMode::HostOauth)
                })
        });
        if !implemented {
            channel.enabled = false;
        }
    }
    Ok(compile_runtime_config_for_plugins(records, Some(&plugins))?
        .with_plugins(plugins)
        .with_plugin_errors(errors))
}

pub fn compile_runtime_config_with_catalog(
    records: RuntimeConfigRecords,
    catalog: &DirectoryPluginCatalog,
) -> Result<CompiledRuntimeConfig, ConfigError> {
    let mut configured = Vec::new();
    let mut errors = HashMap::new();
    for state in &records.plugin_records.states {
        if !state.enabled {
            continue;
        }
        let result =
            (|| {
                let digest = state.artifact_digest.as_deref().ok_or("artifact_missing")?;
                if !records.plugin_records.artifacts.iter().any(|artifact| {
                    artifact.plugin_id == state.plugin_id && artifact.digest == digest
                }) {
                    return Err("artifact_missing");
                }
                let artifact = catalog
                    .resolve(&state.plugin_id, digest)
                    .map_err(|_| "artifact_unavailable")?;
                let plugin = catalog.load(&artifact).map_err(|_| "plugin_load_failed")?;
                if artifact.id == ConnectorKind::CodexOauth.as_str() {
                    CodexConnectorService::validate_plugin_manifest(plugin.manifest())
                        .map_err(|_| "incomplete_plugin_contract")?;
                }
                let descriptor = plugin
                    .settings_descriptor()
                    .map_err(|_| "invalid_settings_schema")?;
                if descriptor.is_none() {
                    return Ok(plugin.with_revision(
                        state.revision.try_into().map_err(|_| "invalid_revision")?,
                    ));
                }
                let settings = records
                    .plugin_records
                    .settings
                    .iter()
                    .find(|settings| settings.plugin_id == state.plugin_id)
                    .ok_or("settings_missing")?;
                let document = ai_gateway_connector_sdk::PluginSettingsDocument {
                    schema_version: settings
                        .schema_version
                        .try_into()
                        .map_err(|_| "invalid_settings")?,
                    values: settings.values.clone(),
                };
                plugin
                    .configured(
                        &document,
                        state.revision.try_into().map_err(|_| "invalid_revision")?,
                    )
                    .map_err(|_| "invalid_settings")
            })();
        match result {
            Ok(plugin) => configured.push(plugin),
            Err(code) => {
                errors.insert(state.plugin_id.clone(), code);
            }
        }
    }
    let plugins = ConnectorPlugins::from_plugins(configured)
        .map_err(|_| ConfigError::Compile("invalid plugin registry".into()))?;
    compile_runtime_config_with_plugin_errors(records, &plugins, errors)
}

/// Compiles control-plane resources with an already validated system policy.
///
/// This remains public for deterministic tests that need non-default global
/// forwarding behavior without a PostgreSQL fixture.
pub fn compile_control_plane_with_system_settings(
    records: ControlPlaneRecords,
    system_settings: SystemRuntimeSettings,
) -> Result<CompiledRuntimeConfig, ConfigError> {
    compile_control_plane_for_plugins(records, system_settings, None)
}

pub(crate) fn compile_control_plane_for_plugins(
    records: ControlPlaneRecords,
    system_settings: SystemRuntimeSettings,
    plugins: Option<&ConnectorPlugins>,
) -> Result<CompiledRuntimeConfig, ConfigError> {
    let mut all_groups = HashMap::new();
    for group in records.groups {
        require("channel group name", &group.name)?;
        insert_unique(&mut all_groups, group.id, group, "channel group")?;
    }
    let enabled_group_ids = all_groups
        .values()
        .filter(|group| group.enabled)
        .map(|group| group.id)
        .collect();
    let proxies = compile_proxies(records.proxies)?;
    let templates = compile_templates(records.templates)?;
    let models_by_id = index_models(records.models)?;
    let mut channels = HashMap::new();
    let mut probe_channels = HashMap::new();
    let mut all_channels = HashMap::new();
    let mut validated_channels = Vec::new();
    let mut channel_ids = HashSet::new();
    for channel in records.channels {
        if !channel_ids.insert(channel.id) {
            return Err(dup("channel id"));
        }
        validate_channel(&channel, &all_groups)?;
        validate_channel_resources(&channel, &proxies, &templates)?;
        all_channels.insert(channel.id, channel.clone());
        validated_channels.push(channel);
    }
    let mut sorted_channel_ids = all_channels.keys().copied().collect::<Vec<_>>();
    sorted_channel_ids.sort_unstable();
    let channel_slots = sorted_channel_ids
        .iter()
        .enumerate()
        .map(|(slot, id)| (*id, slot))
        .collect::<HashMap<_, _>>();
    let mut channels_by_group = HashMap::<Uuid, Vec<Uuid>>::new();
    for id in &sorted_channel_ids {
        let channel = &all_channels[id];
        channels_by_group
            .entry(channel.channel_group_id)
            .or_default()
            .push(*id);
    }
    let scheduled_test_models = compile_scheduled_test_models(&all_channels, &models_by_id)?;
    for channel in validated_channels {
        if channel.enabled {
            let auth = compile_auth(&channel)?;
            let api_format = channel.api_operation.api_format();
            let proxy = channel.proxy_id.map(|id| {
                proxies
                    .get(&id)
                    .cloned()
                    .expect("validated proxy reference")
            });
            let template = channel.config_template_id.map(|id| {
                templates
                    .get(&id)
                    .cloned()
                    .expect("validated template reference")
            });
            let channel_override =
                compile_channel_document(&channel.override_document, api_format)?;
            let defaults = template.as_ref().map_or_else(
                || TransformPlan::noop(api_format),
                |template| template.transform_plan(api_format).clone(),
            );
            let effective_transforms = TransformPlan::compose(&defaults, &channel_override)
                .map_err(transform_error("channel effective transform plan"))?;
            if channel.api_operation == ApiOperation::StandaloneWebSearch
                && !effective_transforms.request_json().is_empty()
            {
                return Err(ConfigError::Compile(
                    "standalone web search channels do not support request JSON transforms".into(),
                ));
            }
            let upstream_policy = CompiledChannelUpstreamPolicy::new_with_default_connect_timeout(
                proxy,
                template,
                channel_override,
                effective_transforms,
                compile_timeouts(
                    channel.connect_timeout_ms,
                    channel.response_header_timeout_ms,
                    channel.stream_idle_timeout_ms,
                )?,
                system_settings.upstream_timeouts().connect(),
            );
            let connector_kind = channel.connector_kind;
            let identity = compiled_channel_identity(&channel);
            let transports = plugins
                .and_then(|plugins| plugins.get(connector_kind.as_str()))
                .and_then(|plugin| {
                    plugin
                        .attempt_descriptor(identity.api_operation.as_str())
                        .ok()
                        .map(|descriptor| {
                            descriptor
                                .protocols
                                .iter()
                                .map(|entry| match entry.protocol {
                                    ai_gateway_connector_sdk::ConnectorProtocol::NonStream
                                        if identity.api_operation == ApiOperation::ImagesEdit =>
                                    {
                                        crate::domain::CapabilityTransport::Multipart
                                    }
                                    ai_gateway_connector_sdk::ConnectorProtocol::NonStream => {
                                        crate::domain::CapabilityTransport::HttpJson
                                    }
                                    ai_gateway_connector_sdk::ConnectorProtocol::Sse => {
                                        crate::domain::CapabilityTransport::HttpSse
                                    }
                                    ai_gateway_connector_sdk::ConnectorProtocol::Websocket => {
                                        crate::domain::CapabilityTransport::Websocket
                                    }
                                })
                                .collect::<Vec<_>>()
                        })
                });
            let mut compiled = CompiledChannel::from_capability(
                channel.id,
                channel.channel_group_id,
                identity,
                connector_kind,
                channel.request_compression,
                parse_url(&channel.base_url)?,
                channel.billing_multiplier,
                auth,
                channel
                    .available_models
                    .iter()
                    .map(|model| Arc::<str>::from(model.as_str()))
                    .collect(),
                channel.auto_disable_allowed,
                channel.auto_disabled,
                channel.test_model.as_deref().map(Arc::<str>::from),
                upstream_policy,
            );
            if let Some(transports) = transports {
                compiled = compiled.restrict_transports(&transports);
            }
            let compiled = Arc::new(compiled);
            probe_channels.insert(channel.id, Arc::clone(&compiled));
            if !channel.auto_disabled && all_groups[&channel.channel_group_id].enabled {
                channels.insert(channel.id, compiled);
            }
        }
    }
    let CompiledRules {
        model_rules,
        routes_by_channel_slot,
    } = compile_rules(
        records.model_rules,
        &models_by_id,
        &all_groups,
        &all_channels,
        &channel_slots,
        &channels,
    )?;
    let api_keys = compile_keys(
        records.api_keys,
        &all_groups,
        &all_channels,
        &channels_by_group,
        &channel_slots,
        &model_rules,
        &routes_by_channel_slot,
    )?;
    Ok(CompiledRuntimeConfig::new(
        api_keys,
        model_rules,
        channels,
        probe_channels,
        scheduled_test_models,
        enabled_group_ids,
        proxies,
        templates,
        system_settings,
    ))
}

pub(super) fn compile_system_settings(
    record: SystemSettingsRecord,
) -> Result<SystemRuntimeSettings, ConfigError> {
    if record.setting_key != FORWARDING_SETTINGS_KEY {
        return Err(ConfigError::Compile(
            "required system settings are missing".into(),
        ));
    }
    let input = serde_json::from_value::<SystemSettingsInput>(record.value)
        .map_err(|_| ConfigError::Compile("invalid system settings".into()))?;
    compile_system_settings_input(&input)
}

/// Validates a decoded process-wide `system_settings` document.
pub fn compile_system_settings_input(
    input: &SystemSettingsInput,
) -> Result<SystemRuntimeSettings, ConfigError> {
    let upstream = &input.upstream;
    let request_retry = &input.request_retry;
    let passive_health = &input.passive_health;
    let automatic_disable = &input.automatic_disable;
    let scheduled_testing = &input.scheduled_testing;
    let session_affinity = compile_session_affinity_settings(&input.session_affinity)?;
    let websocket = &input.websocket;
    let diagnostics = &input.diagnostics;
    if !valid_api_hosts(&input.api_hosts)
        || upstream.connect_timeout_seconds == 0
        || upstream.response_header_timeout_seconds <= upstream.connect_timeout_seconds
        || upstream.images_response_header_timeout_seconds <= upstream.connect_timeout_seconds
        || upstream.standalone_web_search_response_header_timeout_seconds
            <= upstream.connect_timeout_seconds
        || upstream.stream_idle_timeout_seconds == 0
        || request_retry.max_retries == 0
        || request_retry.max_retries > MAX_REQUEST_RETRIES
        || !valid_retryable_status_codes(&request_retry.retryable_status_codes)
        || passive_health.connection_failure_threshold == 0
        || passive_health.cooldown_seconds == 0
        || automatic_disable
            .error_status_codes
            .iter()
            .any(|status| !(100..=599).contains(status))
        || automatic_disable
            .error_message_keywords
            .iter()
            .any(|keyword| keyword.trim().is_empty() || keyword.chars().count() > 200)
        || scheduled_testing.interval_minutes == 0
        || scheduled_testing.prompt.trim().is_empty()
        || scheduled_testing.prompt.chars().count() > 4_000
        || !matches!(scheduled_testing.mode.as_str(), "global" | "failure_only")
        || websocket.max_idle_connections > 4_096
        || websocket.idle_timeout_seconds == 0
        || websocket.idle_timeout_seconds > 3_600
        || websocket.max_connection_age_seconds < 60
        || websocket.max_connection_age_seconds > 3_600
        || websocket.idle_timeout_seconds >= websocket.max_connection_age_seconds
        || diagnostics.max_response_body_bytes == 0
        || diagnostics.max_response_body_bytes > 64 * 1_024 * 1_024
        || diagnostics.stream_tail_bytes == 0
        || diagnostics.stream_tail_bytes > 4 * 1_024 * 1_024
    {
        return Err(ConfigError::Compile("invalid system settings".into()));
    }
    let mut retryable_status_codes = request_retry.retryable_status_codes.clone();
    retryable_status_codes.sort_unstable();
    retryable_status_codes.dedup();
    let mut automatic_disable_status_codes = automatic_disable.error_status_codes.clone();
    automatic_disable_status_codes.sort_unstable();
    automatic_disable_status_codes.dedup();
    let mut keywords = automatic_disable
        .error_message_keywords
        .iter()
        .map(|keyword| keyword.trim().to_owned())
        .collect::<Vec<_>>();
    keywords.sort_unstable_by_key(|keyword| keyword.to_lowercase());
    keywords.dedup_by(|left, right| left.eq_ignore_ascii_case(right));
    let scheduled_mode = match scheduled_testing.mode.as_str() {
        "global" => ScheduledTestingMode::Global,
        "failure_only" => ScheduledTestingMode::FailureOnly,
        _ => unreachable!("validated scheduled testing mode"),
    };
    Ok(SystemRuntimeSettings::new_with_all_and_websocket(
        UpstreamTimeoutDefaults::new(
            std::time::Duration::from_secs(upstream.connect_timeout_seconds),
            std::time::Duration::from_secs(upstream.response_header_timeout_seconds),
            std::time::Duration::from_secs(upstream.stream_idle_timeout_seconds),
        )
        .with_images_response_header(std::time::Duration::from_secs(
            upstream.images_response_header_timeout_seconds,
        ))
        .with_standalone_web_search_response_header(std::time::Duration::from_secs(
            upstream.standalone_web_search_response_header_timeout_seconds,
        )),
        RequestRetrySettings::new(
            request_retry.enabled,
            request_retry.max_retries,
            retryable_status_codes.into(),
        ),
        PassiveHealthSettings::new(
            passive_health.connection_failure_threshold,
            std::time::Duration::from_secs(passive_health.cooldown_seconds),
        ),
        AutomaticDisableSettings::new(
            automatic_disable.enabled,
            automatic_disable_status_codes.into(),
            keywords
                .into_iter()
                .map(Arc::<str>::from)
                .collect::<Vec<_>>()
                .into(),
        ),
        ScheduledTestingSettings::new(
            scheduled_mode,
            scheduled_testing.auto_recover,
            std::time::Duration::from_secs(scheduled_testing.interval_minutes.saturating_mul(60)),
            Arc::from(scheduled_testing.prompt.trim()),
        ),
        session_affinity,
        ResponsesWebSocketSettings::new(
            websocket.max_idle_connections,
            std::time::Duration::from_secs(websocket.idle_timeout_seconds),
            std::time::Duration::from_secs(websocket.max_connection_age_seconds),
        ),
    )
    .with_diagnostics(DiagnosticsSettings::new(
        diagnostics.capture_anomalies,
        diagnostics.capture_upstream_response,
        diagnostics.skip_image_operations,
        diagnostics.max_response_body_bytes,
        diagnostics.stream_tail_bytes,
    )))
}

pub(super) const MAX_SESSION_AFFINITY_ENTRIES: usize = 1_000_000;
pub(super) const MAX_SESSION_AFFINITY_TTL_SECONDS: u64 = 7 * 24 * 60 * 60;
pub(super) const MAX_SESSION_AFFINITY_RULES: usize = 64;
pub(super) const MAX_SESSION_AFFINITY_REGEXES: usize = 8;
pub(super) const MAX_SESSION_AFFINITY_KEY_SOURCES: usize = 8;
pub(super) const MAX_SESSION_AFFINITY_NAME_CHARS: usize = 64;
pub(super) const MAX_SESSION_AFFINITY_PATTERN_CHARS: usize = 256;

pub(super) fn compile_session_affinity_settings(
    input: &SystemSessionAffinitySettingsInput,
) -> Result<SessionAffinitySettings, ConfigError> {
    if input.max_entries == 0
        || input.max_entries > MAX_SESSION_AFFINITY_ENTRIES
        || input.default_ttl_seconds == 0
        || input.default_ttl_seconds > MAX_SESSION_AFFINITY_TTL_SECONDS
        || input.rules.len() > MAX_SESSION_AFFINITY_RULES
    {
        return Err(ConfigError::Compile(
            "session affinity settings are invalid".into(),
        ));
    }

    let mut names = HashSet::new();
    let mut compiled = Vec::new();
    for rule in &input.rules {
        let name = rule.name.trim();
        let normalized_name = name.to_lowercase();
        if name.is_empty()
            || name.chars().count() > MAX_SESSION_AFFINITY_NAME_CHARS
            || !names.insert(normalized_name)
            || rule.api_formats.is_empty()
            || rule.model_regex.len() > MAX_SESSION_AFFINITY_REGEXES
            || rule.key_sources.is_empty()
            || rule.key_sources.len() > MAX_SESSION_AFFINITY_KEY_SOURCES
        {
            return Err(ConfigError::Compile(
                "session affinity rule is invalid".into(),
            ));
        }

        unique(&rule.api_formats, "session affinity api_formats")?;
        unique(&rule.model_regex, "session affinity model_regex")?;
        let api_formats = rule
            .api_formats
            .iter()
            .map(|value| parse_format(value))
            .collect::<Result<Vec<_>, _>>()?;
        if api_formats.contains(&ApiFormat::OpenAiImages) {
            return Err(ConfigError::Compile(
                "Images requests do not support session affinity".into(),
            ));
        }
        let model_regex = rule
            .model_regex
            .iter()
            .map(|pattern| compile_session_affinity_regex(pattern))
            .collect::<Result<Vec<_>, _>>()?;
        let value_regex = rule
            .value_regex
            .as_deref()
            .map(compile_session_affinity_regex)
            .transpose()?;
        let key_sources = rule
            .key_sources
            .iter()
            .map(compile_session_affinity_key_source)
            .collect::<Result<Vec<_>, _>>()?;
        let ttl_seconds = rule.ttl_seconds.unwrap_or(input.default_ttl_seconds);
        if ttl_seconds == 0 || ttl_seconds > MAX_SESSION_AFFINITY_TTL_SECONDS {
            return Err(ConfigError::Compile(
                "session affinity rule TTL is invalid".into(),
            ));
        }
        if !rule.enabled {
            continue;
        }

        compiled.push(SessionAffinityRule::new(
            Arc::from(name),
            session_affinity_rule_fingerprint(rule, ttl_seconds),
            api_formats.into(),
            model_regex.into(),
            key_sources.into(),
            value_regex,
            std::time::Duration::from_secs(ttl_seconds),
        ));
    }

    Ok(SessionAffinitySettings::new(
        input.enabled,
        input.max_entries,
        std::time::Duration::from_secs(input.default_ttl_seconds),
        compiled.into(),
    ))
}

pub(super) fn compile_session_affinity_regex(pattern: &str) -> Result<Regex, ConfigError> {
    if pattern.is_empty() || pattern.chars().count() > MAX_SESSION_AFFINITY_PATTERN_CHARS {
        return Err(ConfigError::Compile(
            "session affinity regex is invalid".into(),
        ));
    }
    Regex::new(pattern)
        .map_err(|_| ConfigError::Compile("session affinity regex is invalid".into()))
}

pub(super) fn compile_session_affinity_key_source(
    source: &SystemSessionAffinityKeySourceInput,
) -> Result<SessionAffinityKeySource, ConfigError> {
    match source {
        SystemSessionAffinityKeySourceInput::RequestHeader { name } => {
            let name = HeaderName::from_bytes(name.trim().as_bytes()).map_err(|_| {
                ConfigError::Compile("session affinity request header is invalid".into())
            })?;
            if matches!(
                name.as_str(),
                "authorization"
                    | "proxy-authorization"
                    | "proxy-authenticate"
                    | "cookie"
                    | "set-cookie"
                    | "host"
                    | "content-length"
                    | "connection"
                    | "transfer-encoding"
                    | "keep-alive"
                    | "te"
                    | "trailer"
                    | "upgrade"
                    | "proxy-connection"
            ) {
                return Err(ConfigError::Compile(
                    "session affinity request header is unsafe".into(),
                ));
            }
            if !client_header_allowed(&name) {
                return Err(ConfigError::Compile(
                    "session affinity request header is not allowed by the client request policy"
                        .into(),
                ));
            }
            Ok(SessionAffinityKeySource::RequestHeader(name))
        }
        SystemSessionAffinityKeySourceInput::JsonPointer { pointer } => {
            let pointer = pointer.trim();
            if pointer.chars().count() > MAX_SESSION_AFFINITY_PATTERN_CHARS
                || !valid_json_pointer(pointer)
            {
                return Err(ConfigError::Compile(
                    "session affinity JSON pointer is invalid".into(),
                ));
            }
            Ok(SessionAffinityKeySource::JsonPointer(Arc::from(pointer)))
        }
    }
}

pub(super) fn valid_json_pointer(pointer: &str) -> bool {
    if pointer.is_empty() || !pointer.starts_with('/') {
        return false;
    }
    let bytes = pointer.as_bytes();
    let mut index = 0;
    while index < bytes.len() {
        if bytes[index] == b'~' {
            index += 1;
            if index >= bytes.len() || !matches!(bytes[index], b'0' | b'1') {
                return false;
            }
        }
        index += 1;
    }
    true
}

pub(super) fn session_affinity_rule_fingerprint(
    rule: &SystemSessionAffinityRuleInput,
    ttl_seconds: u64,
) -> [u8; 32] {
    let mut hasher = Sha256::new();
    hasher.update(b"ai-gateway:session-affinity:v1\0");
    hasher.update(rule.name.trim().as_bytes());
    hasher.update([0]);
    for format in &rule.api_formats {
        hasher.update(format.as_bytes());
        hasher.update([0]);
    }
    for pattern in &rule.model_regex {
        hasher.update(pattern.as_bytes());
        hasher.update([0]);
    }
    hasher.update(
        serde_json::to_vec(&rule.key_sources).expect("session affinity key sources serialize"),
    );
    hasher.update([0]);
    if let Some(pattern) = &rule.value_regex {
        hasher.update(pattern.as_bytes());
    }
    hasher.update([0]);
    hasher.update(ttl_seconds.to_le_bytes());
    hasher.finalize().into()
}

pub(super) fn compile_proxies(
    records: Vec<ProxyRecord>,
) -> Result<HashMap<Uuid, Arc<CompiledProxy>>, ConfigError> {
    let mut result = HashMap::new();
    let mut ids = HashSet::new();
    for record in records {
        if !ids.insert(record.id) {
            return Err(dup("proxy id"));
        }
        let id = record.id;
        let enabled = record.enabled;
        let proxy = compile_proxy_record(record)?;
        if enabled {
            result.insert(id, proxy);
        }
    }
    Ok(result)
}

pub(crate) fn compile_proxy_test_target(
    record: ProxyRecord,
) -> Result<Arc<CompiledProxy>, ConfigError> {
    compile_proxy_record(record)
}

pub(super) fn compile_proxy_record(record: ProxyRecord) -> Result<Arc<CompiledProxy>, ConfigError> {
    require("proxy name", &record.name)?;
    let url = Url::parse(&record.proxy_url)
        .map_err(|_| ConfigError::Compile("proxy has an invalid URL".into()))?;
    if !matches!(
        url.scheme(),
        "http" | "https" | "socks4" | "socks4a" | "socks5" | "socks5h"
    ) || url.host().is_none()
        || url.query().is_some()
        || url.fragment().is_some()
        || !matches!(url.path(), "" | "/")
        || !url.username().is_empty()
        || url.password().is_some()
    {
        return Err(ConfigError::Compile(
            "proxy URL must use http, https, socks4, socks4a, socks5, or socks5h with a root path and without embedded credentials, query, or fragment".into(),
        ));
    }
    let no_proxy_hosts = record
        .no_proxy_hosts
        .iter()
        .map(|host| NoProxyHost::parse(host).map_err(|_| invalid_no_proxy_host()))
        .collect::<Result<Vec<_>, ConfigError>>()?;
    unique(&no_proxy_hosts, "proxy no_proxy_hosts")?;
    if let Some(username) = &record.username {
        require("proxy username", username)?;
    }
    if let Some(password) = &record.password {
        require("proxy password", password)?;
    }
    validate_proxy_credentials(
        url.scheme(),
        record.username.as_deref(),
        record.password.as_deref(),
    )?;
    Ok(Arc::new(CompiledProxy::new(
        record.id,
        Arc::from(record.name),
        url,
        record.username.map(Arc::from),
        record.password.map(Arc::from),
        no_proxy_hosts.into(),
    )))
}

pub(super) fn validate_proxy_credentials(
    scheme: &str,
    username: Option<&str>,
    password: Option<&str>,
) -> Result<(), ConfigError> {
    match scheme {
        "socks4" | "socks4a" if username.is_some() || password.is_some() => Err(
            ConfigError::Compile("SOCKS4 proxy credentials are not supported".into()),
        ),
        "socks5" | "socks5h" if username.is_some() != password.is_some() => {
            Err(ConfigError::Compile(
                "SOCKS5 proxy credentials must include both username and password".into(),
            ))
        }
        "socks5" | "socks5h" => {
            for credential in [username, password].into_iter().flatten() {
                if !(1..=255).contains(&credential.len()) {
                    return Err(ConfigError::Compile(
                        "SOCKS5 proxy credentials have an invalid length".into(),
                    ));
                }
            }
            Ok(())
        }
        _ => Ok(()),
    }
}

pub(super) fn compile_templates(
    records: Vec<ConfigTemplateRecord>,
) -> Result<HashMap<Uuid, Arc<CompiledConfigTemplate>>, ConfigError> {
    let mut result = HashMap::new();
    let mut ids = HashSet::new();
    for record in records {
        if !ids.insert(record.id) {
            return Err(dup("config template id"));
        }
        require("config template name", &record.name)?;
        let declared = declared_api_format(&record.document)
            .map_err(transform_error("config template document"))?;
        let chat = if declared.is_none() || declared == Some(ApiFormat::OpenAiChatCompletions) {
            compile_document(&record.document, ApiFormat::OpenAiChatCompletions)
                .map_err(transform_error("config template document"))?
        } else {
            TransformPlan::noop(ApiFormat::OpenAiChatCompletions)
        };
        let responses = if declared.is_none() || declared == Some(ApiFormat::OpenAiResponses) {
            compile_document(&record.document, ApiFormat::OpenAiResponses)
                .map_err(transform_error("config template document"))?
        } else {
            TransformPlan::noop(ApiFormat::OpenAiResponses)
        };
        let images = if declared.is_none() || declared == Some(ApiFormat::OpenAiImages) {
            compile_document(&record.document, ApiFormat::OpenAiImages)
                .map_err(transform_error("config template document"))?
        } else {
            TransformPlan::noop(ApiFormat::OpenAiImages)
        };
        if record.enabled {
            result.insert(
                record.id,
                Arc::new(CompiledConfigTemplate::new(
                    record.id,
                    Arc::from(record.name),
                    record.description.map(Arc::from),
                    declared,
                    chat,
                    responses,
                    images,
                )),
            );
        }
    }
    Ok(result)
}

pub(super) fn compile_channel_document(
    document: &serde_json::Value,
    format: ApiFormat,
) -> Result<TransformPlan, ConfigError> {
    compile_document(document, format).map_err(transform_error("channel override document"))
}

/// Compiles the outbound portion of an unsaved channel draft for explicit
/// administrator operations such as `GET /v1/models` discovery.
pub(crate) fn compile_channel_discovery_target(
    channel: &crate::application::ChannelModelDiscoveryInput,
    snapshot: &CompiledRuntimeConfig,
) -> Result<(Url, CompiledChannelUpstreamPolicy), ConfigError> {
    let api_format = parse_format(&channel.api_format)?;
    let proxy = channel
        .proxy_id
        .map(|id| {
            snapshot.proxy(id).ok_or_else(|| {
                ConfigError::Compile("channel references a missing or disabled proxy".into())
            })
        })
        .transpose()?;
    let template = channel
        .config_template_id
        .map(|id| {
            snapshot.template(id).ok_or_else(|| {
                ConfigError::Compile("channel references a missing or disabled template".into())
            })
        })
        .transpose()?;
    if template
        .as_ref()
        .and_then(|template| template.api_format())
        .is_some_and(|template_format| template_format != api_format)
    {
        return Err(ConfigError::Compile(
            "channel references a cross-format template".into(),
        ));
    }
    let channel_override = compile_channel_document(&channel.override_document, api_format)?;
    let defaults = template.as_ref().map_or_else(
        || TransformPlan::noop(api_format),
        |template| template.transform_plan(api_format).clone(),
    );
    let effective_transforms = TransformPlan::compose(&defaults, &channel_override)
        .map_err(transform_error("channel effective transform plan"))?;
    let upstream_policy = CompiledChannelUpstreamPolicy::new_with_default_connect_timeout(
        proxy,
        template,
        channel_override,
        effective_transforms,
        compile_timeouts(
            channel.connect_timeout_ms,
            channel.response_header_timeout_ms,
            channel.stream_idle_timeout_ms,
        )?,
        snapshot.system_settings().upstream_timeouts().connect(),
    );
    Ok((parse_url(&channel.base_url)?, upstream_policy))
}

pub(super) fn compile_timeouts(
    connect: Option<i32>,
    response_header: Option<i32>,
    stream_idle: Option<i32>,
) -> Result<ChannelTimeoutPolicy, ConfigError> {
    Ok(ChannelTimeoutPolicy::new(
        positive_timeout(connect, "connect_timeout_ms")?,
        positive_timeout(response_header, "response_header_timeout_ms")?,
        positive_timeout(stream_idle, "stream_idle_timeout_ms")?,
    ))
}

pub(super) fn positive_timeout(
    value: Option<i32>,
    name: &str,
) -> Result<Option<std::time::Duration>, ConfigError> {
    value
        .map(|value| {
            u64::try_from(value)
                .ok()
                .filter(|value| *value > 0)
                .map(std::time::Duration::from_millis)
                .ok_or_else(|| {
                    ConfigError::Compile(format!("channel {name} must be positive when configured"))
                })
        })
        .transpose()
}

pub(super) fn transform_error(
    context: &'static str,
) -> impl FnOnce(TransformCompileError) -> ConfigError {
    move |error| ConfigError::Compile(format!("{context} is invalid: {error}"))
}

pub(super) fn compile_keys(
    records: Vec<ApiKeyRecord>,
    all_groups: &HashMap<Uuid, ChannelGroupRecord>,
    all_channels: &HashMap<Uuid, ChannelRecord>,
    channels_by_group: &HashMap<Uuid, Vec<Uuid>>,
    channel_slots: &HashMap<Uuid, usize>,
    model_rules: &HashMap<ModelRouteKey, Arc<CompiledModelRule>>,
    routes_by_channel_slot: &[Vec<usize>],
) -> Result<HashMap<ApiKeyHash, Arc<CompiledApiKey>>, ConfigError> {
    let mut result = HashMap::new();
    let mut ids = HashSet::new();
    let mut authorization_profiles = HashMap::<Vec<u64>, Arc<AuthorizationProfile>>::new();
    for record in records {
        if !ids.insert(record.id) {
            return Err(dup("API key id"));
        }
        validate_key(&record, all_groups, all_channels)?;
        let usable = record.status == "active" && record.user_status == "active";
        if !usable {
            continue;
        }
        let permissions = record
            .permissions
            .iter()
            .map(|value| parse_permission(value))
            .collect::<Result<HashSet<_>, _>>()?;
        let (allowed_channel_slot_words, allowed_channel_ids) =
            compile_allowed_channel_slots(&record, channels_by_group, channel_slots);
        let authorization = authorization_profiles
            .entry(allowed_channel_slot_words.clone())
            .or_insert_with(|| {
                let accessible_route_slots = compile_accessible_route_slots(
                    model_rules,
                    routes_by_channel_slot,
                    &allowed_channel_ids,
                    &allowed_channel_slot_words,
                    channel_slots,
                );
                Arc::new(AuthorizationProfile::new(
                    allowed_channel_ids,
                    allowed_channel_slot_words.into(),
                    accessible_route_slots.into(),
                ))
            })
            .clone();
        let secret = Zeroizing::new(record.secret_value);
        let key = Arc::new(CompiledApiKey::new(
            record.id,
            record.user_id,
            permissions,
            authorization,
            record.expires_at,
            positive_policy(record.requests_per_minute, "requests_per_minute")?,
            positive_policy(record.max_concurrent_requests, "max_concurrent_requests")?,
            record.quota_limit_amount,
            record.quota_used_amount,
        ));
        if result
            .insert(ApiKeyHash::from_secret(secret.as_str()), key)
            .is_some()
        {
            return Err(ConfigError::Compile(
                "duplicate active API key secret".into(),
            ));
        }
    }
    Ok(result)
}

pub(super) fn compile_allowed_channel_slots(
    record: &ApiKeyRecord,
    channels_by_group: &HashMap<Uuid, Vec<Uuid>>,
    channel_slots: &HashMap<Uuid, usize>,
) -> (Vec<u64>, HashSet<Uuid>) {
    let mut words = vec![0_u64; channel_slots.len().div_ceil(u64::BITS as usize)];
    let mut allowed_channel_ids = HashSet::new();
    let mut allow = |channel_id: &Uuid| {
        let slot = channel_slots[channel_id];
        words[slot / u64::BITS as usize] |= 1_u64 << (slot % u64::BITS as usize);
        allowed_channel_ids.insert(*channel_id);
    };
    for group_id in &record.allowed_group_ids {
        if let Some(channel_ids) = channels_by_group.get(group_id) {
            for channel_id in channel_ids {
                allow(channel_id);
            }
        }
    }
    for channel_id in &record.allowed_channel_ids {
        allow(channel_id);
    }
    (words, allowed_channel_ids)
}

pub(super) fn compile_accessible_route_slots(
    model_rules: &HashMap<ModelRouteKey, Arc<CompiledModelRule>>,
    routes_by_channel_slot: &[Vec<usize>],
    allowed_channel_ids: &HashSet<Uuid>,
    allowed_channel_slots: &[u64],
    channel_slots: &HashMap<Uuid, usize>,
) -> Vec<u64> {
    let mut words = vec![0_u64; model_rules.len().div_ceil(u64::BITS as usize)];
    for channel_id in allowed_channel_ids {
        for route_slot in &routes_by_channel_slot[channel_slots[channel_id]] {
            words[route_slot / u64::BITS as usize] |= 1_u64 << (route_slot % u64::BITS as usize);
        }
    }
    debug_assert!(model_rules.values().all(|rule| {
        let accessible = words
            .get(rule.route_slot() / u64::BITS as usize)
            .is_some_and(|bits| bits & (1_u64 << (rule.route_slot() % u64::BITS as usize)) != 0);
        accessible == rule.authorization_candidates_intersect(allowed_channel_slots)
    }));
    words
}

pub(super) fn index_models(
    records: Vec<ModelRecord>,
) -> Result<HashMap<Uuid, ModelRecord>, ConfigError> {
    let mut by_id = HashMap::new();
    let mut source_ids = HashSet::new();
    for record in records {
        if by_id.contains_key(&record.id) {
            return Err(dup("model id"));
        }
        if !source_ids.insert(record.source_model_id.clone()) {
            return Err(dup("model source id"));
        }
        by_id.insert(record.id, record);
    }
    Ok(by_id)
}

pub(super) fn compile_scheduled_test_models(
    channels: &HashMap<Uuid, ChannelRecord>,
    models_by_id: &HashMap<Uuid, ModelRecord>,
) -> Result<HashMap<Uuid, Arc<CompiledScheduledTestModel>>, ConfigError> {
    let mut result = HashMap::new();
    for channel in channels.values() {
        if channel.test_model.is_none() {
            continue;
        }
        let pricing_model_id = channel.test_pricing_model_id.ok_or_else(|| {
            ConfigError::Compile(
                "channel test model must reference a configured pricing model".into(),
            )
        })?;
        let model = models_by_id.get(&pricing_model_id).ok_or_else(|| {
            ConfigError::Compile("channel test pricing model does not exist".into())
        })?;
        let scheduled_test_model = Arc::new(compile_scheduled_test_model(model)?);
        validate_effective_scheduled_test_prices(
            &scheduled_test_model,
            channel.billing_multiplier,
        )?;
        result.insert(channel.id, scheduled_test_model);
    }
    Ok(result)
}

pub(super) fn compile_scheduled_test_model(
    record: &ModelRecord,
) -> Result<CompiledScheduledTestModel, ConfigError> {
    if record.currency != "USD"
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
            "scheduled test model has invalid price metadata".into(),
        ));
    }
    let advanced_billing =
        serde_json::from_value::<AdvancedBilling>(record.advanced_billing.clone())
            .map_err(|_| ConfigError::Compile("invalid advanced billing configuration".into()))?;
    let advanced_billing = crate::domain::CompiledAdvancedBilling::compile(advanced_billing)
        .map_err(|err| ConfigError::Compile(err.to_string()))?;
    Ok(CompiledScheduledTestModel::new(
        record.id,
        ModelPriceSnapshot::new(
            Arc::from(record.currency.as_str()),
            record.price_unit_tokens,
            record.price_effective_at,
            record.input_unit_price,
            record.cached_input_unit_price,
            record.cache_write_unit_price,
            record.output_unit_price,
        ),
        advanced_billing,
    ))
}

pub(super) fn validate_effective_scheduled_test_prices(
    model: &CompiledScheduledTestModel,
    billing_multiplier: rust_decimal::Decimal,
) -> Result<(), ConfigError> {
    let max_persisted_unit_price =
        rust_decimal::Decimal::from_i128_with_scale(999_999_999_999_999_999_999_999, 12);
    let maximum_multiplier =
        maximum_effective_billing_multiplier(model.advanced_billing(), billing_multiplier)
            .ok_or_else(|| {
                ConfigError::Compile(
                    "advanced billing multiplier overflows scheduled test price".into(),
                )
            })?;
    let snapshot = model.price_snapshot();
    for price in model.advanced_billing().price_candidates(
        snapshot.input_unit_price(),
        snapshot.cached_input_unit_price(),
        snapshot.cache_write_unit_price(),
        snapshot.output_unit_price(),
    ) {
        let Some(effective) = price.checked_mul(maximum_multiplier) else {
            return Err(ConfigError::Compile(
                "advanced billing multiplier overflows scheduled test price".into(),
            ));
        };
        if effective.round_dp(12) > max_persisted_unit_price {
            return Err(ConfigError::Compile(
                "effective scheduled test price exceeds request-log precision".into(),
            ));
        }
    }
    Ok(())
}
