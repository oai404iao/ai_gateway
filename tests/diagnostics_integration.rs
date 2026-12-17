use std::{net::SocketAddr, sync::Arc, time::Duration};

use ai_gateway::{
    application::{DiagnosticsRecorder, ProxyService, RecordingRequestLogSink},
    domain::{
        ApiFormat, ApiOperation, DiagnosticsSettings, PassiveHealthSettings, SystemRuntimeSettings,
        UpstreamTimeoutDefaults,
    },
    http,
    persistence::{
        ApiKeyRecord, ChannelGroupRecord, ChannelRecord, ControlPlaneRecords, ModelRuleRecord,
        ModelRuleRouteCandidate, ModelRuleRoutingTier,
    },
    runtime_config::{
        DiagnosticsFileConfig, RuntimeConfig, compile_control_plane_with_system_settings,
    },
};
use axum::{
    Router,
    body::{Body, to_bytes},
    http::{HeaderValue, Request, StatusCode, header::CONTENT_TYPE},
    response::Response,
    routing::post,
};
use rust_decimal::Decimal;
use serde_json::{Value, json};
use tokio::{net::TcpListener, task::JoinHandle};
use tower::ServiceExt;
use uuid::Uuid;

const CLIENT_KEY: &str = "diag-client-key";

struct TestServer {
    addr: SocketAddr,
    handle: JoinHandle<()>,
}

impl Drop for TestServer {
    fn drop(&mut self) {
        self.handle.abort();
    }
}

async fn spawn_upstream(router: Router) -> TestServer {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let handle = tokio::spawn(async move {
        axum::serve(listener, router).await.unwrap();
    });
    TestServer { addr, handle }
}

fn build_runtime(upstream_base: &str, diagnostics: DiagnosticsSettings) -> Arc<RuntimeConfig> {
    let user_id = Uuid::new_v4();
    let group_id = Uuid::new_v4();
    let logical_channel_id = Uuid::new_v4();
    let access_id = Uuid::new_v4();
    let chat_channel_id = Uuid::new_v4();
    let images_channel_id = Uuid::new_v4();
    let responses_channel_id = Uuid::new_v4();
    let search_channel_id = Uuid::new_v4();
    let model_id = Uuid::new_v4();
    let now = chrono::Utc::now();

    let records = ControlPlaneRecords {
        api_keys: vec![ApiKeyRecord {
            id: Uuid::new_v4(),
            user_id,
            user_status: "active".into(),
            secret_value: CLIENT_KEY.into(),
            status: "active".into(),
            expires_at: None,
            permissions: vec!["proxy".into()],
            allowed_group_ids: vec![group_id],
            allowed_channel_ids: vec![],
            requests_per_minute: None,
            max_concurrent_requests: None,
            quota_limit_amount: None,
            quota_used_amount: Decimal::ZERO,
        }],
        models: vec![],
        groups: vec![ChannelGroupRecord {
            id: group_id,
            name: "default".into(),
            enabled: true,
        }],
        channels: vec![
            ChannelRecord {
                id: chat_channel_id,
                channel_group_id: group_id,
                logical_channel_id,
                access_id,
                api_operation: ApiOperation::ChatCompletions,
                connector_kind: ai_gateway::domain::ConnectorKind::OpenAiCompatible,
                request_compression: ai_gateway::domain::RequestCompression::default(),
                access_revision: Uuid::new_v4(),
                capability_revision: Uuid::new_v4(),
                name: "chat-upstream".into(),
                base_url: upstream_base.into(),
                enabled: true,
                auto_disabled: false,
                auto_disable_allowed: false,
                billing_multiplier: Decimal::ONE,
                proxy_id: None,
                config_template_id: None,
                override_document: json!({}),
                connect_timeout_ms: None,
                response_header_timeout_ms: None,
                stream_idle_timeout_ms: None,
                upstream_auth_kind: "bearer".into(),
                upstream_auth_header_name: None,
                upstream_api_key: Some("up-secret".into()),
                available_models: vec!["gpt-test".into()],
                test_model: None,
                test_pricing_model_id: None,
                credential: None,
                credential_binding_revision: Uuid::new_v4(),
            },
            ChannelRecord {
                id: images_channel_id,
                channel_group_id: group_id,
                logical_channel_id,
                access_id,
                api_operation: ApiOperation::ImagesGeneration,
                connector_kind: ai_gateway::domain::ConnectorKind::OpenAiCompatible,
                request_compression: ai_gateway::domain::RequestCompression::default(),
                access_revision: Uuid::new_v4(),
                capability_revision: Uuid::new_v4(),
                name: "images-upstream".into(),
                base_url: upstream_base.into(),
                enabled: true,
                auto_disabled: false,
                auto_disable_allowed: false,
                billing_multiplier: Decimal::ONE,
                proxy_id: None,
                config_template_id: None,
                override_document: json!({}),
                connect_timeout_ms: None,
                response_header_timeout_ms: None,
                stream_idle_timeout_ms: None,
                upstream_auth_kind: "bearer".into(),
                upstream_auth_header_name: None,
                upstream_api_key: Some("up-secret".into()),
                available_models: vec!["gpt-image-1".into()],
                test_model: None,
                test_pricing_model_id: None,
                credential: None,
                credential_binding_revision: Uuid::new_v4(),
            },
            ChannelRecord {
                id: responses_channel_id,
                channel_group_id: group_id,
                logical_channel_id,
                access_id,
                api_operation: ApiOperation::Responses,
                connector_kind: ai_gateway::domain::ConnectorKind::OpenAiCompatible,
                request_compression: ai_gateway::domain::RequestCompression::default(),
                access_revision: Uuid::new_v4(),
                capability_revision: Uuid::new_v4(),
                name: "responses-upstream".into(),
                base_url: upstream_base.into(),
                enabled: true,
                auto_disabled: false,
                auto_disable_allowed: false,
                billing_multiplier: Decimal::ONE,
                proxy_id: None,
                config_template_id: None,
                override_document: json!({}),
                connect_timeout_ms: None,
                response_header_timeout_ms: None,
                stream_idle_timeout_ms: None,
                upstream_auth_kind: "bearer".into(),
                upstream_auth_header_name: None,
                upstream_api_key: Some("up-secret".into()),
                available_models: vec!["gpt-resp".into()],
                test_model: None,
                test_pricing_model_id: None,
                credential: None,
                credential_binding_revision: Uuid::new_v4(),
            },
            ChannelRecord {
                id: search_channel_id,
                channel_group_id: group_id,
                logical_channel_id,
                access_id,
                api_operation: ApiOperation::StandaloneWebSearch,
                connector_kind: ai_gateway::domain::ConnectorKind::OpenAiCompatible,
                request_compression: ai_gateway::domain::RequestCompression::default(),
                access_revision: Uuid::new_v4(),
                capability_revision: Uuid::new_v4(),
                name: "search-upstream".into(),
                base_url: upstream_base.into(),
                enabled: true,
                auto_disabled: false,
                auto_disable_allowed: false,
                billing_multiplier: Decimal::ONE,
                proxy_id: None,
                config_template_id: None,
                override_document: json!({}),
                connect_timeout_ms: None,
                response_header_timeout_ms: None,
                stream_idle_timeout_ms: None,
                upstream_auth_kind: "bearer".into(),
                upstream_auth_header_name: None,
                upstream_api_key: Some("up-secret".into()),
                available_models: vec!["gpt-search".into()],
                test_model: None,
                test_pricing_model_id: None,
                credential: None,
                credential_binding_revision: Uuid::new_v4(),
            },
        ],
        model_rules: vec![
            ModelRuleRecord {
                id: Uuid::new_v4(),
                client_model: "gpt-test".into(),
                api_format: ApiFormat::OpenAiChatCompletions.as_str().into(),
                api_operation: ApiOperation::ChatCompletions,
                model_id,
                model_enabled: true,
                model_currency: "USD".into(),
                price_unit_tokens: 1_000_000,
                price_effective_at: now,
                input_unit_price: Decimal::ONE,
                cached_input_unit_price: Decimal::ZERO,
                cache_write_unit_price: Decimal::ZERO,
                output_unit_price: Decimal::ONE,
                advanced_billing: json!({}),
                routing_tiers: vec![ModelRuleRoutingTier {
                    priority: 1,
                    selection_strategy: "weighted_round_robin".into(),
                    candidates: vec![ModelRuleRouteCandidate {
                        channel_id: chat_channel_id,
                        upstream_model: "gpt-test".into(),
                        weight: 1,
                    }],
                }],
                enabled: true,
            },
            ModelRuleRecord {
                id: Uuid::new_v4(),
                client_model: "gpt-image-1".into(),
                api_format: ApiFormat::OpenAiImages.as_str().into(),
                api_operation: ApiOperation::ImagesGeneration,
                model_id,
                model_enabled: true,
                model_currency: "USD".into(),
                price_unit_tokens: 1_000_000,
                price_effective_at: now,
                input_unit_price: Decimal::ONE,
                cached_input_unit_price: Decimal::ZERO,
                cache_write_unit_price: Decimal::ZERO,
                output_unit_price: Decimal::ONE,
                advanced_billing: json!({}),
                routing_tiers: vec![ModelRuleRoutingTier {
                    priority: 1,
                    selection_strategy: "weighted_round_robin".into(),
                    candidates: vec![ModelRuleRouteCandidate {
                        channel_id: images_channel_id,
                        upstream_model: "gpt-image-1".into(),
                        weight: 1,
                    }],
                }],
                enabled: true,
            },
            ModelRuleRecord {
                id: Uuid::new_v4(),
                client_model: "gpt-resp".into(),
                api_format: ApiFormat::OpenAiResponses.as_str().into(),
                api_operation: ApiOperation::Responses,
                model_id,
                model_enabled: true,
                model_currency: "USD".into(),
                price_unit_tokens: 1_000_000,
                price_effective_at: now,
                input_unit_price: Decimal::ONE,
                cached_input_unit_price: Decimal::ZERO,
                cache_write_unit_price: Decimal::ZERO,
                output_unit_price: Decimal::ONE,
                advanced_billing: json!({}),
                routing_tiers: vec![ModelRuleRoutingTier {
                    priority: 1,
                    selection_strategy: "weighted_round_robin".into(),
                    candidates: vec![ModelRuleRouteCandidate {
                        channel_id: responses_channel_id,
                        upstream_model: "gpt-resp".into(),
                        weight: 1,
                    }],
                }],
                enabled: true,
            },
            ModelRuleRecord {
                id: Uuid::new_v4(),
                client_model: "gpt-search".into(),
                api_format: ApiFormat::OpenAiResponses.as_str().into(),
                api_operation: ApiOperation::StandaloneWebSearch,
                model_id,
                model_enabled: true,
                model_currency: "USD".into(),
                price_unit_tokens: 1_000_000,
                price_effective_at: now,
                input_unit_price: Decimal::ONE,
                cached_input_unit_price: Decimal::ZERO,
                cache_write_unit_price: Decimal::ZERO,
                output_unit_price: Decimal::ONE,
                advanced_billing: json!({}),
                routing_tiers: vec![ModelRuleRoutingTier {
                    priority: 1,
                    selection_strategy: "weighted_round_robin".into(),
                    candidates: vec![ModelRuleRouteCandidate {
                        channel_id: search_channel_id,
                        upstream_model: "gpt-search".into(),
                        weight: 1,
                    }],
                }],
                enabled: true,
            },
        ],
        proxies: vec![],
        templates: vec![],
    };

    let settings = SystemRuntimeSettings::new(
        UpstreamTimeoutDefaults::new(
            Duration::from_secs(2),
            Duration::from_secs(5),
            Duration::from_secs(5),
        ),
        PassiveHealthSettings::default(),
    )
    .with_diagnostics(diagnostics);

    let compiled = compile_control_plane_with_system_settings(records, settings).unwrap();
    Arc::new(RuntimeConfig::new(compiled))
}

async fn send_proxy_request(app: &Router, path: &str, body: Value) -> (StatusCode, Vec<u8>) {
    let request = Request::builder()
        .method("POST")
        .uri(path)
        .header("authorization", format!("Bearer {CLIENT_KEY}"))
        .header(CONTENT_TYPE, "application/json")
        .body(Body::from(serde_json::to_vec(&body).unwrap()))
        .unwrap();
    let response = app.clone().oneshot(request).await.unwrap();
    let status = response.status();
    let bytes = to_bytes(response.into_body(), 1024 * 1024).await.unwrap();
    (status, bytes.to_vec())
}

#[tokio::test]
async fn completed_upstream_capture_and_skip_image_operations_work() {
    let upstream = spawn_upstream(
        Router::new()
            .route(
                "/v1/chat/completions",
                post(|| async {
                    let mut resp = Response::new(Body::from(
                        r#"{"id":"cmpl-1","choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}"#,
                    ));
                    resp.headers_mut()
                        .insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
                    resp.headers_mut()
                        .insert("x-upstream-trace", HeaderValue::from_static("raw-secret-id"));
                    resp
                }),
            )
            .route(
                "/v1/images/generations",
                post(|| async {
                    let mut resp = Response::new(Body::from(
                        r#"{"created":1,"data":[{"b64_json":"AAAA"}],"usage":{"input_tokens":4,"output_tokens":2}}"#,
                    ));
                    resp.headers_mut()
                        .insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
                    resp
                }),
            ),
    )
    .await;

    let temp = tempfile::tempdir().unwrap();
    let sink = Arc::new(RecordingRequestLogSink::default());
    let runtime = build_runtime(
        &format!("http://{}", upstream.addr),
        DiagnosticsSettings::new(true, true, true, 4 * 1024 * 1024, 64 * 1024),
    );
    let (recorder, worker) = DiagnosticsRecorder::start(
        &DiagnosticsFileConfig {
            directory: Some(temp.path().to_path_buf()),
            queue_capacity: 32,
            max_total_bytes: 10 * 1024 * 1024,
        },
        Arc::clone(&runtime),
    );
    let proxy = ProxyService::with_log_sink(runtime, Default::default(), sink.clone())
        .unwrap()
        .with_diagnostics(recorder.clone());
    let app = http::router(proxy);

    let (status, _) = send_proxy_request(
        &app,
        "/v1/chat/completions",
        json!({"model": "gpt-test", "messages": [{"role": "user", "content": "hi"}]}),
    )
    .await;
    assert_eq!(status, StatusCode::OK);

    let (img_status, _) = send_proxy_request(
        &app,
        "/v1/images/generations",
        json!({"model": "gpt-image-1", "prompt": "a cat"}),
    )
    .await;
    assert_eq!(img_status, StatusCode::OK);

    worker.unwrap().shutdown().await;
    let events = sink.events();
    assert_eq!(events.len(), 2);

    let chat_diag = recorder
        .read_record(events[0].id)
        .await
        .unwrap()
        .expect("chat request must be captured");
    assert_eq!(chat_diag["trigger_kind"], "completed_upstream_capture");
    assert_eq!(chat_diag["upstream_status"], 200);
    assert_eq!(chat_diag["upstream_body_encoding"], "utf8");
    assert_eq!(chat_diag["upstream_body_truncated"], false);
    assert!(
        chat_diag["upstream_body"]
            .as_str()
            .unwrap()
            .contains("cmpl-1")
    );
    assert!(
        chat_diag["upstream_headers"]
            .as_array()
            .unwrap()
            .iter()
            .any(|pair| pair[0] == "x-upstream-trace" && pair[1] == "raw-secret-id")
    );

    // Images operation skipped when skip_image_operations=true.
    assert!(recorder.read_record(events[1].id).await.unwrap().is_none());
}

#[tokio::test]
async fn anomalies_capture_succeeded_without_usage_usage_clamped_http_error_and_truncation() {
    let upstream = spawn_upstream(
        Router::new()
            .route(
                "/v1/chat/completions",
                post(|req: Request<Body>| async move {
                    let body = to_bytes(req.into_body(), 1024 * 1024).await.unwrap();
                    let json: Value = serde_json::from_slice(&body).unwrap();
                    let mode = json["messages"][0]["content"].as_str().unwrap_or("");
                    match mode {
                        "no_usage" => {
                            let mut resp = Response::new(Body::from(
                                "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n",
                            ));
                            resp.headers_mut()
                                .insert(CONTENT_TYPE, HeaderValue::from_static("text/event-stream"));
                            resp
                        }
                        "clamped" => {
                            let mut resp = Response::new(Body::from(
                                r#"{"id":"c-1","usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":25}}}"#,
                            ));
                            resp.headers_mut()
                                .insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
                            resp
                        }
                        "http_error" => {
                            let mut resp = Response::new(Body::from(
                                r#"{"error":{"message":"upstream exploded with a very long payload that exceeds limit"}}"#,
                            ));
                            *resp.status_mut() = StatusCode::INTERNAL_SERVER_ERROR;
                            resp.headers_mut()
                                .insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
                            resp
                        }
                        _ => Response::new(Body::from("{}")),
                    }
                }),
            ),
    )
    .await;

    let temp = tempfile::tempdir().unwrap();
    let sink = Arc::new(RecordingRequestLogSink::default());
    // capture_anomalies=true, capture_upstream_response=false, tight max_response_body_bytes=24
    let runtime = build_runtime(
        &format!("http://{}", upstream.addr),
        DiagnosticsSettings::new(true, false, true, 24, 128),
    );
    let (recorder, worker) = DiagnosticsRecorder::start(
        &DiagnosticsFileConfig {
            directory: Some(temp.path().to_path_buf()),
            queue_capacity: 32,
            max_total_bytes: 10 * 1024 * 1024,
        },
        Arc::clone(&runtime),
    );
    let proxy = ProxyService::with_log_sink(runtime, Default::default(), sink.clone())
        .unwrap()
        .with_diagnostics(recorder.clone());
    let app = http::router(proxy);

    for mode in ["no_usage", "clamped", "http_error"] {
        let _ = send_proxy_request(
            &app,
            "/v1/chat/completions",
            json!({"model": "gpt-test", "messages": [{"role": "user", "content": mode}]}),
        )
        .await;
    }

    worker.unwrap().shutdown().await;
    let events = sink.events();
    assert_eq!(events.len(), 3);

    // 1) succeeded_without_usage
    let no_usage = recorder
        .read_record(events[0].id)
        .await
        .unwrap()
        .expect("succeeded_without_usage must be captured");
    assert_eq!(no_usage["trigger_kind"], "succeeded_without_usage");
    assert!(no_usage["stream_tail"].as_str().unwrap().contains("[DONE]"));
    assert!(no_usage["request_body"].as_str().is_some());

    // 2) usage_clamped
    let clamped = recorder
        .read_record(events[1].id)
        .await
        .unwrap()
        .expect("usage_clamped must be captured");
    assert_eq!(clamped["trigger_kind"], "usage_clamped");
    assert_eq!(clamped["usage_diagnostic"]["was_clamped"], true);
    assert_eq!(
        clamped["usage_diagnostic"]["parsed_usage"]["cached_input_tokens"],
        10
    );

    // 3) upstream_http_error + truncation
    let http_err = recorder
        .read_record(events[2].id)
        .await
        .unwrap()
        .expect("upstream_http_error must be captured");
    assert_eq!(http_err["trigger_kind"], "upstream_http_error");
    assert_eq!(http_err["upstream_status"], 500);
    assert_eq!(http_err["upstream_body_truncated"], true);
    assert_eq!(http_err["upstream_body"].as_str().unwrap().len(), 24);
    assert!(http_err["upstream_body_bytes"].as_u64().unwrap() > 24);
}

#[tokio::test]
async fn responses_large_usage_attribution_is_billed_and_stripped_from_sse_and_json() {
    let mut items = serde_json::Map::new();
    for i in 0..1200 {
        items.insert(
            format!("item_{i:04}"),
            json!({"input_tokens": 100, "output_tokens": 50, "metadata": "a".repeat(80)}),
        );
    }
    let large_usage = json!({
        "input_tokens": 120_000,
        "input_tokens_details": {"cached_tokens": 90_000},
        "output_tokens": 4_500,
        "output_tokens_details": {"reasoning_tokens": 1_200},
        "total_tokens": 124_500,
        "attribution": {"items": items},
    });
    assert!(serde_json::to_vec(&large_usage).unwrap().len() > 100 * 1024);

    let sse_usage = large_usage.clone();
    let json_usage = large_usage.clone();
    let upstream = spawn_upstream(Router::new().route(
        "/v1/responses",
        post(move |req: Request<Body>| {
            let sse_usage = sse_usage.clone();
            let json_usage = json_usage.clone();
            async move {
                let body = to_bytes(req.into_body(), 1024 * 1024).await.unwrap();
                let payload: Value = serde_json::from_slice(&body).unwrap();
                if payload["stream"] == Value::Bool(true) {
                    let completed = json!({
                        "type": "response.completed",
                        "response": {
                            "id": "resp_sse_1",
                            "status": "completed",
                            "usage": sse_usage,
                        }
                    });
                    let sse = format!(
                        "event: response.output_text.delta\ndata: {{\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}}\n\nevent: response.completed\ndata: {completed}\n\n"
                    );
                    let mut resp = Response::new(Body::from(sse));
                    resp.headers_mut()
                        .insert(CONTENT_TYPE, HeaderValue::from_static("text/event-stream"));
                    resp
                } else {
                    let json_body = serde_json::to_vec(&json!({
                        "id": "resp_json_1",
                        "status": "completed",
                        "usage": json_usage,
                    }))
                    .unwrap();
                    let mut resp = Response::new(Body::from(json_body));
                    resp.headers_mut()
                        .insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
                    resp
                }
            }
        }),
    ))
    .await;

    let temp = tempfile::tempdir().unwrap();
    let sink = Arc::new(RecordingRequestLogSink::default());
    let runtime = build_runtime(
        &format!("http://{}", upstream.addr),
        DiagnosticsSettings::new(true, false, true, 64 * 1024, 32 * 1024),
    );
    let (recorder, worker) = DiagnosticsRecorder::start(
        &DiagnosticsFileConfig {
            directory: Some(temp.path().to_path_buf()),
            queue_capacity: 32,
            max_total_bytes: 10 * 1024 * 1024,
        },
        Arc::clone(&runtime),
    );
    let proxy = ProxyService::with_log_sink(runtime, Default::default(), sink.clone())
        .unwrap()
        .with_diagnostics(recorder.clone());
    let app = http::router(proxy);

    // 1) SSE request
    let (sse_status, sse_bytes) = send_proxy_request(
        &app,
        "/v1/responses",
        json!({"model": "gpt-resp", "input": "hi", "stream": true}),
    )
    .await;
    assert_eq!(sse_status, StatusCode::OK);
    let sse_text = String::from_utf8(sse_bytes).unwrap();
    assert!(!sse_text.contains("\"attribution\""));
    assert!(sse_text.contains("\"delta\":\"hi\""));
    let completed_data = sse_text
        .lines()
        .filter_map(|line| line.strip_prefix("data: "))
        .next_back()
        .unwrap();
    let completed_json: Value = serde_json::from_str(completed_data).unwrap();
    assert_eq!(completed_json["response"]["id"], "resp_sse_1");
    assert_eq!(completed_json["response"]["usage"]["input_tokens"], 120_000);
    assert_eq!(completed_json["response"]["usage"]["output_tokens"], 4_500);
    assert!(
        completed_json["response"]["usage"]
            .get("attribution")
            .is_none()
    );

    // 2) Non-streaming JSON request
    let (json_status, json_bytes) = send_proxy_request(
        &app,
        "/v1/responses",
        json!({"model": "gpt-resp", "input": "hi", "stream": false}),
    )
    .await;
    assert_eq!(json_status, StatusCode::OK);
    let parsed_json: Value = serde_json::from_slice(&json_bytes).unwrap();
    assert_eq!(parsed_json["id"], "resp_json_1");
    assert_eq!(parsed_json["usage"]["input_tokens"], 120_000);
    assert_eq!(parsed_json["usage"]["output_tokens"], 4_500);
    assert!(parsed_json["usage"].get("attribution").is_none());

    worker.unwrap().shutdown().await;
    let events = sink.events();
    assert_eq!(events.len(), 2);
    for event in &events {
        let billing = event.billing.as_ref().expect("billing present");
        let usage = billing.usage.as_ref().expect("large usage must be metered");
        assert_eq!(usage.input_tokens, 120_000);
        assert_eq!(usage.cached_input_tokens, 90_000);
        assert_eq!(usage.output_tokens, 4_500);
        assert_eq!(usage.reasoning_tokens, 1_200);
        assert!(
            recorder.read_record(event.id).await.unwrap().is_none(),
            "no anomaly diagnostic should be emitted for parsed large usage"
        );
    }
}

#[tokio::test]
async fn standalone_web_search_does_not_emit_succeeded_without_usage_diagnostic() {
    let upstream = spawn_upstream(Router::new().route(
        "/v1/alpha/search",
        post(|| async move {
            let mut resp = Response::new(Body::from(r#"{"results":[{"title":"ok"}]}"#));
            resp.headers_mut()
                .insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
            resp
        }),
    ))
    .await;

    let temp = tempfile::tempdir().unwrap();
    let sink = Arc::new(RecordingRequestLogSink::default());
    let runtime = build_runtime(
        &format!("http://{}", upstream.addr),
        DiagnosticsSettings::new(true, false, true, 64 * 1024, 32 * 1024),
    );
    let (recorder, worker) = DiagnosticsRecorder::start(
        &DiagnosticsFileConfig {
            directory: Some(temp.path().to_path_buf()),
            queue_capacity: 32,
            max_total_bytes: 10 * 1024 * 1024,
        },
        Arc::clone(&runtime),
    );
    let proxy = ProxyService::with_log_sink(runtime, Default::default(), sink.clone())
        .unwrap()
        .with_diagnostics(recorder.clone());
    let app = http::router(proxy);

    let (status, _) = send_proxy_request(
        &app,
        "/v1/alpha/search",
        json!({"model": "gpt-search", "query": "rust"}),
    )
    .await;
    assert_eq!(status, StatusCode::OK);

    worker.unwrap().shutdown().await;
    let events = sink.events();
    assert_eq!(events.len(), 1);
    assert_eq!(events[0].api_operation, ApiOperation::StandaloneWebSearch);
    assert!(
        recorder.read_record(events[0].id).await.unwrap().is_none(),
        "web_search must not emit succeeded_without_usage diagnostic"
    );
}
