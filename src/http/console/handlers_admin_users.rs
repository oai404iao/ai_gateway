use super::*;

pub(super) async fn list_users(
    State(state): State<ConsoleState>,
    Query(query): Query<UserListQuery>,
) -> Result<Json<PageResult<crate::persistence::ControlPlaneUser>>, ConsoleError> {
    if query
        .status
        .as_deref()
        .is_some_and(|status| !matches!(status, "invited" | "active" | "suspended" | "disabled"))
    {
        return Err(ConsoleError::Validation);
    }
    let filter = UserListFilter {
        page: PageOptions {
            limit: query.limit,
            cursor: query.cursor,
            q: query.q,
        },
        role: query.role,
        status: query.status,
        user_group_id: query.user_group_id,
    };
    Ok(Json(state.coordinator.admin_users(filter).await?))
}

pub(super) async fn invite_user(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<InviteUserRequest>,
) -> Result<(StatusCode, Json<InvitationResponse>), ConsoleError> {
    let invitation = state
        .auth
        .invite_user(
            principal,
            InviteUserInput {
                email: input.email,
                display_name: input.display_name,
                role: input.role,
                initial_balance_amount: input.initial_balance_amount,
                user_group_id: input.user_group_id,
                default_api_key_policy_id: input.default_api_key_policy_id,
            },
        )
        .await?;
    Ok((StatusCode::CREATED, Json(invitation_response(invitation))))
}

pub(super) fn invitation_response(invitation: IssuedInvitation) -> InvitationResponse {
    InvitationResponse {
        id: invitation.created.invitation_id,
        user_id: invitation.created.user_id,
        invitation_token: invitation.token,
        expires_at: invitation.created.expires_at,
        correlation_id: invitation.created.correlation_id,
    }
}

pub(super) async fn get_user(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    admin_resource_response(state.coordinator.admin_user(id).await?)
}

pub(super) async fn reissue_user_invitation(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
) -> Result<(StatusCode, Json<InvitationResponse>), ConsoleError> {
    let invitation = state.auth.reissue_invitation(principal, id).await?;
    Ok((StatusCode::CREATED, Json(invitation_response(invitation))))
}

pub(super) async fn issue_user_temporary_password(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    Json(input): Json<TemporaryPasswordInput>,
) -> Result<(StatusCode, Json<TemporaryPasswordResponse>), ConsoleError> {
    let issued = state
        .auth
        .issue_temporary_password(principal, id, input.current_password)
        .await?;
    Ok((
        StatusCode::CREATED,
        Json(temporary_password_response(issued)),
    ))
}

pub(super) fn temporary_password_response(
    issued: IssuedTemporaryPassword,
) -> TemporaryPasswordResponse {
    TemporaryPasswordResponse {
        user_id: issued.user_id,
        temporary_password: issued.temporary_password,
        expires_at: issued.expires_at,
        correlation_id: issued.correlation_id,
    }
}

pub(super) async fn update_user(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<UserUpdateInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateUser {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn delete_user(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteUser {
            id,
            deleted_by: principal.user_id(),
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn update_users_batch(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<UserBatchUpdateInput>,
) -> Result<Json<UserBatchUpdateResponse>, ConsoleError> {
    let result = state
        .coordinator
        .update_users_batch(principal.user_id(), input)
        .await?;
    Ok(Json(UserBatchUpdateResponse {
        updated_ids: result.updated_ids,
        correlation_id: result.correlation_id,
    }))
}

pub(super) async fn list_user_groups(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::ControlPlaneUserGroup>>, ConsoleError> {
    Ok(Json(state.coordinator.admin_user_groups().await?))
}

pub(super) async fn create_user_group(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<UserGroupInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::CreateUserGroup(input),
    )
    .await
}

pub(super) async fn get_user_group(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    admin_resource_response(state.coordinator.admin_user_group(id).await?)
}

pub(super) async fn update_user_group(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<UserGroupInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateUserGroup {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn delete_user_group(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteUserGroup {
            id,
            deleted_by: principal.user_id(),
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn list_registration_invitation_codes(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::RegistrationInvitationCode>>, ConsoleError> {
    Ok(Json(state.auth.registration_invitation_codes().await?))
}

pub(super) async fn create_registration_invitation_code(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<RegistrationInvitationCodeCreateRequest>,
) -> Result<(StatusCode, Json<RegistrationInvitationCodeCreateResponse>), ConsoleError> {
    let issued = state
        .auth
        .create_registration_invitation_code(
            principal,
            RegistrationInvitationCodeCreateInput {
                name: input.name,
                invitation_code: input.invitation_code,
                max_uses: input.max_uses,
                expires_at: input.expires_at,
                enabled: input.enabled,
                user_group_id: input.user_group_id,
                initial_balance_amount: input.initial_balance_amount,
            },
        )
        .await?;
    Ok((
        StatusCode::CREATED,
        Json(registration_invitation_code_create_response(issued)),
    ))
}

pub(super) fn registration_invitation_code_create_response(
    issued: IssuedRegistrationInvitationCode,
) -> RegistrationInvitationCodeCreateResponse {
    RegistrationInvitationCodeCreateResponse {
        id: issued.id,
        invitation_code: issued.invitation_code,
        correlation_id: issued.correlation_id,
    }
}

pub(super) async fn get_registration_invitation_code(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let code = state
        .auth
        .registration_invitation_code(id)
        .await?
        .ok_or(ConsoleError::NotFound)?;
    let updated_at = code.updated_at;
    let mut response = Json(code).into_response();
    response.headers_mut().insert(
        header::ETAG,
        HeaderValue::from_str(&etag(updated_at)).expect("ETag is valid"),
    );
    Ok(response)
}

pub(super) async fn update_registration_invitation_code(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<RegistrationInvitationCodeUpdateRequest>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let mutation = state
        .auth
        .update_registration_invitation_code(
            principal,
            id,
            RegistrationInvitationCodeUpdateInput {
                name: input.name,
                max_uses: input.max_uses,
                expires_at: input.expires_at,
                enabled: input.enabled,
                user_group_id: input.user_group_id,
                initial_balance_amount: input.initial_balance_amount,
            },
            if_match(&headers)?,
        )
        .await?;
    Ok(Json(MutationResponse {
        id: mutation.id,
        secret: None,
        correlation_id: mutation.correlation_id,
    }))
}

pub(super) async fn list_api_key_policies(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::ControlPlaneApiKeyPolicy>>, ConsoleError> {
    Ok(Json(state.coordinator.admin_api_key_policies().await?))
}

pub(super) async fn create_api_key_policy(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<ApiKeyPolicyInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(
        &state,
        principal,
        ControlPlaneMutation::CreateApiKeyPolicy(input),
    )
    .await
}

pub(super) async fn get_api_key_policy(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    admin_resource_response(state.coordinator.admin_api_key_policy(id).await?)
}

pub(super) async fn update_api_key_policy(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<ApiKeyPolicyInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateApiKeyPolicy {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn list_models(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<crate::persistence::ControlPlaneModel>>, ConsoleError> {
    Ok(Json(state.coordinator.admin_models().await?))
}

pub(super) async fn list_model_options(
    State(state): State<ConsoleState>,
) -> Result<Json<Vec<String>>, ConsoleError> {
    Ok(Json(
        state
            .coordinator
            .model_source_versions()
            .await?
            .into_keys()
            .collect(),
    ))
}

pub(super) async fn create_model(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<ModelInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(&state, principal, ControlPlaneMutation::CreateModel(input)).await
}

#[derive(Serialize)]
pub(super) struct ModelOnboardingResponse {
    pub(super) model_id: Uuid,
}

pub(super) async fn onboard_model(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    input: Result<
        Json<crate::persistence::ModelOnboardingInput<crate::application::ModelSyncSelection>>,
        JsonRejection,
    >,
) -> Result<Response, ConsoleError> {
    use crate::persistence::{ModelOnboardingInput, OnboardingModel};

    let Json(input) = match input {
        Ok(input) => input,
        Err(JsonRejection::JsonDataError(_)) => return Err(ConsoleError::Validation),
        Err(other) => return Ok(other.into_response()),
    };
    let model = match input.model {
        OnboardingModel::Existing { id, updated_at } => {
            OnboardingModel::Existing { id, updated_at }
        }
        OnboardingModel::Create(model) => OnboardingModel::Create(model),
        OnboardingModel::Catalog(ref selection) => {
            input.validate()?;
            OnboardingModel::Catalog(state.model_sync.resolve_new(selection).await?)
        }
    };
    let model_id = state
        .coordinator
        .onboard_model(
            principal.user_id(),
            ModelOnboardingInput {
                model,
                operations: input.operations,
            },
        )
        .await?;
    Ok(Json(ModelOnboardingResponse { model_id }).into_response())
}

pub(super) async fn preview_models_sync(
    State(state): State<ConsoleState>,
    Json(input): Json<ModelSyncPreviewRequest>,
) -> Result<Json<ModelSyncPreview>, ConsoleError> {
    Ok(Json(state.model_sync.preview(input).await?))
}

pub(super) async fn import_models(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    input: Result<Json<ModelImportRequest>, JsonRejection>,
) -> Result<Response, ConsoleError> {
    let Json(input) = match input {
        Ok(input) => input,
        Err(JsonRejection::JsonDataError(_)) => return Err(ModelSyncError::InvalidSelection.into()),
        Err(other) => return Ok(other.into_response()),
    };
    let result = state.model_sync.apply(principal.user_id(), input).await?;
    Ok(Json(ModelSyncResponse {
        model_count: result.model_count,
        imported_count: result.imported_count,
        updated_count: result.updated_count,
        correlation_id: result.correlation_id,
    })
    .into_response())
}

pub(super) async fn get_model(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    admin_resource_response(state.coordinator.admin_model(id).await?)
}

#[derive(Serialize)]
pub(super) struct ModelWorkspaceResponse {
    model: crate::persistence::ControlPlaneModel,
    model_etag: String,
    profile: Option<crate::persistence::upstream_topology::profiles::RoutingProfileView>,
    operation_rules: Vec<serde_json::Value>,
}

pub(super) async fn get_model_workspace(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Json<ModelWorkspaceResponse>, ConsoleError> {
    let model = state
        .coordinator
        .admin_model(id)
        .await?
        .ok_or(ConsoleError::NotFound)?;
    let model_etag = etag(model.updated_at);
    let profiles = state.coordinator.routing_profiles().await?;
    let profile = profiles.into_iter().find(|item| item.model_id == id);
    let operation_rules = if let Some(ref profile) = profile {
        let topology = canonical_topology(&state).await?;
        topology
            .operation_rules
            .iter()
            .filter(|rule| rule.model_routing_profile_id == profile.id)
            .map(|rule| operation_rule_view(&topology, rule))
            .collect()
    } else {
        Vec::new()
    };
    Ok(Json(ModelWorkspaceResponse {
        model,
        model_etag,
        profile,
        operation_rules,
    }))
}

pub(super) async fn update_model(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<ModelInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateModel {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn delete_model(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteModel {
            id,
            deleted_by: principal.user_id(),
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn list_api_keys(
    State(state): State<ConsoleState>,
    Query(query): Query<AdminApiKeyListQuery>,
) -> Result<Json<PageResult<crate::persistence::ControlPlaneApiKey>>, ConsoleError> {
    let filter = api_key_list_filter(
        PageOptions {
            limit: query.limit,
            cursor: query.cursor,
            q: query.q,
        },
        query.status,
    )?;
    Ok(Json(
        state
            .coordinator
            .admin_api_keys(query.user_id, filter)
            .await?,
    ))
}

pub(super) async fn create_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<ApiKeyCreate>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    mutate_created(&state, principal, ControlPlaneMutation::CreateApiKey(input)).await
}

pub(super) async fn get_api_key(
    State(state): State<ConsoleState>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    admin_resource_response(state.coordinator.admin_api_key(id).await?)
}

pub(super) async fn update_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<ApiKeyUpdate>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::UpdateApiKey {
            id,
            input,
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn delete_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::DeleteApiKey {
            id,
            deleted_by: principal.user_id(),
            expected_updated_at: if_match(&headers)?,
        },
    )
    .await
}

pub(super) async fn revoke_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    Json(input): Json<RevokeInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    mutate(
        &state,
        principal,
        ControlPlaneMutation::RevokeApiKey {
            id,
            reason: input.reason,
        },
    )
    .await
}
