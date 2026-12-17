use super::*;

pub(super) async fn list_proxies(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::ControlPlaneProxy>>, ConsoleError> {
    Ok(Json(state.coordinator.admin_proxies().await?))
}

pub(super) async fn create_proxy(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<ProxyCreateInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(&state, principal, ControlPlaneMutation::CreateProxy(input)).await
}

pub(super) async fn test_proxy(
    State(state): State<ConsoleState>,
    Json(input): Json<ProxyTestInput>,
) -> Result<Json<ProxyTestResponse>, ConsoleError> {
    Ok(Json(state.proxy_tests.test(input).await?))
}

pub(super) async fn get_proxy(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    admin_resource_response(state.coordinator.admin_proxy(id).await?)
}

pub(super) async fn update_proxy(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<ProxyInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateProxy {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn delete_proxy(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteProxy {
            id,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn list_config_templates(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::ControlPlaneConfigTemplate>>, ConsoleError> {
    Ok(Json(state.coordinator.admin_config_templates().await?))
}

pub(super) async fn create_config_template(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<ConfigTemplateCreateInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::CreateConfigTemplate(input),
    )
    .await
}

pub(super) async fn get_config_template(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let value = state
        .coordinator
        .config_template_detail(id)
        .await?
        .map(to_json)
        .ok_or(ConsoleError::NotFound)?;
    resource_response(value)
}

pub(super) async fn update_config_template(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<ConfigTemplateInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateConfigTemplate {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn list_all_request_logs(
    State(state): State<ConsoleState>,
    Query(query): Query<LogQuery>,
) -> Result<Json<PageResult<crate::persistence::ConsoleRequestLog>>, ConsoleError> {
    Ok(Json(
        state.request_logs.list_all(query.into_filter()).await?,
    ))
}

pub(super) async fn get_request_log(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Json<crate::persistence::ConsoleRequestLog>, ConsoleError> {
    state
        .request_logs
        .get(id)
        .await?
        .map(Json)
        .ok_or(ConsoleError::NotFound)
}

pub(super) async fn get_request_log_diagnostics(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Json<serde_json::Value>, ConsoleError> {
    state
        .diagnostics
        .read_record(id)
        .await
        .map_err(|_| ConsoleError::Internal)?
        .map(Json)
        .ok_or(ConsoleError::NotFound)
}

pub(super) async fn get_channel_group_status(
    State(state): State<ConsoleState>,
    Query(query): Query<ChannelGroupStatusQuery>,
) -> Result<Json<crate::persistence::ChannelGroupStatusReport>, ConsoleError> {
    let window = match query.window.as_deref().unwrap_or("24h") {
        "24h" => ChannelGroupStatusWindow::Last24Hours,
        "3d" => ChannelGroupStatusWindow::Last3Days,
        "7d" => ChannelGroupStatusWindow::Last7Days,
        _ => return Err(ConsoleError::Validation),
    };
    Ok(Json(state.request_logs.channel_group_status(window).await?))
}

pub(super) async fn get_own_cost_summary(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Query(query): Query<CostSummaryQuery>,
) -> Result<Json<crate::persistence::CostStatisticsSummary>, ConsoleError> {
    Ok(Json(
        state
            .request_logs
            .metering()
            .own_cost_summary(
                principal.user_id(),
                query.started_after,
                query.started_before,
            )
            .await?,
    ))
}

pub(super) async fn get_own_cost_statistics(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Query(query): Query<CostStatisticsQuery>,
) -> Result<Json<crate::persistence::CostStatisticsReport>, ConsoleError> {
    if query.user_id.is_some() || query.channel_id.is_some() {
        return Err(ConsoleError::Validation);
    }
    cost_statistics(&state, query, Some(principal.user_id()), false).await
}

pub(super) async fn get_system_cost_statistics(
    State(state): State<ConsoleState>,
    Query(query): Query<CostStatisticsQuery>,
) -> Result<Json<crate::persistence::CostStatisticsReport>, ConsoleError> {
    let user_id = query.user_id;
    cost_statistics(&state, query, user_id, true).await
}

pub(super) async fn cost_statistics(
    state: &ConsoleState,
    query: CostStatisticsQuery,
    user_id: Option<Uuid>,
    include_channel_details: bool,
) -> Result<Json<crate::persistence::CostStatisticsReport>, ConsoleError> {
    let ended_at = query.started_before.unwrap_or_else(Utc::now);
    let started_at = query
        .started_after
        .unwrap_or_else(|| ended_at - chrono::Duration::days(7));
    let granularity = match query.granularity.as_deref().unwrap_or("day") {
        "hour" => StatisticsGranularity::Hour,
        "day" => StatisticsGranularity::Day,
        _ => return Err(ConsoleError::Validation),
    };
    Ok(Json(
        state
            .request_logs
            .metering()
            .cost_statistics(CostStatisticsFilter {
                started_at,
                ended_at,
                granularity,
                user_id,
                api_key_id: query.api_key_id,
                channel_id: query.channel_id,
                include_channel_details,
            })
            .await?,
    ))
}

pub(super) async fn get_spend_leaderboard(
    State(state): State<ConsoleState>,
    Query(query): Query<SpendLeaderboardQuery>,
) -> Result<Json<crate::persistence::SpendLeaderboardReport>, ConsoleError> {
    let period = match query.period.as_deref().unwrap_or("day") {
        "day" => SpendLeaderboardPeriod::Day,
        "week" => SpendLeaderboardPeriod::Week,
        "month" => SpendLeaderboardPeriod::Month,
        _ => return Err(ConsoleError::Validation),
    };
    let limit = query.limit.unwrap_or(50);
    let period_start = query
        .period_start
        .unwrap_or_else(|| period.current_start_at(Utc::now()));
    Ok(Json(
        state
            .request_logs
            .metering()
            .spend_leaderboard(SpendLeaderboardFilter {
                period,
                period_start,
                limit,
            })
            .await?,
    ))
}

pub(super) async fn list_audit_logs(
    State(state): State<ConsoleState>,
    Query(query): Query<AuditLogQuery>,
) -> Result<Json<PageResult<crate::persistence::ConsoleAuditLog>>, ConsoleError> {
    let options = PageOptions {
        limit: query.limit,
        cursor: query.cursor,
        q: query.q,
    };
    Ok(Json(state.coordinator.audit_logs(options).await?))
}

pub(super) async fn list_connector_plugins(
    State(state): State<ConsoleState>,
) -> Json<serde_json::Value> {
    Json(to_json(state.coordinator.connector_plugins()))
}

pub(super) async fn get_system_settings(
    State(state): State<ConsoleState>,
) -> Result<Response, ConsoleError> {
    let settings = state.coordinator.system_settings().await?;
    let updated_at = settings.updated_at;
    let mut response = Json(settings).into_response();
    response.headers_mut().insert(
        header::ETAG,
        HeaderValue::from_str(&etag(updated_at)).expect("ETag is valid"),
    );
    Ok(response)
}

pub(super) async fn get_session_affinity_cache(
    State(state): State<ConsoleState>,
) -> Json<crate::routing::SessionAffinityCacheSnapshot> {
    Json(state.coordinator.session_affinity_cache())
}

pub(super) async fn clear_session_affinity_cache(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Query(query): Query<SessionAffinityCacheQuery>,
) -> Result<Json<crate::routing::SessionAffinityCacheClearResult>, ConsoleError> {
    let rule_name = query
        .rule_name
        .as_deref()
        .map(str::trim)
        .filter(|name| !name.is_empty());
    if query.rule_name.is_some() && rule_name.is_none() {
        return Err(ConsoleError::Validation);
    }
    let result = state
        .coordinator
        .clear_session_affinity_cache(rule_name)
        .ok_or(ConsoleError::NotFound)?;
    tracing::info!(
        actor_user_id = %principal.user_id(),
        rule_name,
        cleared_entries = result.cleared_entries,
        "session affinity cache cleared"
    );
    Ok(Json(result))
}

pub(super) async fn get_system_load(State(state): State<ConsoleState>) -> Json<SystemLoadReport> {
    Json(state.system_metrics.snapshot().await)
}

pub(super) async fn search_console_entities(
    State(state): State<ConsoleState>,
    Query(query): Query<ConsoleSearchQuery>,
) -> Result<Json<ConsoleSearchResponse>, ConsoleError> {
    let limit = query.limit.unwrap_or(12).clamp(1, 20);
    let q = query.q.as_deref().map(str::trim).unwrap_or("");
    if q.is_empty() {
        return Ok(Json(ConsoleSearchResponse { items: Vec::new() }));
    }
    let needle = q.to_lowercase();

    let models = state.coordinator.admin_models().await?;
    let topology = state.coordinator.topology().await?;
    let credentials = state.coordinator.upstream_credentials().await?;
    let users = state
        .coordinator
        .admin_users(UserListFilter {
            page: PageOptions {
                limit: Some(limit as i64),
                cursor: None,
                q: Some(q.to_owned()),
            },
            role: None,
            status: None,
            user_group_id: None,
        })
        .await?;

    let group_names: std::collections::HashMap<Uuid, &str> = topology
        .routing_groups
        .iter()
        .filter(|group| group.deleted_at.is_none())
        .map(|group| (group.id, group.name.as_str()))
        .collect();

    let mut items = Vec::new();

    for model in models {
        if items.len() >= limit {
            break;
        }
        if model.display_name.to_lowercase().contains(&needle)
            || model.source_model_id.to_lowercase().contains(&needle)
        {
            items.push(ConsoleSearchItem {
                kind: "model",
                id: model.id,
                title: model.display_name,
                subtitle: Some(model.source_model_id),
                href: format!("/admin/models?model={}", model.id),
            });
        }
    }

    for channel in topology
        .logical_channels
        .iter()
        .filter(|channel| channel.deleted_at.is_none())
    {
        if items.len() >= limit {
            break;
        }
        if channel.name.to_lowercase().contains(&needle) {
            items.push(ConsoleSearchItem {
                kind: "logical_channel",
                id: channel.id,
                title: channel.name.clone(),
                subtitle: group_names
                    .get(&channel.group_id)
                    .copied()
                    .map(ToOwned::to_owned),
                href: format!("/admin/routing/logical-channels/{}", channel.id),
            });
        }
    }

    for group in topology
        .routing_groups
        .iter()
        .filter(|group| group.deleted_at.is_none())
    {
        if items.len() >= limit {
            break;
        }
        if group.name.to_lowercase().contains(&needle) {
            items.push(ConsoleSearchItem {
                kind: "routing_group",
                id: group.id,
                title: group.name.clone(),
                subtitle: None,
                href: format!("/admin/routing/groups/{}", group.id),
            });
        }
    }

    for access in topology
        .upstream_accesses
        .iter()
        .filter(|access| access.deleted_at.is_none())
    {
        if items.len() >= limit {
            break;
        }
        if access.name.to_lowercase().contains(&needle)
            || access.base_url.to_lowercase().contains(&needle)
        {
            items.push(ConsoleSearchItem {
                kind: "upstream_access",
                id: access.id,
                title: access.name.clone(),
                subtitle: Some(access.base_url.clone()),
                href: format!("/admin/routing/accesses/{}", access.id),
            });
        }
    }

    for credential in credentials {
        if items.len() >= limit {
            break;
        }
        if credential.name.to_lowercase().contains(&needle) {
            items.push(ConsoleSearchItem {
                kind: "upstream_credential",
                id: credential.id,
                title: credential.name,
                subtitle: Some(credential.kind),
                href: format!("/admin/routing/upstream-credentials/{}", credential.id),
            });
        }
    }

    for user in users.items {
        if items.len() >= limit {
            break;
        }
        items.push(ConsoleSearchItem {
            kind: "user",
            id: user.id,
            title: user.display_name,
            subtitle: user.email,
            href: format!("/admin/users/{}", user.id),
        });
    }

    Ok(Json(ConsoleSearchResponse { items }))
}

pub(super) struct SettingsPatch<T>(T);

impl<T: serde::de::DeserializeOwned> axum::extract::FromRequest<ConsoleState> for SettingsPatch<T> {
    type Rejection = Response;

    async fn from_request(request: Request, state: &ConsoleState) -> Result<Self, Self::Rejection> {
        match Json::<T>::from_request(request, state).await {
            Ok(Json(patch)) => Ok(Self(patch)),
            Err(JsonRejection::JsonDataError(_) | JsonRejection::JsonSyntaxError(_)) => {
                Err(ConsoleError::Validation.into_response())
            }
            Err(other) => Err(other.into_response()),
        }
    }
}

async fn apply_system_settings_patch<F>(
    state: ConsoleState,
    principal: ConsolePrincipal,
    headers: HeaderMap,
    mutate_fn: F,
) -> Result<Json<MutationResponse>, ConsoleError>
where
    F: FnOnce(&mut SystemSettingsInput),
{
    let expected_updated_at = if_match(&headers)?;
    let mut input = state.coordinator.system_settings().await?.settings;
    mutate_fn(&mut input);
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateSystemSettings {
            input,
            expected_updated_at,
        },
    )
    .await
}

pub(super) async fn patch_system_settings_general(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemGeneralSettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.api_hosts = patch.api_hosts;
    })
    .await
}

pub(super) async fn patch_system_settings_upstream(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemUpstreamSettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.upstream = crate::persistence::SystemUpstreamSettingsInput {
            connect_timeout_seconds: patch.connect_timeout_seconds,
            response_header_timeout_seconds: patch.response_header_timeout_seconds,
            images_response_header_timeout_seconds: patch.images_response_header_timeout_seconds,
            standalone_web_search_response_header_timeout_seconds: patch
                .standalone_web_search_response_header_timeout_seconds,
            stream_idle_timeout_seconds: patch.stream_idle_timeout_seconds,
        };
    })
    .await
}

pub(super) async fn patch_system_settings_websocket(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemWebSocketSettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.websocket = crate::persistence::SystemWebSocketSettingsInput {
            max_idle_connections: patch.max_idle_connections,
            idle_timeout_seconds: patch.idle_timeout_seconds,
            max_connection_age_seconds: patch.max_connection_age_seconds,
        };
    })
    .await
}

pub(super) async fn patch_system_settings_reliability(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemReliabilitySettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.request_retry = crate::persistence::SystemRequestRetrySettingsInput {
            enabled: patch.request_retry.enabled,
            max_retries: patch.request_retry.max_retries,
            retryable_status_codes: patch.request_retry.retryable_status_codes,
        };
        input.passive_health = crate::persistence::SystemPassiveHealthSettingsInput {
            connection_failure_threshold: patch.passive_health.connection_failure_threshold,
            cooldown_seconds: patch.passive_health.cooldown_seconds,
        };
        input.automatic_disable = crate::persistence::SystemAutomaticDisableSettingsInput {
            enabled: patch.automatic_disable.enabled,
            error_status_codes: patch.automatic_disable.error_status_codes,
            error_message_keywords: patch.automatic_disable.error_message_keywords,
        };
    })
    .await
}

pub(super) async fn patch_system_settings_testing(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemScheduledTestingSettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.scheduled_testing = crate::persistence::SystemScheduledTestingSettingsInput {
            mode: patch.mode,
            auto_recover: patch.auto_recover,
            interval_minutes: patch.interval_minutes,
            prompt: patch.prompt,
        };
    })
    .await
}

pub(super) async fn patch_system_settings_affinity(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemSessionAffinitySettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.session_affinity = crate::persistence::SystemSessionAffinitySettingsInput {
            enabled: patch.enabled,
            max_entries: patch.max_entries,
            default_ttl_seconds: patch.default_ttl_seconds,
            rules: patch.rules.into_iter().map(Into::into).collect(),
        };
    })
    .await
}

pub(super) async fn patch_system_settings_diagnostics(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemDiagnosticsSettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.diagnostics = crate::persistence::SystemDiagnosticsSettingsInput {
            capture_anomalies: patch.capture_anomalies,
            capture_upstream_response: patch.capture_upstream_response,
            skip_image_operations: patch.skip_image_operations,
            max_response_body_bytes: patch.max_response_body_bytes,
            stream_tail_bytes: patch.stream_tail_bytes,
            retention_days: patch.retention_days,
        };
    })
    .await
}

pub(super) async fn patch_system_settings_request_limits(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemRequestLimitsSettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.request_limits = crate::persistence::SystemRequestLimitsSettingsInput {
            proxy_body_bytes: patch.proxy_body_bytes,
            websocket_message_bytes: patch.websocket_message_bytes,
            image_edit_body_bytes: patch.image_edit_body_bytes,
            image_edit_file_bytes: patch.image_edit_file_bytes,
        };
    })
    .await
}

pub(super) async fn patch_system_settings_models_sync(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    SettingsPatch(patch): SettingsPatch<SystemModelsSyncSettingsPatch>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    apply_system_settings_patch(state, principal, headers, |input| {
        input.models_sync = crate::persistence::SystemModelsSyncSettingsInput {
            api_url: patch.api_url,
            request_timeout_seconds: patch.request_timeout_seconds,
            max_response_bytes: patch.max_response_bytes,
            max_model_metadata_bytes: patch.max_model_metadata_bytes,
            max_selections: patch.max_selections,
        };
    })
    .await
}

pub(super) async fn reset_system_settings_section(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(section): Path<String>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let reset: fn(&mut SystemSettingsInput) = match section.as_str() {
        "general" => |input| input.api_hosts = Default::default(),
        "upstream" => |input| input.upstream = Default::default(),
        "websocket" => |input| input.websocket = Default::default(),
        "request-limits" => |input| input.request_limits = Default::default(),
        "reliability" => |input| {
            input.request_retry = Default::default();
            input.passive_health = Default::default();
            input.automatic_disable = Default::default();
        },
        "testing" => |input| input.scheduled_testing = Default::default(),
        "affinity" => |input| input.session_affinity = Default::default(),
        "diagnostics" => |input| input.diagnostics = Default::default(),
        "models-sync" => |input| input.models_sync = Default::default(),
        _ => return Err(ConsoleError::NotFound),
    };
    apply_system_settings_patch(state, principal, headers, reset).await
}

pub(super) async fn reload(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<Json<ReloadResponse>, ConsoleError> {
    Ok(Json(ReloadResponse {
        correlation_id: state.coordinator.manual_reload(principal.user_id()).await?,
    }))
}

pub(super) fn admin_resource_response<T: Serialize>(
    resource: Option<T>,
) -> Result<Response, ConsoleError> {
    resource_response(to_json(resource.ok_or(ConsoleError::NotFound)?))
}

pub(super) fn resource_response(value: serde_json::Value) -> Result<Response, ConsoleError> {
    let updated_at: DateTime<Utc> =
        serde_json::from_value(value["updated_at"].clone()).map_err(|_| ConsoleError::Internal)?;
    let mut response = Json(value).into_response();
    response.headers_mut().insert(
        header::ETAG,
        HeaderValue::from_str(&etag(updated_at)).expect("ETag is valid"),
    );
    Ok(response)
}

pub(super) fn to_json<T: Serialize>(value: T) -> serde_json::Value {
    serde_json::to_value(value).expect("Console DTO serializes")
}

pub(super) fn etag(updated_at: DateTime<Utc>) -> String {
    format!(
        "\"{}\"",
        updated_at.to_rfc3339_opts(chrono::SecondsFormat::Micros, true)
    )
}

pub(super) fn if_match(headers: &HeaderMap) -> Result<DateTime<Utc>, ConsoleError> {
    let value = headers
        .get(header::IF_MATCH)
        .and_then(|value| value.to_str().ok())
        .ok_or(ConsoleError::Validation)?;
    let value = value
        .strip_prefix('"')
        .and_then(|value| value.strip_suffix('"'))
        .ok_or(ConsoleError::Validation)?;
    if !value.ends_with('Z') {
        return Err(ConsoleError::Validation);
    }
    DateTime::parse_from_rfc3339(value)
        .map(|value| value.with_timezone(&Utc))
        .map_err(|_| ConsoleError::Validation)
}

pub(super) async fn mutate(
    state: &ConsoleState,
    principal: ConsolePrincipal,
    command: ControlPlaneMutation,
) -> Result<Json<MutationResponse>, ConsoleError> {
    if !principal.role().is_admin() {
        return Err(ConsoleError::Forbidden);
    }
    let result = state
        .coordinator
        .mutate(principal.user_id(), command)
        .await?;
    Ok(Json(mutation_response(result)))
}

pub(super) async fn mutate_created(
    state: &ConsoleState,
    principal: ConsolePrincipal,
    command: ControlPlaneMutation,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    let response = mutate(state, principal, command).await?;
    Ok((StatusCode::CREATED, response))
}

pub(super) fn mutation_response(result: crate::persistence::MutationResult) -> MutationResponse {
    MutationResponse {
        id: result.id,
        secret: result.created_secret,
        correlation_id: result
            .correlation_id
            .expect("published mutation has correlation id"),
    }
}
