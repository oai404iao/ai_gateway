#![cfg(target_os = "linux")]

use std::{
    io::{BufRead, BufReader},
    os::unix::fs::PermissionsExt,
    path::{Path, PathBuf},
    process::{Child, Command, Stdio},
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
};

use ai_gateway::{
    application::oauth::{
        HostOauthClient, HostOauthCredential, HostOauthCredentialStatus, HostOauthEndpoints,
        HostOauthError, HostOauthService,
    },
    domain::{ApiOperation, ConnectorKind},
    persistence::{ChannelGroupRecord, ChannelRecord, ControlPlaneRecords},
    runtime_config::compile_control_plane,
    upstream::{ResolvedUpstreamPolicy, UpstreamClientRegistry},
};
use ai_gateway_connector_host::Plugin;
use chrono::Utc;
use reqwest::{StatusCode, Url, header};
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use tokio::sync::Mutex;
use uuid::Uuid;

const PLUGIN_ID: &str = "fixture-oauth";
const ROOT: &str = env!("CARGO_MANIFEST_DIR");

struct Upstream(Child);

impl Upstream {
    fn start() -> (Self, String) {
        let mut upstream = Self(
            Command::new("python3")
                .args(["-B", "tests/fixtures/host_oauth_upstream.py"])
                .current_dir(ROOT)
                .env("PYTHONPATH", ROOT)
                .stdin(Stdio::piped())
                .stdout(Stdio::piped())
                .spawn()
                .expect("start loopback OAuth upstream"),
        );
        let mut origin = String::new();
        BufReader::new(upstream.0.stdout.take().unwrap())
            .read_line(&mut origin)
            .unwrap();
        let origin = origin.trim();
        assert_eq!(Url::parse(origin).unwrap().host_str(), Some("127.0.0.1"));
        (upstream, origin.into())
    }
}

impl Drop for Upstream {
    fn drop(&mut self) {
        drop(self.0.stdin.take());
        let _ = self.0.wait();
    }
}

fn fixture(directory: &Path, origin: &str) -> PathBuf {
    let library = directory.join("fixture-oauth.so");
    let output = Command::new("cc")
        .current_dir(ROOT)
        .args(["-shared", "-fPIC", "-Wall", "-Wextra", "-Werror"])
        .args(["-I", "crates/connector-sdk/include"])
        .arg(format!("-DHOST_OAUTH_ORIGIN=\"{origin}\""))
        .arg("tests/fixtures/host_oauth.c")
        .arg("-o")
        .arg(&library)
        .output()
        .expect("C compiler required for native connector ABI tests");
    assert!(
        output.status.success(),
        "{}",
        String::from_utf8_lossy(&output.stderr)
    );
    std::fs::set_permissions(&library, std::fs::Permissions::from_mode(0o444)).unwrap();
    library
}

fn records(origin: &str) -> ControlPlaneRecords {
    let group = Uuid::new_v4();
    ControlPlaneRecords {
        groups: vec![ChannelGroupRecord {
            id: group,
            name: "oauth-fixture".into(),
            enabled: true,
        }],
        channels: vec![ChannelRecord {
            id: Uuid::new_v4(),
            channel_group_id: group,
            logical_channel_id: Uuid::new_v4(),
            access_id: Uuid::new_v4(),
            api_operation: ApiOperation::Responses,
            connector_kind: ConnectorKind::parse(PLUGIN_ID).unwrap(),
            request_compression: Default::default(),
            access_revision: Uuid::new_v4(),
            capability_revision: Uuid::new_v4(),
            name: PLUGIN_ID.into(),
            base_url: origin.into(),
            enabled: true,
            auto_disabled: false,
            auto_disable_allowed: false,
            billing_multiplier: 1.into(),
            proxy_id: None,
            config_template_id: None,
            override_document: json!({}),
            connect_timeout_ms: None,
            response_header_timeout_ms: None,
            stream_idle_timeout_ms: None,
            upstream_auth_kind: "none".into(),
            upstream_auth_header_name: None,
            upstream_api_key: None,
            available_models: vec![],
            test_model: None,
            test_pricing_model_id: None,
            credential: None,
            credential_binding_revision: Uuid::new_v4(),
        }],
        ..Default::default()
    }
}

fn connector(origin: &str) -> (Arc<Plugin>, HostOauthClient, reqwest::Client) {
    let directory = tempfile::tempdir_in(ROOT).unwrap();
    let library = fixture(directory.path(), origin);
    let digest = Sha256::digest(std::fs::read(&library).unwrap())
        .iter()
        .map(|byte| format!("{byte:02x}"))
        .collect::<String>();
    let plugin = Plugin::load(&library, &digest, PLUGIN_ID).unwrap();
    let snapshot = compile_control_plane(records(origin)).unwrap();
    let channel = snapshot.channels().next().unwrap();
    let policy = channel.upstream_policy();
    let resolved =
        ResolvedUpstreamPolicy::resolve(&snapshot.system_settings().upstream_timeouts(), policy);
    let registry = UpstreamClientRegistry::new();
    let oauth_client = HostOauthClient::new(&registry, policy, resolved).unwrap();
    let client = registry.client_for(policy, resolved).unwrap();
    (plugin, oauth_client, client)
}

#[tokio::test]
async fn native_host_oauth_exchanges_and_refreshes_once_after_upstream_unauthorized() {
    let (_upstream, origin) = Upstream::start();
    let (plugin, oauth_client, client) = connector(&origin);
    let service = HostOauthService::<()>::default();
    let endpoints = HostOauthEndpoints::from_plugin(&plugin).unwrap();

    let flow = service.start(&plugin, &endpoints).unwrap();
    let authorization = client.get(flow.authorization_url).send().await.unwrap();
    assert_eq!(authorization.status(), StatusCode::FOUND);
    let callback = authorization.headers()[header::LOCATION].to_str().unwrap();
    assert!(matches!(
        service.callback_code(&plugin, "invalid callback", &flow.state_hash, Utc::now()),
        Err(HostOauthError::OauthFlowExpired)
    ));
    let forged_callback = format!("{origin}/callback?code=fixture-code&state=invalid-state");
    assert!(matches!(
        service.callback_code(&plugin, &forged_callback, &flow.state_hash, flow.expires_at),
        Err(HostOauthError::OauthStateMismatch)
    ));
    let code = service
        .callback_code(&plugin, callback, &flow.state_hash, flow.expires_at)
        .unwrap();
    let exchanged = oauth_client
        .exchange_code(&plugin, &endpoints, &code, &flow.code_verifier)
        .await
        .unwrap();
    assert!(exchanged.id_token.is_none());

    let credential_id = Uuid::new_v4();
    let lease = |access_token, generation| {
        HostOauthCredential::new(
            credential_id,
            access_token,
            None,
            generation,
            HostOauthCredentialStatus::Active,
            (),
        )
    };
    let refresh_token = Mutex::new(exchanged.refresh_token);
    service
        .runtime()
        .replace([lease(exchanged.access_token, 0)]);
    let observed = service.runtime().credential(credential_id, false).unwrap();
    let contract: Value =
        serde_json::from_str(include_str!("../mock/scenarios/responses.json")).unwrap();
    let request = |access_token: &str| {
        client
            .post(format!("{origin}/v1/responses"))
            .bearer_auth(access_token)
            .header(header::CONTENT_TYPE, "application/json")
            .body(json!({"model":contract["wire_model"],"input":"fixture"}).to_string())
    };
    let first = request(observed.access_token()).send().await.unwrap();
    assert_eq!(first.status(), StatusCode::UNAUTHORIZED);

    let refresh = async || {
        service
            .refresh_once(
                credential_id,
                Some(observed.refresh_generation()),
                async || {
                    let mut refresh_token = refresh_token.lock().await;
                    let plan = endpoints.prepare_refresh(&plugin, &oauth_client, &refresh_token)?;
                    let tokens = oauth_client.refresh_tokens(&plugin, plan).await?;
                    *refresh_token = tokens.refresh_token.unwrap();
                    service.runtime().replace([lease(
                        tokens.access_token.unwrap(),
                        observed.refresh_generation() + 1,
                    )]);
                    Ok::<_, HostOauthError>(())
                },
            )
            .await
    };
    let (first_report, duplicate_report) = tokio::join!(refresh(), refresh());
    first_report.unwrap();
    duplicate_report.unwrap();

    let refreshed = service.runtime().credential(credential_id, false).unwrap();
    assert_eq!(
        refreshed.refresh_generation(),
        observed.refresh_generation() + 1
    );
    let success = request(refreshed.access_token()).send().await.unwrap();
    assert_eq!(success.status(), StatusCode::OK);
    let response: Value = serde_json::from_slice(&success.bytes().await.unwrap()).unwrap();
    assert_eq!(
        response["output"][0]["content"][0]["text"],
        contract["scenarios"]["responses-text"]["final_text"]
    );

    let evidence_response = client
        .get(format!("{origin}/evidence"))
        .send()
        .await
        .unwrap();
    let evidence: Value =
        serde_json::from_slice(&evidence_response.bytes().await.unwrap()).unwrap();
    assert_eq!(
        evidence["oauth"],
        json!(["authorize", "exchange", "responses_unauthorized", "refresh"])
    );
    assert_eq!(evidence["errors"], json!([]));
    assert_eq!(evidence["post_count"], 1);
    assert_eq!(evidence["responses"][0]["scenario"], "responses-text");
    println!("loopback OAuth evidence: {evidence}");
}

async fn retrying_oauth_issuer(
    first_status: StatusCode,
) -> (Arc<AtomicUsize>, String, tokio::task::JoinHandle<()>) {
    use axum::{
        Json, Router,
        body::Body,
        extract::State,
        response::{IntoResponse, Response},
        routing::post,
    };

    use futures_util::StreamExt;

    async fn refresh(
        State((posts, first_status)): State<(Arc<AtomicUsize>, StatusCode)>,
        body: String,
    ) -> Response {
        assert_eq!(
            body,
            "grant_type=refresh_token&refresh_token=fixture-refresh"
        );
        match posts.fetch_add(1, Ordering::Relaxed) {
            0 => (first_status, Json(json!({"error":"retry_later"}))).into_response(),
            1 => (StatusCode::OK, Json(json!({"access_token":"fresh"}))).into_response(),
            2 => {
                let chunks = futures_util::stream::once(async { Ok("{\"error\":") }).chain(
                    futures_util::stream::once(async {
                        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
                        Err(std::io::Error::other("fixture disconnected"))
                    }),
                );
                (StatusCode::SERVICE_UNAVAILABLE, Body::from_stream(chunks)).into_response()
            }
            _ => panic!("unexpected refresh attempt"),
        }
    }

    let posts = Arc::new(AtomicUsize::new(0));
    let router = Router::new()
        .route("/vendor/token", post(refresh))
        .route("/v1/responses", post(|| async { StatusCode::UNAUTHORIZED }))
        .with_state((Arc::clone(&posts), first_status));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let origin = format!("http://{}", listener.local_addr().unwrap());
    let server = tokio::spawn(async move { axum::serve(listener, router).await.unwrap() });
    (posts, origin, server)
}

#[tokio::test]
async fn concurrent_401_reports_share_a_failed_refresh_and_a_later_report_retries() {
    let (posts, origin, server) = retrying_oauth_issuer(StatusCode::SERVICE_UNAVAILABLE).await;
    let (plugin, oauth_client, client) = connector(&origin);
    let endpoints = HostOauthEndpoints::from_plugin(&plugin).unwrap();
    let service = HostOauthService::<()>::default();
    let credential_id = Uuid::new_v4();
    service.runtime().replace([HostOauthCredential::new(
        credential_id,
        "rejected".into(),
        None,
        0,
        HostOauthCredentialStatus::Active,
        (),
    )]);
    let observed = service.runtime().credential(credential_id, false).unwrap();
    let request = || {
        client
            .post(format!("{origin}/v1/responses"))
            .bearer_auth(observed.access_token())
            .send()
    };
    let (first, duplicate) = tokio::join!(request(), request());
    assert_eq!(first.unwrap().status(), StatusCode::UNAUTHORIZED);
    assert_eq!(duplicate.unwrap().status(), StatusCode::UNAUTHORIZED);

    let report = async || {
        service
            .refresh_once(
                credential_id,
                Some(observed.refresh_generation()),
                async || {
                    let plan =
                        endpoints.prepare_refresh(&plugin, &oauth_client, "fixture-refresh")?;
                    let tokens = oauth_client.refresh_tokens(&plugin, plan).await?;
                    assert_eq!(tokens.access_token.as_deref(), Some("fresh"));
                    Ok::<_, HostOauthError>(())
                },
            )
            .await
    };
    let (first, duplicate) = tokio::join!(report(), report());
    assert_eq!(
        posts.load(Ordering::Relaxed),
        1,
        "refresh POSTs in the failed flight"
    );
    assert!(matches!(
        first,
        Err(HostOauthError::RetryableRefreshRejection(error))
            if matches!(*error, HostOauthError::TokenEndpointStatus(503))
    ));
    assert!(matches!(
        duplicate,
        Err(HostOauthError::RetryableRefreshRejection(error))
            if matches!(*error, HostOauthError::TokenEndpointStatus(503))
    ));
    assert_eq!(
        service
            .runtime()
            .credential(credential_id, false)
            .unwrap()
            .refresh_generation(),
        0
    );

    report().await.unwrap();
    assert_eq!(posts.load(Ordering::Relaxed), 2);
    println!("OAuth issuer refresh POSTs: 1 shared 503, 1 successful independent retry");
    server.abort();
}

#[cfg(feature = "sqlite-backend")]
#[tokio::test]
async fn sqlite_generic_oauth_retries_after_protocol_rejection() {
    use ai_gateway::{
        application::{CodexConnectorError, CodexConnectorService, ControlPlaneCoordinator},
        persistence::{
            AuthRepository, CodexCredentialExportInput, CodexCredentialImportInput,
            CodexCredentialUpdateInput, ControlPlaneMutation, ControlPlaneRepository,
            LogicalChannelInput, RepositoryError, RoutingGroupInput,
            SystemSessionAffinitySettingsInput, UpstreamAccessInput, sqlite::SqliteDatabase,
        },
        routing::{PassiveHealthPolicy, RoutingRuntime},
        runtime_config::{RuntimeConfig, compile_runtime_config},
    };
    use ai_gateway_connector_host::ConnectorPlugins;

    let (posts, origin, server) = retrying_oauth_issuer(StatusCode::TOO_MANY_REQUESTS).await;
    let (plugin, _, _) = connector(&origin);
    let directory = tempfile::Builder::new()
        .permissions(std::fs::Permissions::from_mode(0o700))
        .tempdir()
        .unwrap();
    let database = Arc::new(
        SqliteDatabase::open(&directory.path().join("gateway.sqlite"))
            .await
            .unwrap(),
    );
    database.install_schema().await.unwrap();
    let repository = ControlPlaneRepository::from_sqlite(Arc::clone(&database));
    let actor = AuthRepository::from_sqlite(Arc::clone(&database))
        .bootstrap_admin("oauth-retry@example.test", "Admin", "$argon2id$fixture")
        .await
        .unwrap();
    repository.ensure_system_settings(serde_json::from_value(json!({
        "upstream": {"connect_timeout_seconds":1,"response_header_timeout_seconds":3,"stream_idle_timeout_seconds":3},
        "passive_health": {"connection_failure_threshold":3,"cooldown_seconds":30},
        "session_affinity": SystemSessionAffinitySettingsInput::default()
    })).unwrap()).await.unwrap();
    let runtime = Arc::new(RuntimeConfig::new_with_plugins(
        compile_runtime_config(repository.load_runtime().await.unwrap()).unwrap(),
        ConnectorPlugins::from_plugins([plugin]).unwrap(),
    ));
    let coordinator = ControlPlaneCoordinator::new(
        repository.clone(),
        Arc::clone(&runtime),
        RoutingRuntime::new(PassiveHealthPolicy::default()),
    );
    let service = CodexConnectorService::new(
        repository,
        coordinator.clone(),
        runtime,
        Arc::new(UpstreamClientRegistry::new()),
    )
    .await
    .unwrap()
    .for_oauth_plugin(PLUGIN_ID)
    .unwrap();
    let created = service
        .import_oauth_credential(
            actor,
            origin.clone(),
            CodexCredentialImportInput {
                label: "Anonymous fixture".into(),
                enabled: true,
                proxy_id: None,
                quota_threshold_percent: 95,
                id_token: None,
                access_token: "old-access".into(),
                refresh_token: "fixture-refresh".into(),
                account_id: None,
                user_id: None,
            },
        )
        .await
        .unwrap();
    let id = created.id;
    let group_id = Uuid::new_v4();
    coordinator
        .mutate(
            actor,
            ControlPlaneMutation::SaveRoutingGroup {
                id: group_id,
                input: RoutingGroupInput {
                    name: "OAuth retry group".into(),
                    enabled: true,
                },
                expected: None,
            },
        )
        .await
        .unwrap();
    let access = coordinator
        .mutate(
            actor,
            ControlPlaneMutation::CreateUpstreamAccess(UpstreamAccessInput {
                name: "OAuth retry access".into(),
                connector_kind: ConnectorKind::parse(PLUGIN_ID).unwrap(),
                base_url: origin,
                proxy_id: None,
                connect_timeout_ms: None,
                response_header_timeout_ms: None,
                stream_idle_timeout_ms: None,
                enabled: true,
            }),
        )
        .await
        .unwrap();
    let channel_id = Uuid::new_v4();
    let mut binding = LogicalChannelInput {
        name: "OAuth retry channel".into(),
        group_id,
        access_id: access.id,
        credential_id: Some(id),
        enabled: true,
    };
    let channel = coordinator
        .mutate(
            actor,
            ControlPlaneMutation::SaveLogicalChannel {
                id: channel_id,
                input: binding.clone(),
                expected: None,
            },
        )
        .await
        .unwrap();
    assert!(matches!(
        service.refresh_credential(actor, id).await,
        Err(CodexConnectorError::PluginUnavailable)
    ));
    assert_eq!(posts.load(Ordering::Relaxed), 1);
    let failed = service.credential(id).await.unwrap().unwrap();
    assert!(failed.account_id.is_none() && failed.user_id.is_none());
    assert_eq!(
        failed.last_error_code.as_deref(),
        Some("connector_plugin_unavailable")
    );
    let pending = async || {
        let mut connection = database.acquire_read().await.unwrap();
        sqlx::query_scalar::<_, i64>("SELECT count(*) FROM _gateway_codex_operations")
            .fetch_one(&mut *connection)
            .await
            .unwrap()
    };
    assert_eq!(
        pending().await,
        0,
        "complete 429 releases the refresh fence"
    );

    service
        .refresh_credential(actor, id)
        .await
        .expect("the same credential can refresh after 429");
    assert_eq!(posts.load(Ordering::Relaxed), 2);
    let exported = service
        .export_credentials(
            actor,
            CodexCredentialExportInput {
                credential_ids: vec![id],
                include_proxies: false,
            },
        )
        .await
        .unwrap();
    assert_eq!(exported.credentials[0].access_token, "fresh");
    let refreshed = service.credential(id).await.unwrap().unwrap();
    assert!(refreshed.last_error_code.is_none());
    let disabled = service
        .update_credential(
            actor,
            id,
            CodexCredentialUpdateInput {
                label: refreshed.label,
                enabled: false,
                proxy_id: None,
                quota_threshold_percent: 95,
            },
            refreshed.updated_at,
        )
        .await
        .unwrap();
    assert!(!service.credential(id).await.unwrap().unwrap().enabled);
    let item = &exported.credentials[0];
    let backup = serde_json::to_value(item).unwrap();
    assert!(backup.get("id_token").is_none());
    let replacement = service
        .import_oauth_credential(
            actor,
            item.base_url.clone().unwrap(),
            serde_json::from_value(backup.clone()).unwrap(),
        )
        .await
        .unwrap();
    assert_ne!(replacement.id, id);
    let restored = service
        .export_credentials(
            actor,
            CodexCredentialExportInput {
                credential_ids: vec![replacement.id],
                include_proxies: false,
            },
        )
        .await
        .unwrap();
    assert_eq!(
        serde_json::to_value(&restored.credentials[0]).unwrap(),
        backup
    );
    binding.credential_id = Some(replacement.id);
    coordinator
        .mutate(
            actor,
            ControlPlaneMutation::SaveLogicalChannel {
                id: channel_id,
                input: binding,
                expected: Some(channel.updated_at),
            },
        )
        .await
        .unwrap();
    service
        .delete_credential(actor, id, disabled.updated_at)
        .await
        .unwrap();
    assert!(service.credential(id).await.unwrap().is_none());

    assert!(matches!(
        service.refresh_credential(actor, replacement.id).await,
        Err(CodexConnectorError::UpstreamUnavailable)
    ));
    assert_eq!(posts.load(Ordering::Relaxed), 3);
    assert_eq!(pending().await, 1, "truncated 503 keeps the refresh fence");
    assert!(matches!(
        service.refresh_credential(actor, replacement.id).await,
        Err(CodexConnectorError::Repository(error)) if matches!(*error, RepositoryError::Conflict)
    ));
    assert_eq!(posts.load(Ordering::Relaxed), 3);
    database.close().await;
    server.abort();
}
