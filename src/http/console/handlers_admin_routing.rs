use std::collections::HashMap;

use super::*;

pub(super) async fn get_topology_summary(
    State(state): State<ConsoleState>,
) -> Result<Json<TopologySummaryResponse>, ConsoleError> {
    let topology = state.coordinator.topology().await?;
    let models = state.coordinator.admin_models().await?;
    let profiles = state.coordinator.routing_profiles().await?;
    let credentials = state.coordinator.upstream_credentials().await?;

    let active_groups: Vec<_> = topology
        .routing_groups
        .iter()
        .filter(|group| group.deleted_at.is_none())
        .collect();
    let active_accesses: Vec<_> = topology
        .upstream_accesses
        .iter()
        .filter(|access| access.deleted_at.is_none())
        .collect();
    let active_channels: Vec<_> = topology
        .logical_channels
        .iter()
        .filter(|channel| channel.deleted_at.is_none())
        .collect();
    let active_capabilities: Vec<_> = topology
        .channel_capabilities
        .iter()
        .filter(|capability| capability.deleted_at.is_none())
        .collect();

    let group_names: HashMap<Uuid, &str> = active_groups
        .iter()
        .map(|group| (group.id, group.name.as_str()))
        .collect();
    let access_map: HashMap<Uuid, &crate::persistence::UpstreamAccessRecord> = active_accesses
        .iter()
        .map(|access| (access.id, *access))
        .collect();
    let credential_names: HashMap<Uuid, &str> = credentials
        .iter()
        .map(|credential| (credential.id, credential.name.as_str()))
        .collect();

    let mut group_channel_counts: HashMap<Uuid, (usize, usize)> = HashMap::new();
    for channel in &active_channels {
        let entry = group_channel_counts.entry(channel.group_id).or_default();
        entry.0 += 1;
        if channel.enabled {
            entry.1 += 1;
        }
    }

    let mut channel_capability_counts: HashMap<Uuid, (usize, usize)> = HashMap::new();
    for capability in &active_capabilities {
        let entry = channel_capability_counts
            .entry(capability.channel_id)
            .or_default();
        entry.0 += 1;
        if capability.settings.enabled && !capability.auto_disabled {
            entry.1 += 1;
        }
    }

    let profile_by_model: HashMap<Uuid, Uuid> = profiles
        .iter()
        .map(|profile| (profile.model_id, profile.id))
        .collect();
    let mut rule_counts_by_profile: HashMap<Uuid, (usize, usize)> = HashMap::new();
    for rule in &topology.operation_rules {
        let entry = rule_counts_by_profile
            .entry(rule.model_routing_profile_id)
            .or_default();
        entry.0 += 1;
        if rule.enabled {
            entry.1 += 1;
        }
    }

    let counts = TopologyCounts {
        models: models.len(),
        routing_profiles: profiles.len(),
        operation_rules: topology.operation_rules.len(),
        routing_groups: active_groups.len(),
        logical_channels: active_channels.len(),
        channel_capabilities: active_capabilities.len(),
        upstream_accesses: active_accesses.len(),
        upstream_credentials: credentials.len(),
    };

    let groups = active_groups
        .into_iter()
        .map(|group| {
            let (channel_count, enabled_channel_count) = group_channel_counts
                .get(&group.id)
                .copied()
                .unwrap_or_default();
            TopologyGroupSummary {
                id: group.id,
                name: group.name.clone(),
                enabled: group.enabled,
                channel_count,
                enabled_channel_count,
            }
        })
        .collect();

    let channels = active_channels
        .into_iter()
        .map(|channel| {
            let access = access_map.get(&channel.access_id).copied();
            let (capability_count, enabled_capability_count) = channel_capability_counts
                .get(&channel.id)
                .copied()
                .unwrap_or_default();
            TopologyChannelSummary {
                id: channel.id,
                name: channel.name.clone(),
                enabled: channel.enabled,
                group_id: channel.group_id,
                group_name: group_names
                    .get(&channel.group_id)
                    .copied()
                    .unwrap_or_default()
                    .to_owned(),
                access_id: channel.access_id,
                access_name: access.map(|a| a.name.clone()).unwrap_or_default(),
                connector_kind: access.map(|a| a.connector_kind),
                credential_id: channel.credential_id,
                credential_name: channel
                    .credential_id
                    .and_then(|id| credential_names.get(&id).copied())
                    .map(ToOwned::to_owned),
                capability_count,
                enabled_capability_count,
            }
        })
        .collect();

    let model_summaries = models
        .into_iter()
        .map(|model| {
            let profile_id = profile_by_model.get(&model.id).copied();
            let (operation_rule_count, enabled_operation_rule_count) = profile_id
                .and_then(|id| rule_counts_by_profile.get(&id).copied())
                .unwrap_or_default();
            TopologyModelSummary {
                id: model.id,
                display_name: model.display_name,
                source_model_id: model.source_model_id,
                enabled: model.enabled,
                has_routing_profile: profile_id.is_some(),
                operation_rule_count,
                enabled_operation_rule_count,
            }
        })
        .collect();

    Ok(Json(TopologySummaryResponse {
        counts,
        groups,
        channels,
        models: model_summaries,
    }))
}

pub(super) async fn discover_channel_models(
    State(state): State<ConsoleState>,
    Json(input): Json<ChannelModelDiscoveryInput>,
) -> Result<Json<ChannelModelDiscoveryResponse>, ConsoleError> {
    let credential = match input.credential_id {
        Some(id) => Some(
            state
                .coordinator
                .upstream_credential_detail(id)
                .await?
                .ok_or(ConsoleError::NotFound)?,
        ),
        None => None,
    };
    if let Some(detail) = credential
        .as_ref()
        .filter(|detail| detail.credential.provider_managed)
    {
        let models = state
            .codex_connector
            .discover_models(detail.credential.id)
            .await?;
        return Ok(Json(ChannelModelDiscoveryResponse { models }));
    }
    Ok(Json(
        state.channel_models.discover(input, credential).await?,
    ))
}

pub(super) async fn list_upstream_accesses(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::UpstreamAccessRecord>>, ConsoleError> {
    Ok(Json(
        state
            .coordinator
            .topology()
            .await?
            .upstream_accesses
            .into_iter()
            .filter(|access| access.deleted_at.is_none())
            .collect(),
    ))
}

pub(super) async fn get_upstream_access(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let access = state
        .coordinator
        .topology()
        .await?
        .upstream_accesses
        .into_iter()
        .find(|access| access.id == id && access.deleted_at.is_none())
        .ok_or(ConsoleError::NotFound)?;
    resource_response(to_json(access))
}

pub(super) async fn create_upstream_access(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<crate::persistence::UpstreamAccessInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::CreateUpstreamAccess(input),
    )
    .await
}

pub(super) async fn update_upstream_access(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<crate::persistence::UpstreamAccessInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateUpstreamAccess {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn canonical_topology(
    state: &ConsoleState,
) -> Result<crate::persistence::UpstreamTopologyRecords, ConsoleError> {
    Ok(state.coordinator.topology().await?)
}

pub(super) async fn list_routing_groups(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::RoutingGroupRecord>>, ConsoleError> {
    Ok(Json(
        canonical_topology(&state)
            .await?
            .routing_groups
            .into_iter()
            .filter(|group| group.deleted_at.is_none())
            .collect(),
    ))
}

pub(super) async fn get_routing_group(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let group = canonical_topology(&state)
        .await?
        .routing_groups
        .into_iter()
        .find(|group| group.id == id && group.deleted_at.is_none())
        .ok_or(ConsoleError::NotFound)?;
    resource_response(to_json(group))
}

pub(super) async fn create_routing_group(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<crate::persistence::RoutingGroupInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::SaveRoutingGroup {
            id: Uuid::new_v4(),
            input,
            expected: None,
        },
    )
    .await
}

pub(super) async fn update_routing_group(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<crate::persistence::RoutingGroupInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::SaveRoutingGroup {
            id,
            input,
            expected: Some(if_match(&headers)?),
        },
    )
    .await
}

pub(super) async fn delete_routing_group(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteRoutingGroup {
            id,
            expected: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn list_logical_channels(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::LogicalChannelRecord>>, ConsoleError> {
    Ok(Json(
        canonical_topology(&state)
            .await?
            .logical_channels
            .into_iter()
            .filter(|channel| channel.deleted_at.is_none())
            .collect(),
    ))
}

pub(super) async fn get_logical_channel(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let channel = canonical_topology(&state)
        .await?
        .logical_channels
        .into_iter()
        .find(|channel| channel.id == id && channel.deleted_at.is_none())
        .ok_or(ConsoleError::NotFound)?;
    resource_response(to_json(channel))
}

#[derive(Serialize)]
pub(super) struct LogicalChannelWorkspaceResponse {
    channel: crate::persistence::LogicalChannelRecord,
    channel_etag: String,
    capabilities: Vec<crate::persistence::ChannelCapabilityRecord>,
}

pub(super) async fn get_logical_channel_workspace(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Json<LogicalChannelWorkspaceResponse>, ConsoleError> {
    let topology = canonical_topology(&state).await?;
    let channel = topology
        .logical_channels
        .into_iter()
        .find(|channel| channel.id == id && channel.deleted_at.is_none())
        .ok_or(ConsoleError::NotFound)?;
    let channel_etag = etag(channel.updated_at);
    let capabilities = topology
        .channel_capabilities
        .into_iter()
        .filter(|capability| capability.channel_id == id && capability.deleted_at.is_none())
        .collect();
    Ok(Json(LogicalChannelWorkspaceResponse {
        channel,
        channel_etag,
        capabilities,
    }))
}

pub(super) async fn create_logical_channel(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<crate::persistence::LogicalChannelInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::SaveLogicalChannel {
            id: Uuid::new_v4(),
            input,
            expected: None,
        },
    )
    .await
}

pub(super) async fn update_logical_channel(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<crate::persistence::LogicalChannelInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::SaveLogicalChannel {
            id,
            input,
            expected: Some(if_match(&headers)?),
        },
    )
    .await
}

pub(super) async fn delete_logical_channel(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteLogicalChannel {
            id,
            expected: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn list_channel_capabilities(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::ChannelCapabilityRecord>>, ConsoleError> {
    Ok(Json(
        canonical_topology(&state)
            .await?
            .channel_capabilities
            .into_iter()
            .filter(|capability| capability.deleted_at.is_none())
            .collect(),
    ))
}

pub(super) async fn get_channel_capability(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let capability = canonical_topology(&state)
        .await?
        .channel_capabilities
        .into_iter()
        .find(|capability| capability.id == id && capability.deleted_at.is_none())
        .ok_or(ConsoleError::NotFound)?;
    resource_response(to_json(capability))
}

pub(super) async fn create_channel_capability(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<crate::persistence::ChannelCapabilityInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::SaveChannelCapability {
            id: Uuid::new_v4(),
            input,
            expected: None,
        },
    )
    .await
}

pub(super) async fn update_channel_capability(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<crate::persistence::ChannelCapabilityInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::SaveChannelCapability {
            id,
            input,
            expected: Some(if_match(&headers)?),
        },
    )
    .await
}

pub(super) async fn delete_channel_capability(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteChannelCapability {
            id,
            expected: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn update_capabilities_batch(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<crate::persistence::ChannelBatchUpdateInput>,
) -> Result<Json<CapabilityBatchUpdateResponse>, ConsoleError> {
    let result = state
        .coordinator
        .update_channels_batch(principal.user_id(), input)
        .await?;
    Ok(Json(CapabilityBatchUpdateResponse {
        updated_ids: result.updated_ids,
        correlation_id: result.correlation_id,
    }))
}

#[derive(Serialize)]
pub(super) struct CapabilityBatchUpdateResponse {
    pub(super) updated_ids: Vec<Uuid>,
    pub(super) correlation_id: Uuid,
}

pub(super) async fn recover_capability(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::RecoverChannel {
            id,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

/// Projects one rule and its tier graph into the atomic input shape the Console
/// edits, plus the version fields used for `ETag`/`If-Match`.
pub(super) fn operation_rule_view(
    topology: &crate::persistence::UpstreamTopologyRecords,
    rule: &crate::persistence::OperationRuleRecord,
) -> serde_json::Value {
    let mut value = to_json(crate::persistence::upstream_topology::rules::rule_input(
        topology, rule,
    ));
    let object = value
        .as_object_mut()
        .expect("operation rule input serializes to an object");
    object.insert("id".into(), to_json(rule.id));
    object.insert("created_at".into(), to_json(rule.created_at));
    object.insert("updated_at".into(), to_json(rule.updated_at));
    value
}

pub(super) async fn list_operation_rules(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<serde_json::Value>>, ConsoleError> {
    let topology = canonical_topology(&state).await?;
    Ok(Json(
        topology
            .operation_rules
            .iter()
            .map(|rule| operation_rule_view(&topology, rule))
            .collect(),
    ))
}

pub(super) async fn list_routing_profiles(
    State(state): State<ConsoleState>,
) -> Result<
    Json<Vec<crate::persistence::upstream_topology::profiles::RoutingProfileView>>,
    ConsoleError,
> {
    Ok(Json(state.coordinator.routing_profiles().await?))
}

pub(super) async fn get_routing_profile(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let profile = state
        .coordinator
        .routing_profiles()
        .await?
        .into_iter()
        .find(|profile| profile.id == id)
        .ok_or(ConsoleError::NotFound)?;
    resource_response(to_json(profile))
}

pub(super) async fn get_operation_rule(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let topology = canonical_topology(&state).await?;
    let rule = topology
        .operation_rules
        .iter()
        .find(|rule| rule.id == id)
        .ok_or(ConsoleError::NotFound)?;
    resource_response(operation_rule_view(&topology, rule))
}

pub(super) async fn create_operation_rule(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<crate::persistence::OperationRuleInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::SaveOperationRule {
            id: Uuid::new_v4(),
            input,
            expected_updated_at: None,
        },
    )
    .await
}

pub(super) async fn update_operation_rule(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<crate::persistence::OperationRuleInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::SaveOperationRule {
            id,
            input,
            expected_updated_at: Some(if_match(&headers)?),
        },
    )
    .await
}

pub(super) async fn list_upstream_credentials(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::UpstreamCredentialView>>, ConsoleError> {
    Ok(Json(state.coordinator.upstream_credentials().await?))
}

pub(super) async fn get_upstream_credential(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let detail = state
        .coordinator
        .upstream_credential_detail(id)
        .await?
        .ok_or(ConsoleError::NotFound)?;
    resource_response(to_json(detail))
}

pub(super) async fn create_upstream_credential(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<crate::persistence::UpstreamCredentialInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::CreateUpstreamCredential(input),
    )
    .await
}

pub(super) async fn update_upstream_credential(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<crate::persistence::UpstreamCredentialInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateUpstreamCredential {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn delete_upstream_credential(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteUpstreamCredential {
            id,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn list_codex_credentials(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<CodexCredentialView>>, ConsoleError> {
    Ok(Json(state.codex_connector.list_credentials().await?))
}

pub(super) async fn start_codex_oauth(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<CodexOauthStartInput>,
) -> Result<(StatusCode, Json<CodexOauthStartResponse>), ConsoleError> {
    let response = state
        .codex_connector
        .start_oauth(principal.user_id(), input)
        .await?;
    Ok((StatusCode::CREATED, Json(response)))
}

pub(super) async fn complete_codex_oauth(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(flow_id): Path<Uuid>,
    Json(input): Json<CodexOauthCompleteInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    let result = state
        .codex_connector
        .complete_oauth(principal.user_id(), flow_id, input)
        .await?;
    let status = if result.action == "create" {
        StatusCode::CREATED
    } else {
        StatusCode::OK
    };
    Ok((status, Json(mutation_response(result))))
}

pub(super) async fn import_codex_credential(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<CodexCredentialImportInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    let result = state
        .codex_connector
        .import_credential(principal.user_id(), input)
        .await?;
    let status = if result.action == "create" {
        StatusCode::CREATED
    } else {
        StatusCode::OK
    };
    Ok((status, Json(mutation_response(result))))
}

pub(super) async fn export_codex_credentials(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<CodexCredentialExportInput>,
) -> Result<Json<CodexCredentialExportBundle>, ConsoleError> {
    Ok(Json(
        state
            .codex_connector
            .export_credentials(principal.user_id(), input)
            .await?,
    ))
}

pub(super) async fn update_codex_credentials_batch(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<CodexCredentialBatchInput>,
) -> Result<Json<CodexCredentialBatchResponse>, ConsoleError> {
    let result = state
        .codex_connector
        .update_credentials_batch(principal.user_id(), input)
        .await?;
    Ok(Json(CodexCredentialBatchResponse {
        updated_ids: result.updated_ids,
        correlation_id: result.correlation_id,
    }))
}

pub(super) async fn update_codex_credential(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(channel_id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<CodexCredentialUpdateInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let result = state
        .codex_connector
        .update_credential(principal.user_id(), channel_id, input, if_match(&headers)?)
        .await?;
    Ok(Json(mutation_response(result)))
}

pub(super) async fn delete_codex_credential(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(channel_id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let result = state
        .codex_connector
        .delete_credential(principal.user_id(), channel_id, if_match(&headers)?)
        .await?;
    Ok(Json(mutation_response(result)))
}

pub(super) async fn get_codex_credential(
    State(state): State<ConsoleState>,
    Path(channel_id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let value = state
        .codex_connector
        .credential(channel_id)
        .await?
        .map(to_json)
        .ok_or(ConsoleError::NotFound)?;
    resource_response(value)
}

pub(super) async fn refresh_codex_credential(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(channel_id): Path<Uuid>,
) -> Result<StatusCode, ConsoleError> {
    state
        .codex_connector
        .refresh_credential(principal.user_id(), channel_id)
        .await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) async fn refresh_codex_quota(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(channel_id): Path<Uuid>,
) -> Result<StatusCode, ConsoleError> {
    state
        .codex_connector
        .refresh_quota(principal.user_id(), channel_id)
        .await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) async fn get_codex_quota_window_history(
    State(state): State<ConsoleState>,
    Path(channel_id): Path<Uuid>,
    Query(query): Query<CodexQuotaWindowHistoryQuery>,
) -> Result<Json<CodexQuotaWindowHistory>, ConsoleError> {
    Ok(Json(
        state
            .codex_connector
            .quota_window_history(channel_id, query.limit.unwrap_or(100))
            .await?,
    ))
}

pub(super) async fn reset_codex_quota(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(channel_id): Path<Uuid>,
) -> Result<Json<CodexQuotaResetResponse>, ConsoleError> {
    Ok(Json(
        state
            .codex_connector
            .reset_quota(principal.user_id(), channel_id)
            .await?,
    ))
}

pub(super) async fn create_rule(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<ModelRuleCreateInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(&state, principal, ControlPlaneMutation::CreateRule(input)).await
}
