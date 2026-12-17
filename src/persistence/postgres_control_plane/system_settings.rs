use super::*;

pub(super) async fn system_settings_update(
    transaction: &mut Transaction<'_, Postgres>,
    input: SystemSettingsInput,
    expected_updated_at: DateTime<Utc>,
) -> Result<MutationResult, RepositoryError> {
    validate_system_settings_input(&input)?;
    let value = serde_json::to_value(&input).expect("system settings serialize");
    let before = system_settings_audit(transaction).await?;
    let updated_at = sqlx::query_scalar(
        "UPDATE system_settings SET value=$2 \
         WHERE setting_key=$1 AND updated_at=$3 RETURNING updated_at",
    )
    .bind(FORWARDING_SETTINGS_KEY)
    .bind(&value)
    .bind(expected_updated_at)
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
        updated_at,
        correlation_id: None,
    })
}

pub(super) async fn system_settings_audit(
    transaction: &mut Transaction<'_, Postgres>,
) -> Result<Value, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT value FROM system_settings WHERE setting_key=$1 FOR UPDATE",
    )
    .bind(FORWARDING_SETTINGS_KEY)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    Ok(system_settings_audit_value(&value))
}

pub(super) async fn system_settings_input_for_update(
    transaction: &mut Transaction<'_, Postgres>,
) -> Result<SystemSettingsInput, RepositoryError> {
    let value = sqlx::query_scalar::<_, Value>(
        "SELECT value FROM system_settings WHERE setting_key=$1 FOR UPDATE",
    )
    .bind(FORWARDING_SETTINGS_KEY)
    .fetch_optional(&mut **transaction)
    .await?
    .ok_or(RepositoryError::NotFound)?;
    let settings = serde_json::from_value(value).map_err(|_| RepositoryError::Validation)?;
    validate_system_settings_input(&settings)?;
    Ok(settings)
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

pub(crate) fn system_settings_audit_value(value: &Value) -> Value {
    json!({
        "setting_key": FORWARDING_SETTINGS_KEY,
        "value": value,
    })
}

pub(crate) fn system_settings_view(
    record: SystemSettingsRecord,
) -> Result<SystemSettingsView, RepositoryError> {
    if record.setting_key != FORWARDING_SETTINGS_KEY {
        return Err(RepositoryError::Validation);
    }
    let settings: SystemSettingsInput =
        serde_json::from_value(record.value).map_err(|_| RepositoryError::Validation)?;
    validate_system_settings_input(&settings)?;
    Ok(SystemSettingsView {
        settings,
        updated_at: record.updated_at,
    })
}

pub(crate) fn validate_system_settings_input(
    input: &SystemSettingsInput,
) -> Result<reqwest::Url, RepositoryError> {
    let api_hosts = &input.api_hosts;
    let upstream = &input.upstream;
    let request_retry = &input.request_retry;
    let passive_health = &input.passive_health;
    let automatic_disable = &input.automatic_disable;
    let scheduled_testing = &input.scheduled_testing;
    let session_affinity = &input.session_affinity;
    let websocket = &input.websocket;
    let diagnostics = &input.diagnostics;
    let limits = &input.request_limits;
    let sync = &input.models_sync;
    let url = reqwest::Url::parse(&sync.api_url).map_err(|_| RepositoryError::Validation)?;
    if !(1..=64 * 1024 * 1024).contains(&diagnostics.max_response_body_bytes)
        || !(1..=4 * 1024 * 1024).contains(&diagnostics.stream_tail_bytes)
        || !(1..=3650).contains(&diagnostics.retention_days)
        || [
            limits.proxy_body_bytes,
            limits.websocket_message_bytes,
            limits.image_edit_body_bytes,
            limits.image_edit_file_bytes,
        ]
        .iter()
        .any(|value| !(1..=1_073_741_824).contains(value))
        || limits.image_edit_file_bytes > limits.image_edit_body_bytes
        || sync.api_url.trim() != sync.api_url
        || sync.api_url.chars().count() > 2048
        || url.scheme() != "https"
        || url.host_str().is_none()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.fragment().is_some()
        || !(1..=300).contains(&sync.request_timeout_seconds)
        || !(1..=134_217_728).contains(&sync.max_response_bytes)
        || !(1..=16_777_216).contains(&sync.max_model_metadata_bytes)
        || !(1..=10_000).contains(&sync.max_selections)
        || !valid_api_hosts(api_hosts)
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
        || !valid_session_affinity_input(session_affinity)
        || websocket.max_idle_connections > 4_096
        || websocket.idle_timeout_seconds == 0
        || websocket.idle_timeout_seconds > 3_600
        || websocket.max_connection_age_seconds < 60
        || websocket.max_connection_age_seconds > 3_600
        || websocket.idle_timeout_seconds >= websocket.max_connection_age_seconds
    {
        return Err(RepositoryError::Validation);
    }
    Ok(url)
}

pub(super) fn valid_retryable_status_codes(statuses: &[u16]) -> bool {
    statuses.len() <= 100
        && statuses.iter().all(|status| (400..=599).contains(status))
        && statuses.iter().collect::<HashSet<_>>().len() == statuses.len()
}

pub fn valid_api_hosts(api_hosts: &[String]) -> bool {
    if api_hosts.len() > 32 {
        return false;
    }
    let mut unique_hosts = HashSet::new();
    api_hosts.iter().all(|api_host| {
        if api_host.trim() != api_host || api_host.is_empty() || api_host.chars().count() > 2_048 {
            return false;
        }
        let Ok(url) = reqwest::Url::parse(api_host) else {
            return false;
        };
        if !matches!(url.scheme(), "http" | "https")
            || url.host_str().is_none()
            || !url.username().is_empty()
            || url.password().is_some()
            || url.query().is_some()
            || url.fragment().is_some()
        {
            return false;
        }
        unique_hosts.insert(url.to_string())
    })
}

pub(super) fn valid_session_affinity_input(input: &SystemSessionAffinitySettingsInput) -> bool {
    if input.max_entries == 0
        || input.max_entries > 1_000_000
        || input.default_ttl_seconds == 0
        || input.default_ttl_seconds > 7 * 24 * 60 * 60
        || input.rules.len() > 64
    {
        return false;
    }
    let mut names = HashSet::new();
    input.rules.iter().all(|rule| {
        let name = rule.name.trim();
        name.chars().count() <= 64
            && !name.is_empty()
            && names.insert(name.to_lowercase())
            && !rule.api_formats.is_empty()
            && rule.api_formats.iter().collect::<HashSet<_>>().len() == rule.api_formats.len()
            && rule.api_formats.iter().all(|format| {
                matches!(
                    format.as_str(),
                    "open_ai_chat_completions" | "open_ai_responses"
                )
            })
            && rule.model_regex.len() <= 8
            && rule.model_regex.iter().collect::<HashSet<_>>().len() == rule.model_regex.len()
            && rule
                .model_regex
                .iter()
                .all(|pattern| valid_session_affinity_regex(pattern))
            && rule
                .value_regex
                .as_deref()
                .is_none_or(valid_session_affinity_regex)
            && !rule.key_sources.is_empty()
            && rule.key_sources.len() <= 8
            && rule
                .key_sources
                .iter()
                .all(valid_session_affinity_key_source)
            && rule
                .ttl_seconds
                .is_none_or(|ttl| ttl > 0 && ttl <= 7 * 24 * 60 * 60)
    })
}

pub(super) fn valid_session_affinity_regex(pattern: &str) -> bool {
    !pattern.is_empty() && pattern.chars().count() <= 256 && Regex::new(pattern).is_ok()
}

pub(super) fn valid_session_affinity_key_source(
    source: &SystemSessionAffinityKeySourceInput,
) -> bool {
    match source {
        SystemSessionAffinityKeySourceInput::RequestHeader { name } => {
            HeaderName::from_bytes(name.trim().as_bytes()).is_ok_and(|name| {
                crate::request_policy::client_header_allowed(&name)
                    && !matches!(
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
                    )
            })
        }
        SystemSessionAffinityKeySourceInput::JsonPointer { pointer } => {
            let pointer = pointer.trim();
            pointer.chars().count() <= 256 && valid_session_affinity_json_pointer(pointer)
        }
    }
}

pub(super) fn valid_session_affinity_json_pointer(pointer: &str) -> bool {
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
