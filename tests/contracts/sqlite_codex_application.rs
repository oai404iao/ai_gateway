//! In-crate local-provider contract for the application's durable dispatch boundary.

use ai_gateway_connector_host::ConnectorPlugins;

use super::*;
use crate::{
    persistence::{
        AuthRepository, SystemPassiveHealthSettingsInput, SystemSettingsInput,
        SystemUpstreamSettingsInput, sqlite::SqliteDatabase,
    },
    routing::{PassiveHealthPolicy, RoutingRuntime},
    runtime_config::compile_runtime_config,
};
use axum::{
    Json, Router,
    http::{HeaderMap, Uri},
    routing::{get, post},
};
use std::{os::unix::fs::PermissionsExt, time::Duration};

async fn pending(database: &SqliteDatabase) -> i64 {
    sqlx::query_scalar("SELECT count(*) FROM _gateway_codex_operations")
        .fetch_one(&mut *database.acquire_read().await.unwrap())
        .await
        .unwrap()
}

async fn sqlite_fixture(
    email: &str,
) -> (
    tempfile::TempDir,
    Arc<SqliteDatabase>,
    ControlPlaneRepository,
    Uuid,
) {
    let directory = tempfile::Builder::new()
        .permissions(std::fs::Permissions::from_mode(0o700))
        .tempdir()
        .unwrap();
    let path = directory.path().join("gateway.sqlite");
    let database = Arc::new(SqliteDatabase::open(&path).await.unwrap());
    database.install_schema().await.unwrap();
    let repo = ControlPlaneRepository::from_sqlite(Arc::clone(&database));
    let admin = AuthRepository::from_sqlite(Arc::clone(&database))
        .bootstrap_admin(email, "Admin", "$argon2id$fixture")
        .await
        .unwrap();
    repo.ensure_system_settings(SystemSettingsInput {
        api_hosts: vec![],
        upstream: SystemUpstreamSettingsInput {
            connect_timeout_seconds: 1,
            response_header_timeout_seconds: 30,
            images_response_header_timeout_seconds: 300,
            standalone_web_search_response_header_timeout_seconds: 300,
            stream_idle_timeout_seconds: 3,
        },
        passive_health: SystemPassiveHealthSettingsInput {
            connection_failure_threshold: 3,
            cooldown_seconds: 30,
        },
        request_retry: Default::default(),
        automatic_disable: Default::default(),
        scheduled_testing: Default::default(),
        session_affinity: Default::default(),
        websocket: Default::default(),
        diagnostics: Default::default(),
    })
    .await
    .unwrap();
    (directory, database, repo, admin)
}

fn credential_fixture(access_token: &str) -> CodexCredentialCreate {
    CodexCredentialCreate {
        label: "Fixture".into(),
        enabled: true,
        proxy_id: None,
        quota_threshold_percent: 95,
        base_url: "https://chatgpt.com/backend-api/codex".into(),
        email: Some("member@example.test".into()),
        account_id: Some("account".into()),
        user_id: Some("member".into()),
        plan_type: Some("business".into()),
        is_fedramp: false,
        id_token: "fixture-id".into(),
        access_token: access_token.into(),
        refresh_token: "fixture-refresh".into(),
        access_token_expires_at: Some(Utc::now() + chrono::Duration::hours(1)),
        available_models: vec!["gpt-5-codex".into()],
        quota: None,
    }
}

#[tokio::test]
async fn local_validation_precedes_intent_and_cancelled_http_remains_fenced() {
    let (directory, database, repo, admin) = sqlite_fixture("sqlite-codex@example.test").await;
    let path = directory.path().join("gateway.sqlite");
    let input = credential_fixture("invalid\nheader");
    let id = repo
        .prepare_codex_credential_create(admin, input.clone(), None)
        .await
        .unwrap()
        .commit()
        .await
        .unwrap()
        .0[0]
        .id;
    let runtime = Arc::new(RuntimeConfig::new_with_plugins(
        compile_runtime_config(repo.load_runtime().await.unwrap()).unwrap(),
        crate::test_plugins::codex_plugins(),
    ));
    let coordinator = ControlPlaneCoordinator::new(
        repo.clone(),
        Arc::clone(&runtime),
        RoutingRuntime::new(PassiveHealthPolicy::default()),
    );
    let (received, mut requests) = tokio::sync::mpsc::channel(4);
    let reset_database = Arc::clone(&database);
    let reset_received = received.clone();
    let token_database = Arc::clone(&database);
    let router = Router::new()
        .route(
            "/oauth/token",
            post(move |Json(body): Json<serde_json::Value>| {
                let db = Arc::clone(&token_database);
                let received = received.clone();
                async move {
                    assert_eq!(pending(&db).await, 1);
                    received.send("refresh").await.unwrap();
                    Json(match body["refresh_token"].as_str().unwrap() {
                        "fixture-refresh" => serde_json::json!({"refresh_token":"rotated-fixture"}),
                        "rotated-fixture" => serde_json::json!({"access_token":""}),
                        _ => panic!("unexpected refresh token"),
                    })
                }
            }),
        )
        .route(
            "/backend-api/wham/rate-limit-reset-credits/consume",
            post(move || {
                let db = Arc::clone(&reset_database);
                let received = reset_received.clone();
                async move {
                    assert_eq!(pending(&db).await, 1);
                    received.send("reset").await.unwrap();
                    std::future::pending::<Json<serde_json::Value>>().await
                }
            }),
        );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let base = format!("http://{}", listener.local_addr().unwrap());
    let server = tokio::spawn(async move {
        axum::serve(listener, router).await.unwrap();
    });
    let service = CodexConnectorService::new_with_endpoints(
        repo.clone(),
        coordinator,
        runtime,
        Arc::new(UpstreamClientRegistry::new()),
        CodexEndpoints::for_test(
            base.parse().unwrap(),
            format!("{base}/backend-api/codex").parse().unwrap(),
        ),
    )
    .await
    .unwrap();
    assert!(service.reset_quota(admin, id).await.is_err());
    assert_eq!(pending(&database).await, 0);
    assert!(requests.try_recv().is_err());
    let before = repo.codex_credential(id).await.unwrap().unwrap();
    service.refresh_credential(admin, id).await.unwrap();
    assert_eq!(requests.recv().await, Some("refresh"));
    assert_eq!(pending(&database).await, 0);
    let rotated = repo.codex_credential(id).await.unwrap().unwrap();
    assert_eq!(rotated.refresh_generation, before.refresh_generation + 1);
    assert_eq!(rotated.id_token, before.id_token);
    assert_eq!(rotated.access_token, before.access_token);
    assert_eq!(rotated.refresh_token, "rotated-fixture");

    assert!(matches!(
        service.refresh_credential(admin, id).await,
        Err(CodexConnectorError::InvalidTokenResponse)
    ));
    assert_eq!(requests.recv().await, Some("refresh"));
    assert_eq!(pending(&database).await, 1);
    let failed = repo.codex_credential(id).await.unwrap().unwrap();
    assert_eq!(failed.refresh_generation, rotated.refresh_generation);
    assert_eq!(failed.last_refreshed_at, rotated.last_refreshed_at);
    assert_eq!(failed.id_token, rotated.id_token);
    assert_eq!(failed.access_token, rotated.access_token);
    assert_eq!(failed.refresh_token, rotated.refresh_token);
    assert!(!failed.reauth_required);
    assert_eq!(
        failed.last_error_code.as_deref(),
        Some(CodexConnectorError::InvalidTokenResponse.code())
    );

    let mut valid = input;
    valid.access_token = "valid-fixture-access".into();
    repo.prepare_codex_credential_create(admin, valid, None)
        .await
        .unwrap()
        .commit()
        .await
        .unwrap();
    let task_service = service.clone();
    let task = tokio::spawn(async move { task_service.reset_quota(admin, id).await });
    assert_eq!(
        tokio::time::timeout(Duration::from_secs(3), requests.recv())
            .await
            .unwrap(),
        Some("reset")
    );
    task.abort();
    assert!(matches!(task.await,Err(error) if error.is_cancelled()));
    assert_eq!(pending(&database).await, 1);
    assert!(service.reset_quota(admin, id).await.is_err());
    assert!(requests.try_recv().is_err());
    database.close().await;
    let reopened = Arc::new(SqliteDatabase::open(&path).await.unwrap());
    assert!(
        ControlPlaneRepository::from_sqlite(Arc::clone(&reopened))
            .lock_codex_quota_reset(id)
            .await
            .is_err()
    );
    reopened.close().await;
    server.abort();
}

#[tokio::test]
async fn complete_503_with_invalidated_token_requires_reauth_and_releases_intent() {
    let (_directory, database, repo, admin) =
        sqlite_fixture("sqlite-codex-invalidated@example.test").await;
    let id = repo
        .prepare_codex_credential_create(admin, credential_fixture("valid-fixture-access"), None)
        .await
        .unwrap()
        .commit()
        .await
        .unwrap()
        .0[0]
        .id;
    let runtime = Arc::new(RuntimeConfig::new_with_plugins(
        compile_runtime_config(repo.load_runtime().await.unwrap()).unwrap(),
        crate::test_plugins::codex_plugins(),
    ));
    let coordinator = ControlPlaneCoordinator::new(
        repo.clone(),
        Arc::clone(&runtime),
        RoutingRuntime::new(PassiveHealthPolicy::default()),
    );
    let router = Router::new().route(
        "/oauth/token",
        post(|| async {
            (
                axum::http::StatusCode::SERVICE_UNAVAILABLE,
                Json(serde_json::json!({"error":{"code":"refresh_token_invalidated"}})),
            )
        }),
    );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let origin = format!("http://{}", listener.local_addr().unwrap());
    let server = tokio::spawn(async move { axum::serve(listener, router).await.unwrap() });
    let service = CodexConnectorService::new_with_endpoints(
        repo.clone(),
        coordinator,
        runtime,
        Arc::new(UpstreamClientRegistry::new()),
        CodexEndpoints::for_test(
            origin.parse().unwrap(),
            format!("{origin}/backend-api/codex").parse().unwrap(),
        ),
    )
    .await
    .unwrap();

    assert!(matches!(
        service.refresh_credential(admin, id).await,
        Err(CodexConnectorError::RefreshTokenInvalid)
    ));
    assert_eq!(pending(&database).await, 0);
    let failed = repo.codex_credential(id).await.unwrap().unwrap();
    assert!(failed.reauth_required);
    assert_eq!(failed.runtime_status, "unavailable");
    assert_eq!(
        failed.last_error_code.as_deref(),
        Some("codex_refresh_token_invalid")
    );
    assert!(matches!(
        service.refresh_quota(admin, id).await,
        Err(CodexConnectorError::CredentialReauthenticationRequired)
    ));
    database.close().await;
    server.abort();
}

#[tokio::test]
async fn model_discovery_fetches_supported_codex_models_for_the_credential() {
    use axum::serve;

    let directory = tempfile::Builder::new()
        .permissions(std::fs::Permissions::from_mode(0o700))
        .tempdir()
        .unwrap();
    let path = directory.path().join("gateway.sqlite");
    let database = Arc::new(SqliteDatabase::open(&path).await.unwrap());
    database.install_schema().await.unwrap();
    let repo = ControlPlaneRepository::from_sqlite(Arc::clone(&database));
    let admin = AuthRepository::from_sqlite(Arc::clone(&database))
        .bootstrap_admin(
            "sqlite-codex-models@example.test",
            "Admin",
            "$argon2id$fixture",
        )
        .await
        .unwrap();
    repo.ensure_system_settings(SystemSettingsInput {
        api_hosts: vec![],
        upstream: SystemUpstreamSettingsInput {
            connect_timeout_seconds: 1,
            response_header_timeout_seconds: 30,
            images_response_header_timeout_seconds: 300,
            standalone_web_search_response_header_timeout_seconds: 300,
            stream_idle_timeout_seconds: 3,
        },
        passive_health: SystemPassiveHealthSettingsInput {
            connection_failure_threshold: 3,
            cooldown_seconds: 30,
        },
        request_retry: Default::default(),
        automatic_disable: Default::default(),
        scheduled_testing: Default::default(),
        session_affinity: Default::default(),
        websocket: Default::default(),
        diagnostics: Default::default(),
    })
    .await
    .unwrap();
    let credential_id = repo
        .prepare_codex_credential_create(
            admin,
            CodexCredentialCreate {
                label: "Fixture".into(),
                enabled: true,
                proxy_id: None,
                quota_threshold_percent: 95,
                base_url: "https://chatgpt.com/backend-api/codex".into(),
                email: Some("member@example.test".into()),
                account_id: Some("account".into()),
                user_id: Some("member".into()),
                plan_type: Some("business".into()),
                is_fedramp: false,
                id_token: "fixture-id".into(),
                access_token: "valid-fixture-access".into(),
                refresh_token: "fixture-refresh".into(),
                access_token_expires_at: Some(Utc::now() + chrono::Duration::hours(1)),
                available_models: vec!["stale-fixture".into()],
                quota: None,
            },
            None,
        )
        .await
        .unwrap()
        .commit()
        .await
        .unwrap()
        .0[0]
        .id;
    let runtime = Arc::new(RuntimeConfig::new(
        compile_runtime_config(repo.load_runtime().await.unwrap()).unwrap(),
    ));
    let coordinator = ControlPlaneCoordinator::new(
        repo.clone(),
        Arc::clone(&runtime),
        RoutingRuntime::new(PassiveHealthPolicy::default()),
    );
    let (observed, mut observations) = tokio::sync::mpsc::unbounded_channel();
    let models = Router::new().route(
        "/backend-api/codex/models",
        get(move |headers: HeaderMap, uri: Uri| {
            let observed = observed.clone();
            async move {
                assert_eq!(
                    headers
                        .get("authorization")
                        .and_then(|value| value.to_str().ok()),
                    Some("Bearer valid-fixture-access")
                );
                assert_eq!(
                    headers
                        .get("chatgpt-account-id")
                        .and_then(|value| value.to_str().ok()),
                    Some("account")
                );
                assert!(
                    uri.query()
                        .is_some_and(|query| query.contains("client_version=")),
                    "models request must carry the configured client version"
                );
                observed
                    .send(headers["version"].to_str().unwrap().to_owned())
                    .unwrap();
                Json(serde_json::json!({
                    "models": [
                        {"slug": "gpt-5-codex"},
                        {"slug": "gpt-5", "supported_in_api": false},
                        {"slug": "gpt-5-codex"}
                    ]
                }))
            }
        }),
    );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let base = format!("http://{}", listener.local_addr().unwrap());
    let server = tokio::spawn(async move { serve(listener, models).await.unwrap() });
    let service = CodexConnectorService::new_with_endpoints(
        repo.clone(),
        coordinator,
        Arc::clone(&runtime),
        Arc::new(UpstreamClientRegistry::new()),
        CodexEndpoints::for_test(
            base.parse().unwrap(),
            format!("{base}/backend-api/codex").parse().unwrap(),
        ),
    )
    .await
    .unwrap();

    assert!(matches!(
        service.discover_models(credential_id).await,
        Err(CodexConnectorError::PluginUnavailable)
    ));
    let plugins = crate::test_plugins::codex_plugins();
    runtime.replace_snapshot(Arc::new(
        compile_runtime_config(repo.load_runtime().await.unwrap())
            .unwrap()
            .with_plugins(plugins),
    ));
    let pinned = service.pin().unwrap();
    let old_generation = pinned.require_plugin().unwrap().generation_id().to_owned();
    let descriptor = pinned
        .require_plugin()
        .unwrap()
        .settings_descriptor()
        .unwrap()
        .unwrap();
    let original_version = descriptor.defaults["client_version"]
        .as_str()
        .unwrap()
        .to_owned();
    assert_eq!(
        service.discover_models(credential_id).await.unwrap(),
        vec!["gpt-5-codex".to_owned()]
    );
    assert_eq!(observations.recv().await.unwrap(), original_version);
    let mut next_settings = descriptor.default_document();
    next_settings.values["client_version"] = serde_json::json!("9.8.7");
    let upgraded = pinned
        .require_plugin()
        .unwrap()
        .configured(&next_settings, 2)
        .unwrap();
    runtime.replace_snapshot(Arc::new(
        compile_runtime_config(repo.load_runtime().await.unwrap())
            .unwrap()
            .with_plugins(ConnectorPlugins::from_plugins([upgraded]).unwrap()),
    ));
    assert_ne!(
        service
            .pin()
            .unwrap()
            .require_plugin()
            .unwrap()
            .generation_id(),
        old_generation
    );
    assert_eq!(
        pinned.require_plugin().unwrap().generation_id(),
        old_generation
    );
    service.discover_models(credential_id).await.unwrap();
    assert_eq!(observations.recv().await.unwrap(), "9.8.7");
    pinned.discover_models(credential_id).await.unwrap();
    assert_eq!(observations.recv().await.unwrap(), original_version);
    runtime.replace_snapshot(Arc::new(
        compile_runtime_config(repo.load_runtime().await.unwrap()).unwrap(),
    ));
    assert!(matches!(
        service.discover_models(credential_id).await,
        Err(CodexConnectorError::PluginUnavailable)
    ));
    assert!(observations.try_recv().is_err());
    assert_eq!(
        pinned.require_plugin().unwrap().generation_id(),
        old_generation
    );
    server.abort();
    database.close().await;
}
