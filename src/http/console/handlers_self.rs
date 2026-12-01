use super::*;

pub(super) async fn login(
    State(state): State<ConsoleState>,
    headers: HeaderMap,
    Json(input): Json<LoginInput>,
) -> Result<Response, ConsoleError> {
    let session = state
        .auth
        .login_with_user_agent(input.email, input.password, session_user_agent(&headers))
        .await?;
    Ok(session_response(session))
}

pub(super) async fn register(
    State(state): State<ConsoleState>,
    headers: HeaderMap,
    Json(input): Json<RegisterInput>,
) -> Result<Response, ConsoleError> {
    let session = state
        .auth
        .register_with_user_agent(
            SelfRegistrationInput {
                invitation_code: input.invitation_code,
                email: input.email,
                display_name: input.display_name,
                password: input.password,
            },
            session_user_agent(&headers),
        )
        .await?;
    Ok(session_response(session))
}

pub(super) async fn refresh(
    State(state): State<ConsoleState>,
    headers: HeaderMap,
) -> Result<Response, ConsoleError> {
    let refresh_token =
        refresh_cookie(&headers).ok_or(ConsoleError::Auth(AuthError::InvalidToken))?;
    let session = state
        .auth
        .refresh_with_user_agent(refresh_token, session_user_agent(&headers))
        .await?;
    Ok(session_response(session))
}

pub(super) async fn activate_invitation(
    State(state): State<ConsoleState>,
    headers: HeaderMap,
    Json(input): Json<ActivateInvitationInput>,
) -> Result<Response, ConsoleError> {
    let session = state
        .auth
        .accept_invitation_with_user_agent(
            &input.invitation_token,
            input.password,
            session_user_agent(&headers),
        )
        .await?;
    Ok(session_response(session))
}

pub(super) async fn logout(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<Response, ConsoleError> {
    state.auth.logout(principal).await?;
    let mut response = StatusCode::NO_CONTENT.into_response();
    clear_refresh_cookie(&mut response);
    Ok(response)
}

pub(super) async fn complete_password_reset(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    headers: HeaderMap,
    Json(input): Json<CompletePasswordResetInput>,
) -> Result<Response, ConsoleError> {
    let session = state
        .auth
        .complete_temporary_password(principal, input.new_password, session_user_agent(&headers))
        .await?;
    Ok(session_response(session))
}

pub(super) fn session_response(session: IssuedSession) -> Response {
    let IssuedSession {
        access_token,
        expires_in_seconds,
        refresh_token,
        refresh_expires_at,
        user,
    } = session;
    let mut response = Json(LoginResponse {
        access_token,
        token_type: "Bearer",
        expires_in: expires_in_seconds,
        user,
    })
    .into_response();
    apply_refresh_cookie(&mut response, &refresh_token, refresh_expires_at);
    response
}

pub(super) async fn get_me(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<Json<crate::persistence::ConsoleProfile>, ConsoleError> {
    state
        .auth
        .profile(principal.user_id())
        .await?
        .map(Json)
        .ok_or(ConsoleError::NotFound)
}

pub(super) async fn update_me(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<ProfileUpdateInput>,
) -> Result<Json<crate::persistence::ConsoleProfile>, ConsoleError> {
    if input.display_name.trim().is_empty() || input.display_name.len() > 200 {
        return Err(ConsoleError::Validation);
    }
    state
        .auth
        .update_display_name(principal.user_id(), &input.display_name)
        .await?
        .map(Json)
        .ok_or(ConsoleError::NotFound)
}

pub(super) async fn get_user_settings(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<Json<crate::persistence::UserSettingsView>, ConsoleError> {
    state
        .coordinator
        .user_settings(principal.user_id())
        .await?
        .map(Json)
        .ok_or(ConsoleError::NotFound)
}

pub(super) async fn update_user_settings(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<UserSettingsInput>,
) -> Result<Json<crate::persistence::UserSettingsView>, ConsoleError> {
    Ok(Json(
        state
            .coordinator
            .update_user_settings(principal.user_id(), input)
            .await?,
    ))
}

pub(super) async fn change_password(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<PasswordChangeInput>,
) -> Result<StatusCode, ConsoleError> {
    state
        .auth
        .change_password(principal, input.current_password, input.new_password)
        .await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) async fn list_sessions(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<Json<Vec<crate::persistence::ConsoleSession>>, ConsoleError> {
    Ok(Json(
        state
            .auth
            .sessions_for_user(principal.user_id(), principal.session_id())
            .await?,
    ))
}

pub(super) async fn revoke_other_sessions(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<StatusCode, ConsoleError> {
    state
        .auth
        .revoke_other_sessions(principal.user_id(), principal.session_id())
        .await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) async fn revoke_session(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    if state
        .auth
        .revoke_session_for_user(principal.user_id(), id)
        .await?
    {
        let mut response = StatusCode::NO_CONTENT.into_response();
        if id == principal.session_id() {
            clear_refresh_cookie(&mut response);
        }
        Ok(response)
    } else {
        Err(ConsoleError::NotFound)
    }
}

pub(super) fn session_user_agent(headers: &HeaderMap) -> Option<String> {
    headers
        .get(header::USER_AGENT)?
        .to_str()
        .ok()
        .map(ToOwned::to_owned)
}

pub(super) async fn list_own_api_keys(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Query(query): Query<OwnApiKeyListQuery>,
) -> Result<Json<PageResult<ConsoleApiKey>>, ConsoleError> {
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
            .own_api_keys(principal.user_id(), filter)
            .await?,
    ))
}

pub(super) async fn get_own_api_key_options(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<Json<crate::persistence::SelfApiKeyOptions>, ConsoleError> {
    Ok(Json(
        state
            .coordinator
            .own_api_key_options(principal.user_id())
            .await?,
    ))
}

pub(super) async fn get_api_hosts(
    State(state): State<ConsoleState>,
) -> Result<Json<crate::persistence::ApiHostsView>, ConsoleError> {
    Ok(Json(state.coordinator.api_hosts().await?))
}

pub(super) async fn create_own_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Json(input): Json<SelfApiKeyCreate>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    let result = state
        .coordinator
        .create_own_api_key(principal.user_id(), input)
        .await?;
    Ok((StatusCode::CREATED, Json(mutation_response(result))))
}

pub(super) async fn get_own_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
) -> Result<Response, ConsoleError> {
    let api_key = state
        .coordinator
        .own_api_key(principal.user_id(), id)
        .await?
        .ok_or(ConsoleError::NotFound)?;
    api_key_response(api_key)
}

pub(super) async fn update_own_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
    Json(input): Json<SelfApiKeyUpdate>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let result = state
        .coordinator
        .update_own_api_key(principal.user_id(), id, input, if_match(&headers)?)
        .await?;
    Ok(Json(mutation_response(result)))
}

pub(super) async fn delete_own_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let result = state
        .coordinator
        .delete_own_api_key(principal.user_id(), id, if_match(&headers)?)
        .await?;
    Ok(Json(mutation_response(result)))
}

pub(super) async fn revoke_own_api_key(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    Json(input): Json<RevokeInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let result = state
        .coordinator
        .revoke_own_api_key(principal.user_id(), id, input.reason)
        .await?;
    Ok(Json(mutation_response(result)))
}

pub(super) fn api_key_response(key: ConsoleApiKey) -> Result<Response, ConsoleError> {
    let updated_at = key.updated_at;
    let mut response = Json(key).into_response();
    response.headers_mut().insert(
        header::ETAG,
        HeaderValue::from_str(&etag(updated_at)).expect("ETag is valid"),
    );
    Ok(response)
}

pub(super) async fn list_own_request_logs(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Query(query): Query<OwnLogQuery>,
) -> Result<Json<PageResult<crate::persistence::ConsoleRequestLog>>, ConsoleError> {
    Ok(Json(
        state
            .request_logs
            .list_for_user(principal.user_id(), query.into_filter())
            .await?,
    ))
}

pub(super) async fn get_own_request_log(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
) -> Result<Json<crate::persistence::ConsoleRequestLog>, ConsoleError> {
    state
        .request_logs
        .get_for_user(principal.user_id(), id)
        .await?
        .map(Json)
        .ok_or(ConsoleError::NotFound)
}

pub(super) async fn get_own_usage(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<Json<crate::persistence::PersonalUsageReport>, ConsoleError> {
    Ok(Json(
        state
            .request_logs
            .metering()
            .personal_usage(principal.user_id(), Utc::now().date_naive())
            .await?,
    ))
}

pub(super) async fn list_own_codex_quotas(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
) -> Result<Json<Vec<SelfCodexQuotaCredentialView>>, ConsoleError> {
    Ok(Json(
        state
            .codex_connector
            .self_quota_credentials(principal.user_id())
            .await?,
    ))
}

pub(super) async fn get_own_codex_quota_window_history(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(id): Path<Uuid>,
    Query(query): Query<CodexQuotaWindowHistoryQuery>,
) -> Result<Json<SelfCodexQuotaWindowHistory>, ConsoleError> {
    Ok(Json(
        state
            .codex_connector
            .self_quota_window_history(principal.user_id(), id, query.limit.unwrap_or(100))
            .await?,
    ))
}
