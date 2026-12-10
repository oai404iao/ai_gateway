use super::*;

pub(super) fn routes() -> Router<ConsoleState> {
    Router::new()
        .route(
            "/console/v1/routing/upstream-credentials/{plugin_id}/oauth",
            get(list).post(import),
        )
        .route(
            "/console/v1/routing/upstream-credentials/{plugin_id}/oauth/export",
            post(export),
        )
        .route(
            "/console/v1/routing/upstream-credentials/{plugin_id}/oauth/batch",
            post(batch),
        )
        .route(
            "/console/v1/routing/upstream-credentials/{plugin_id}/oauth/flows",
            post(start),
        )
        .route(
            "/console/v1/routing/upstream-credentials/{plugin_id}/oauth/flows/{id}/complete",
            post(complete),
        )
        .route(
            "/console/v1/routing/upstream-credentials/{plugin_id}/oauth/{id}",
            get(detail).put(update).delete(remove),
        )
        .route(
            "/console/v1/routing/upstream-credentials/{plugin_id}/oauth/{id}/refresh",
            post(refresh),
        )
}

#[derive(Deserialize)]
struct ImportInput {
    base_url: String,
    #[serde(flatten)]
    credential: CodexCredentialImportInput,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct CompleteInput {
    base_url: String,
    callback_url: String,
}

fn scoped_connector(
    state: &ConsoleState,
    plugin_id: &str,
) -> Result<CodexConnectorService, ConsoleError> {
    Ok(state.codex_connector.for_oauth_plugin(plugin_id)?)
}

async fn list(
    State(state): State<ConsoleState>,
    Path(plugin_id): Path<String>,
) -> Result<Json<Vec<CodexCredentialView>>, ConsoleError> {
    Ok(Json(
        scoped_connector(&state, &plugin_id)?
            .list_credentials()
            .await?,
    ))
}

async fn detail(
    State(state): State<ConsoleState>,
    Path((plugin_id, id)): Path<(String, Uuid)>,
) -> Result<Response, ConsoleError> {
    let value = scoped_connector(&state, &plugin_id)?
        .credential(id)
        .await?
        .ok_or(ConsoleError::NotFound)?;
    resource_response(to_json(value))
}

async fn import(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(plugin_id): Path<String>,
    Json(input): Json<ImportInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    let result = scoped_connector(&state, &plugin_id)?
        .import_oauth_credential(principal.user_id(), input.base_url, input.credential)
        .await?;
    Ok(upsert_response(result))
}

async fn export(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(plugin_id): Path<String>,
    Json(input): Json<CodexCredentialExportInput>,
) -> Result<Json<CodexCredentialExportBundle>, ConsoleError> {
    Ok(Json(
        scoped_connector(&state, &plugin_id)?
            .export_credentials(principal.user_id(), input)
            .await?,
    ))
}

async fn batch(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(plugin_id): Path<String>,
    Json(input): Json<CodexCredentialBatchInput>,
) -> Result<Json<CodexCredentialBatchResponse>, ConsoleError> {
    let result = scoped_connector(&state, &plugin_id)?
        .update_credentials_batch(principal.user_id(), input)
        .await?;
    Ok(Json(CodexCredentialBatchResponse {
        updated_ids: result.updated_ids,
        correlation_id: result.correlation_id,
    }))
}

async fn start(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path(plugin_id): Path<String>,
    Json(input): Json<CodexOauthStartInput>,
) -> Result<(StatusCode, Json<CodexOauthStartResponse>), ConsoleError> {
    let response = scoped_connector(&state, &plugin_id)?
        .start_oauth(principal.user_id(), input)
        .await?;
    Ok((StatusCode::CREATED, Json(response)))
}

async fn complete(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path((plugin_id, flow_id)): Path<(String, Uuid)>,
    Json(input): Json<CompleteInput>,
) -> Result<(StatusCode, Json<MutationResponse>), ConsoleError> {
    let result = scoped_connector(&state, &plugin_id)?
        .complete_oauth_credential(
            principal.user_id(),
            flow_id,
            input.base_url,
            CodexOauthCompleteInput {
                callback_url: input.callback_url,
            },
        )
        .await?;
    Ok(upsert_response(result))
}

async fn update(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path((plugin_id, id)): Path<(String, Uuid)>,
    headers: HeaderMap,
    Json(input): Json<CodexCredentialUpdateInput>,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let result = scoped_connector(&state, &plugin_id)?
        .update_credential(principal.user_id(), id, input, if_match(&headers)?)
        .await?;
    Ok(Json(mutation_response(result)))
}

async fn remove(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path((plugin_id, id)): Path<(String, Uuid)>,
    headers: HeaderMap,
) -> Result<Json<MutationResponse>, ConsoleError> {
    let result = scoped_connector(&state, &plugin_id)?
        .delete_credential(principal.user_id(), id, if_match(&headers)?)
        .await?;
    Ok(Json(mutation_response(result)))
}

async fn refresh(
    State(state): State<ConsoleState>,
    Extension(principal): Extension<ConsolePrincipal>,
    Path((plugin_id, id)): Path<(String, Uuid)>,
) -> Result<StatusCode, ConsoleError> {
    scoped_connector(&state, &plugin_id)?
        .refresh_credential(principal.user_id(), id)
        .await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) fn upsert_response(
    result: crate::persistence::MutationResult,
) -> (StatusCode, Json<MutationResponse>) {
    let status = if result.action == "create" {
        StatusCode::CREATED
    } else {
        StatusCode::OK
    };
    (status, Json(mutation_response(result)))
}
