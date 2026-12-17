use std::{
    net::SocketAddr,
    sync::{Arc, Mutex},
};

use axum::{
    Router,
    body::Body,
    extract::State,
    http::{HeaderMap, HeaderValue, Request, StatusCode},
    response::Response,
    routing::post,
};
use chrono::Utc;
use http_body_util::BodyExt;
use rust_decimal::Decimal;
use serde_json::{Value, json};
use tokio::net::TcpListener;
use tower::ServiceExt;
use uuid::Uuid;

use ai_gateway::{
    application::{ProxyService, RequestLogSink},
    domain::{
        ApiOperation, AutomaticDisableSettings, ConnectorKind, PassiveHealthSettings,
        RequestCompression, RequestLogEvent, RequestLogOutcome, RequestRetrySettings,
        ResponsesWebSocketSettings, ScheduledTestingSettings, SessionAffinitySettings,
        SystemRuntimeSettings, UpstreamTimeoutDefaults,
    },
    http,
    persistence::{
        ApiKeyRecord, ChannelGroupRecord, ChannelRecord, ControlPlaneRecords, ModelRecord,
        ModelRuleRecord, ModelRuleRouteCandidate, ModelRuleRoutingTier,
    },
    runtime_config::{
        RuntimeConfig, compile_control_plane, compile_control_plane_with_system_settings,
    },
};

const CLIENT_KEY: &str = "sk-service-tier-codex-test";

#[derive(Clone, Default)]
struct RecordingSink {
    events: Arc<Mutex<Vec<RequestLogEvent>>>,
}

impl RecordingSink {
    fn events(&self) -> Vec<RequestLogEvent> {
        self.events.lock().unwrap().clone()
    }
}

impl RequestLogSink for RecordingSink {
    fn try_record(&self, event: RequestLogEvent) {
        self.events.lock().unwrap().push(event);
    }
}

#[derive(Clone)]
struct MockUpstreamState {
    hits: Arc<Mutex<usize>>,
    content_type: &'static str,
    body: Vec<u8>,
}

async fn mock_upstream_handler(State(state): State<MockUpstreamState>) -> Response {
    *state.hits.lock().unwrap() += 1;
    Response::builder()
        .status(StatusCode::OK)
        .header("content-type", state.content_type)
        .body(Body::from(state.body))
        .unwrap()
}

async fn start_mock_upstream(
    content_type: &'static str,
    body: Vec<u8>,
) -> (SocketAddr, Arc<Mutex<usize>>) {
    let hits = Arc::new(Mutex::new(0));
    let state = MockUpstreamState {
        hits: Arc::clone(&hits),
        content_type,
        body,
    };
    let app = Router::new()
        .route("/v1/chat/completions", post(mock_upstream_handler))
        .route("/v1/responses", post(mock_upstream_handler))
        .with_state(state);
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (address, hits)
}

fn build_records(
    upstream_url: &str,
    advanced_billing: Value,
    include_ws: bool,
) -> ControlPlaneRecords {
    let group_id = Uuid::new_v4();
    let chat_channel_id = Uuid::new_v4();
    let responses_channel_id = Uuid::new_v4();
    let ws_channel_id = Uuid::new_v4();
    let model_id = Uuid::new_v4();
    let legacy_model_id = Uuid::new_v4();
    let now = Utc::now();

    let mut channels = vec![
        ChannelRecord {
            id: chat_channel_id,
            channel_group_id: group_id,
            logical_channel_id: Uuid::new_v4(),
            access_id: Uuid::new_v4(),
            api_operation: ApiOperation::ChatCompletions,
            connector_kind: ConnectorKind::OpenAiCompatible,
            request_compression: RequestCompression::Default,
            credential: None,
            credential_binding_revision: Uuid::new_v4(),
            access_revision: Uuid::new_v4(),
            capability_revision: Uuid::new_v4(),
            name: "chat-upstream".into(),
            base_url: upstream_url.into(),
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
            upstream_auth_kind: "none".into(),
            upstream_auth_header_name: None,
            upstream_api_key: None,
            available_models: vec!["gpt-5.4".into(), "legacy-model".into()],
            test_model: None,
            test_pricing_model_id: None,
        },
        ChannelRecord {
            id: responses_channel_id,
            channel_group_id: group_id,
            logical_channel_id: Uuid::new_v4(),
            access_id: Uuid::new_v4(),
            api_operation: ApiOperation::Responses,
            connector_kind: ConnectorKind::OpenAiCompatible,
            request_compression: RequestCompression::Default,
            credential: None,
            credential_binding_revision: Uuid::new_v4(),
            access_revision: Uuid::new_v4(),
            capability_revision: Uuid::new_v4(),
            name: "responses-upstream".into(),
            base_url: upstream_url.into(),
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
            upstream_auth_kind: "none".into(),
            upstream_auth_header_name: None,
            upstream_api_key: None,
            available_models: vec!["gpt-5.4".into(), "legacy-model".into()],
            test_model: None,
            test_pricing_model_id: None,
        },
    ];
    let mut model_rules = vec![
        ModelRuleRecord {
            id: Uuid::new_v4(),
            client_model: "gpt-5.4".into(),
            api_format: "open_ai_chat_completions".into(),
            api_operation: ApiOperation::ChatCompletions,
            model_id,
            model_enabled: true,
            model_currency: "USD".into(),
            price_unit_tokens: 1,
            price_effective_at: now,
            input_unit_price: Decimal::ONE,
            cached_input_unit_price: Decimal::ZERO,
            cache_write_unit_price: Decimal::ZERO,
            output_unit_price: Decimal::from(2),
            advanced_billing: advanced_billing.clone(),
            routing_tiers: vec![ModelRuleRoutingTier {
                priority: 0,
                selection_strategy: "weighted_random".into(),
                candidates: vec![ModelRuleRouteCandidate {
                    channel_id: chat_channel_id,
                    upstream_model: "gpt-5.4".into(),
                    weight: 1,
                }],
            }],
            enabled: true,
        },
        ModelRuleRecord {
            id: Uuid::new_v4(),
            client_model: "gpt-5.4".into(),
            api_format: "open_ai_responses".into(),
            api_operation: ApiOperation::Responses,
            model_id,
            model_enabled: true,
            model_currency: "USD".into(),
            price_unit_tokens: 1,
            price_effective_at: now,
            input_unit_price: Decimal::ONE,
            cached_input_unit_price: Decimal::ZERO,
            cache_write_unit_price: Decimal::ZERO,
            output_unit_price: Decimal::from(2),
            advanced_billing: advanced_billing.clone(),
            routing_tiers: vec![ModelRuleRoutingTier {
                priority: 0,
                selection_strategy: "weighted_random".into(),
                candidates: vec![ModelRuleRouteCandidate {
                    channel_id: responses_channel_id,
                    upstream_model: "gpt-5.4".into(),
                    weight: 1,
                }],
            }],
            enabled: true,
        },
        ModelRuleRecord {
            id: Uuid::new_v4(),
            client_model: "legacy-model".into(),
            api_format: "open_ai_chat_completions".into(),
            api_operation: ApiOperation::ChatCompletions,
            model_id: legacy_model_id,
            model_enabled: true,
            model_currency: "USD".into(),
            price_unit_tokens: 1,
            price_effective_at: now,
            input_unit_price: Decimal::ONE,
            cached_input_unit_price: Decimal::ZERO,
            cache_write_unit_price: Decimal::ZERO,
            output_unit_price: Decimal::from(2),
            advanced_billing: json!({}),
            routing_tiers: vec![ModelRuleRoutingTier {
                priority: 0,
                selection_strategy: "weighted_random".into(),
                candidates: vec![ModelRuleRouteCandidate {
                    channel_id: chat_channel_id,
                    upstream_model: "legacy-model".into(),
                    weight: 1,
                }],
            }],
            enabled: true,
        },
    ];

    if include_ws {
        channels.push(ChannelRecord {
            id: ws_channel_id,
            channel_group_id: group_id,
            logical_channel_id: Uuid::new_v4(),
            access_id: Uuid::new_v4(),
            api_operation: ApiOperation::ResponsesWebSocket,
            connector_kind: ConnectorKind::OpenAiCompatible,
            request_compression: RequestCompression::Default,
            credential: None,
            credential_binding_revision: Uuid::new_v4(),
            access_revision: Uuid::new_v4(),
            capability_revision: Uuid::new_v4(),
            name: "ws-upstream".into(),
            base_url: upstream_url.into(),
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
            upstream_auth_kind: "none".into(),
            upstream_auth_header_name: None,
            upstream_api_key: None,
            available_models: vec!["gpt-5.4".into()],
            test_model: None,
            test_pricing_model_id: None,
        });
        model_rules.push(ModelRuleRecord {
            id: Uuid::new_v4(),
            client_model: "gpt-5.4".into(),
            api_format: "open_ai_responses".into(),
            api_operation: ApiOperation::ResponsesWebSocket,
            model_id,
            model_enabled: true,
            model_currency: "USD".into(),
            price_unit_tokens: 1,
            price_effective_at: now,
            input_unit_price: Decimal::ONE,
            cached_input_unit_price: Decimal::ZERO,
            cache_write_unit_price: Decimal::ZERO,
            output_unit_price: Decimal::from(2),
            advanced_billing: advanced_billing.clone(),
            routing_tiers: vec![ModelRuleRoutingTier {
                priority: 0,
                selection_strategy: "weighted_random".into(),
                candidates: vec![ModelRuleRouteCandidate {
                    channel_id: ws_channel_id,
                    upstream_model: "gpt-5.4".into(),
                    weight: 1,
                }],
            }],
            enabled: true,
        });
    }

    ControlPlaneRecords {
        api_keys: vec![ApiKeyRecord {
            id: Uuid::new_v4(),
            user_id: Uuid::new_v4(),
            user_status: "active".into(),
            secret_value: CLIENT_KEY.into(),
            status: "active".into(),
            expires_at: None,
            permissions: vec!["proxy".into(), "models.read".into()],
            allowed_group_ids: vec![group_id],
            allowed_channel_ids: vec![],
            requests_per_minute: None,
            max_concurrent_requests: None,
            quota_limit_amount: None,
            quota_used_amount: Decimal::ZERO,
        }],
        models: vec![
            ModelRecord {
                id: model_id,
                source_model_id: "gpt-5.4".into(),
                display_name: "GPT-5.4".into(),
                currency: "USD".into(),
                price_unit_tokens: 1,
                price_effective_at: now,
                input_unit_price: Decimal::ONE,
                cached_input_unit_price: Decimal::ZERO,
                cache_write_unit_price: Decimal::ZERO,
                output_unit_price: Decimal::from(2),
                advanced_billing,
            },
            ModelRecord {
                id: legacy_model_id,
                source_model_id: "legacy-model".into(),
                display_name: "Legacy Model".into(),
                currency: "USD".into(),
                price_unit_tokens: 1,
                price_effective_at: now,
                input_unit_price: Decimal::ONE,
                cached_input_unit_price: Decimal::ZERO,
                cache_write_unit_price: Decimal::ZERO,
                output_unit_price: Decimal::from(2),
                advanced_billing: json!({}),
            },
        ],
        model_rules,
        groups: vec![ChannelGroupRecord {
            id: group_id,
            name: "default".into(),
            enabled: true,
        }],
        channels,
        proxies: vec![],
        templates: vec![],
    }
}

fn service_tier_advanced_billing() -> Value {
    json!({
        "long_context_tiers": [],
        "request_multipliers": [],
        "service_tiers": [
            { "id": "default", "enabled": true, "multiplier": "1", "description": "Standard speed" },
            { "id": "priority", "enabled": true, "multiplier": "2", "description": "Fast priority" },
            { "id": "ultrafast", "enabled": true, "multiplier": "6", "description": "Ultra-fast execution" },
            { "id": "flex", "enabled": false, "multiplier": "0.5", "description": "Disabled flex" }
        ],
        "client_capabilities": {
            "context_window": 400000
        }
    })
}

async fn response_json(response: Response) -> Value {
    let bytes = response.into_body().collect().await.unwrap().to_bytes();
    serde_json::from_slice(&bytes).unwrap()
}

#[tokio::test]
async fn service_tier_validation_enforces_enabled_tiers_aliases_and_header() {
    let (addr, hits) = start_mock_upstream(
        "application/json",
        br#"{"id":"cmpl_1","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}"#
            .to_vec(),
    )
    .await;
    let sink = RecordingSink::default();
    let runtime = Arc::new(RuntimeConfig::new(
        compile_control_plane(build_records(
            &format!("http://{addr}"),
            service_tier_advanced_billing(),
            true,
        ))
        .unwrap(),
    ));
    let app = http::router(
        ProxyService::with_log_sink(runtime, Default::default(), Arc::new(sink)).unwrap(),
    );

    // Disabled tier -> 400 unsupported_service_tier without touching upstream.
    let disabled = app
        .clone()
        .oneshot(
            Request::post("/v1/chat/completions")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(
                    r#"{"model":"gpt-5.4","service_tier":"flex","messages":[]}"#,
                ))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(disabled.status(), StatusCode::BAD_REQUEST);
    let err = response_json(disabled).await;
    assert_eq!(err["error"]["code"], "unsupported_service_tier");
    assert_eq!(err["error"]["param"], "service_tier");
    assert!(
        err["error"]["message"]
            .as_str()
            .unwrap()
            .contains("default, priority, ultrafast")
    );
    assert_eq!(*hits.lock().unwrap(), 0);

    // Legacy model without configured service_tiers rejects non-default tier.
    let legacy_rejected = app
        .clone()
        .oneshot(
            Request::post("/v1/chat/completions")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(
                    r#"{"model":"legacy-model","service_tier":"ultrafast","messages":[]}"#,
                ))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(legacy_rejected.status(), StatusCode::BAD_REQUEST);
    let legacy_err = response_json(legacy_rejected).await;
    assert_eq!(legacy_err["error"]["code"], "unsupported_service_tier");
    assert_eq!(*hits.lock().unwrap(), 0);

    // Enabled tiers: ultrafast, priority, fast (alias), default, auto, omitted, and OpenAI-Service-Tier header.
    for (body, header_tier) in [
        (
            r#"{"model":"gpt-5.4","service_tier":"ultrafast","messages":[]}"#,
            None,
        ),
        (
            r#"{"model":"gpt-5.4","service_tier":"priority","messages":[]}"#,
            None,
        ),
        (
            r#"{"model":"gpt-5.4","service_tier":"fast","messages":[]}"#,
            None,
        ),
        (
            r#"{"model":"gpt-5.4","service_tier":"default","messages":[]}"#,
            None,
        ),
        (
            r#"{"model":"gpt-5.4","service_tier":"auto","messages":[]}"#,
            None,
        ),
        (r#"{"model":"gpt-5.4","messages":[]}"#, None),
        (r#"{"model":"gpt-5.4","messages":[]}"#, Some("ultrafast")),
    ] {
        let mut builder = Request::post("/v1/chat/completions")
            .header("authorization", format!("Bearer {CLIENT_KEY}"))
            .header("content-type", "application/json");
        if let Some(tier) = header_tier {
            builder = builder.header("OpenAI-Service-Tier", tier);
        }
        let resp = app
            .clone()
            .oneshot(builder.body(Body::from(body)).unwrap())
            .await
            .unwrap();
        assert_eq!(
            resp.status(),
            StatusCode::OK,
            "failed for {body} / {header_tier:?}"
        );
    }
    assert_eq!(*hits.lock().unwrap(), 7);

    // Header with disabled tier -> 400.
    let header_rejected = app
        .oneshot(
            Request::post("/v1/chat/completions")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .header("OpenAI-Service-Tier", "flex")
                .body(Body::from(r#"{"model":"gpt-5.4","messages":[]}"#))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(header_rejected.status(), StatusCode::BAD_REQUEST);
    let header_err = response_json(header_rejected).await;
    assert_eq!(header_err["error"]["code"], "unsupported_service_tier");
    assert_eq!(header_err["error"]["param"], "service_tier");
}

#[tokio::test]
async fn actual_tier_billing_uses_observed_tier_or_falls_back_to_requested_without_double_multiplying()
 {
    // Case 1: Client requests `ultrafast` (6x), upstream downgrades and returns `service_tier: "default"` in SSE -> billed at 1x, requested = ultrafast, effective = default.
    let sse_downgraded = concat!(
        "event: response.completed\n",
        "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"service_tier\":\"default\",\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n"
    )
    .as_bytes()
    .to_vec();
    let (addr1, _) = start_mock_upstream("text/event-stream", sse_downgraded).await;
    let sink1 = RecordingSink::default();
    let runtime1 = Arc::new(RuntimeConfig::new(
        compile_control_plane(build_records(
            &format!("http://{addr1}"),
            service_tier_advanced_billing(),
            false,
        ))
        .unwrap(),
    ));
    let app1 = http::router(
        ProxyService::with_log_sink(runtime1, Default::default(), Arc::new(sink1.clone())).unwrap(),
    );
    let resp1 = app1
        .oneshot(
            Request::post("/v1/responses")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(
                    r#"{"model":"gpt-5.4","stream":true,"service_tier":"ultrafast","input":"hi"}"#,
                ))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(resp1.status(), StatusCode::OK);
    let _ = resp1.into_body().collect().await.unwrap();
    let events1 = sink1.events();
    assert_eq!(events1.len(), 1);
    assert_eq!(events1[0].outcome, RequestLogOutcome::Succeeded);
    // Base cost: 10 * 1 + 5 * 2 = 20, billed at 1x = 20.
    assert_eq!(
        events1[0].billing.as_ref().unwrap().cost_amount,
        Some(Decimal::from(20))
    );
    assert_eq!(
        events1[0].requested_service_tier.as_deref(),
        Some("ultrafast")
    );
    assert_eq!(events1[0].service_tier.as_deref(), Some("default"));

    // Case 2: Client requests `ultrafast` (6x), upstream omits `service_tier` -> billed at 6x (120).
    let json_omitted =
        br#"{"id":"cmpl_2","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}"#
            .to_vec();
    let (addr2, _) = start_mock_upstream("application/json", json_omitted).await;
    let sink2 = RecordingSink::default();
    let runtime2 = Arc::new(RuntimeConfig::new(
        compile_control_plane(build_records(
            &format!("http://{addr2}"),
            service_tier_advanced_billing(),
            false,
        ))
        .unwrap(),
    ));
    let app2 = http::router(
        ProxyService::with_log_sink(runtime2, Default::default(), Arc::new(sink2.clone())).unwrap(),
    );
    let resp2 = app2
        .clone()
        .oneshot(
            Request::post("/v1/chat/completions")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(
                    r#"{"model":"gpt-5.4","service_tier":"ultrafast","messages":[]}"#,
                ))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(resp2.status(), StatusCode::OK);
    let _ = resp2.into_body().collect().await.unwrap();
    let events2 = sink2.events();
    assert_eq!(events2.len(), 1);
    // Base cost 20 * 6x = 120.
    assert_eq!(
        events2[0].billing.as_ref().unwrap().cost_amount,
        Some(Decimal::from(120))
    );
    assert_eq!(
        events2[0].requested_service_tier.as_deref(),
        Some("ultrafast")
    );
    assert_eq!(events2[0].service_tier.as_deref(), Some("ultrafast"));

    // Case 3: Client requests `priority` (2x) via `service_tiers` -> billed at 2x (40),
    // and legacy `/service_tier` in `request_multipliers` is rejected during compilation.
    let resp3 = app2
        .oneshot(
            Request::post("/v1/chat/completions")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(
                    r#"{"model":"gpt-5.4","service_tier":"priority","messages":[]}"#,
                ))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(resp3.status(), StatusCode::OK);
    let _ = resp3.into_body().collect().await.unwrap();
    let events3 = sink2.events();
    assert_eq!(events3.len(), 2);
    assert_eq!(
        events3[1].billing.as_ref().unwrap().cost_amount,
        Some(Decimal::from(40))
    );
    assert_eq!(
        events3[1].requested_service_tier.as_deref(),
        Some("priority")
    );
    assert_eq!(events3[1].service_tier.as_deref(), Some("priority"));

    let legacy_compile_err = compile_control_plane(build_records(
        &format!("http://{addr2}"),
        json!({
            "long_context_tiers": [],
            "request_multipliers": [
                {
                    "json_pointer": "/service_tier",
                    "value": "priority",
                    "multiplier": "2"
                }
            ]
        }),
        false,
    ))
    .unwrap_err();
    assert!(
        legacy_compile_err.to_string().contains("service_tiers"),
        "expected compile error pointing to service_tiers, got: {legacy_compile_err}"
    );
}

#[tokio::test]
async fn v1_models_returns_standard_openai_or_codex_format_with_etag_and_304() {
    let runtime = Arc::new(RuntimeConfig::new(
        compile_control_plane(build_records(
            "http://127.0.0.1:9",
            service_tier_advanced_billing(),
            true,
        ))
        .unwrap(),
    ));
    let app = http::router(ProxyService::new(runtime, Default::default()).unwrap());

    // 1. Standard OpenAI client: NO `models` key.
    let standard = app
        .clone()
        .oneshot(
            Request::get("/v1/models")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(standard.status(), StatusCode::OK);
    let standard_json = response_json(standard).await;
    assert_eq!(standard_json["object"], "list");
    assert!(standard_json.get("models").is_none());
    assert_eq!(standard_json["data"].as_array().unwrap().len(), 2);

    // 2. Codex query param `?client_version=0.171.0`: includes `data` AND `models` + ETag.
    let codex_query = app
        .clone()
        .oneshot(
            Request::get("/v1/models?client_version=0.171.0")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(codex_query.status(), StatusCode::OK);
    let etag = codex_query
        .headers()
        .get("etag")
        .expect("Codex /v1/models must include ETag")
        .to_str()
        .unwrap()
        .to_owned();
    let codex_json = response_json(codex_query).await;
    assert_eq!(codex_json["object"], "list");
    assert_eq!(codex_json["data"].as_array().unwrap().len(), 2);
    let models = codex_json["models"].as_array().unwrap();
    assert_eq!(models.len(), 2);

    let gpt54 = models.iter().find(|m| m["slug"] == "gpt-5.4").unwrap();
    assert_eq!(gpt54["display_name"], "GPT-5.4");
    assert_eq!(gpt54["visibility"], "list");
    assert_eq!(gpt54["supported_in_api"], true);
    assert_eq!(gpt54["prefer_websockets"], true);
    assert_eq!(gpt54["context_window"], 400000);
    assert_eq!(gpt54["effective_context_window_percent"], 95);
    assert_eq!(gpt54["default_service_tier"], "default");
    assert!(
        !gpt54["supported_reasoning_levels"]
            .as_array()
            .unwrap()
            .is_empty()
    );
    let tier_ids: Vec<&str> = gpt54["service_tiers"]
        .as_array()
        .unwrap()
        .iter()
        .map(|t| t["id"].as_str().unwrap())
        .collect();
    // Only enabled tiers appear (flex is disabled).
    assert_eq!(tier_ids, vec!["default", "priority", "ultrafast"]);

    let legacy = models.iter().find(|m| m["slug"] == "legacy-model").unwrap();
    assert_eq!(legacy["prefer_websockets"], false);
    assert_eq!(legacy["context_window"], 128000);
    assert!(
        legacy["supported_reasoning_levels"]
            .as_array()
            .unwrap()
            .is_empty()
    );

    // 3. `originator: codex_cli_rs` header triggers Codex format and returns same deterministic ETag.
    let codex_originator = app
        .clone()
        .oneshot(
            Request::get("/v1/models")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("originator", "codex_cli_rs")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(codex_originator.status(), StatusCode::OK);
    assert_eq!(
        codex_originator
            .headers()
            .get("etag")
            .unwrap()
            .to_str()
            .unwrap(),
        etag
    );
    let originator_json = response_json(codex_originator).await;
    assert!(originator_json.get("models").is_some());

    // 4. `If-None-Match` with matching ETag returns `304 Not Modified` with ETag and empty body.
    let mut headers = HeaderMap::new();
    headers.insert(
        "authorization",
        HeaderValue::from_str(&format!("Bearer {CLIENT_KEY}")).unwrap(),
    );
    let not_modified = app
        .oneshot(
            Request::get("/v1/models?client_version=0.171.0")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("if-none-match", &etag)
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(not_modified.status(), StatusCode::NOT_MODIFIED);
    assert_eq!(
        not_modified
            .headers()
            .get("etag")
            .unwrap()
            .to_str()
            .unwrap(),
        etag
    );
    let empty_body = not_modified.into_body().collect().await.unwrap().to_bytes();
    assert!(empty_body.is_empty());
}

#[tokio::test]
async fn observed_auto_service_tier_preserves_outbound_tier_billing_in_sse_and_json() {
    // Upstream echoes `service_tier: "auto"` in SSE response.completed -> must NOT overwrite `priority` (2x).
    let sse_auto = concat!(
        "event: response.completed\n",
        "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_auto\",\"model\":\"sse-v2\",\"service_tier\":\"auto\",\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n"
    )
    .as_bytes()
    .to_vec();
    let (addr_sse, _) = start_mock_upstream("text/event-stream", sse_auto).await;
    let sink_sse = RecordingSink::default();
    let runtime_sse = Arc::new(RuntimeConfig::new(
        compile_control_plane(build_records(
            &format!("http://{addr_sse}"),
            service_tier_advanced_billing(),
            false,
        ))
        .unwrap(),
    ));
    let app_sse = http::router(
        ProxyService::with_log_sink(runtime_sse, Default::default(), Arc::new(sink_sse.clone()))
            .unwrap(),
    );
    let resp_sse = app_sse
        .oneshot(
            Request::post("/v1/responses")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(
                    r#"{"model":"gpt-5.4","stream":true,"service_tier":"priority","input":"hi"}"#,
                ))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(resp_sse.status(), StatusCode::OK);
    let _ = resp_sse.into_body().collect().await.unwrap();
    let events_sse = sink_sse.events();
    assert_eq!(events_sse.len(), 1);
    // Base cost: 10 * 1 + 5 * 2 = 20; priority = 2x -> 40.
    assert_eq!(
        events_sse[0].billing.as_ref().unwrap().cost_amount,
        Some(Decimal::from(40))
    );
    assert_eq!(
        events_sse[0].requested_service_tier.as_deref(),
        Some("priority")
    );
    assert_eq!(events_sse[0].response_model.as_deref(), Some("sse-v2"));
    assert_eq!(events_sse[0].service_tier.as_deref(), Some("priority"));

    // Upstream echoes `service_tier: "auto"` in JSON -> must NOT overwrite `ultrafast` (6x).
    let json_auto = br#"{"id":"cmpl_auto","model":"chat-v2","service_tier":"auto","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}"#.to_vec();
    let (addr_json, _) = start_mock_upstream("application/json", json_auto).await;
    let sink_json = RecordingSink::default();
    let runtime_json = Arc::new(RuntimeConfig::new(
        compile_control_plane(build_records(
            &format!("http://{addr_json}"),
            service_tier_advanced_billing(),
            false,
        ))
        .unwrap(),
    ));
    let app_json = http::router(
        ProxyService::with_log_sink(
            runtime_json,
            Default::default(),
            Arc::new(sink_json.clone()),
        )
        .unwrap(),
    );
    let resp_json = app_json
        .oneshot(
            Request::post("/v1/chat/completions")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(
                    r#"{"model":"gpt-5.4","service_tier":"ultrafast","messages":[]}"#,
                ))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(resp_json.status(), StatusCode::OK);
    let _ = resp_json.into_body().collect().await.unwrap();
    let events_json = sink_json.events();
    assert_eq!(events_json.len(), 1);
    // Base cost 20 * 6x = 120.
    assert_eq!(
        events_json[0].billing.as_ref().unwrap().cost_amount,
        Some(Decimal::from(120))
    );
    assert_eq!(
        events_json[0].requested_service_tier.as_deref(),
        Some("ultrafast")
    );
    assert_eq!(events_json[0].response_model.as_deref(), Some("chat-v2"));
    assert_eq!(events_json[0].service_tier.as_deref(), Some("ultrafast"));
}

#[tokio::test]
async fn channel_request_json_transforms_affect_billing_and_recompute_on_retry() {
    let json_auto =
        br#"{"id":"resp_ok","model":"fallback-v2","service_tier":"auto","usage":{"input_tokens":10,"output_tokens":5}}"#
            .to_vec();
    let (ok_addr, _) = start_mock_upstream("application/json", json_auto).await;

    // 503 failing upstream to trigger retry from candidate 1 to candidate 2.
    let fail_app = Router::new().route(
        "/v1/responses",
        post(|| async {
            Response::builder()
                .status(StatusCode::SERVICE_UNAVAILABLE)
                .header("content-type", "application/json")
                .body(Body::from(r#"{"error":{"message":"busy"}}"#))
                .unwrap()
        }),
    );
    let fail_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let fail_addr = fail_listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(fail_listener, fail_app).await;
    });

    let mut advanced_billing = service_tier_advanced_billing();
    advanced_billing["request_multipliers"] = json!([
        {
            "json_pointer": "/reasoning/effort",
            "value": "high",
            "multiplier": "1.5"
        }
    ]);

    // Case 1: Single channel injects `service_tier = "ultrafast"` (6x) and `reasoning.effort = "high"` (1.5x).
    // Client sends default tier with no reasoning effort -> billed at 6 * 1.5 = 9x (20 * 9 = 180).
    let mut records = build_records(
        &format!("http://{ok_addr}"),
        advanced_billing.clone(),
        false,
    );
    for ch in &mut records.channels {
        if ch.api_operation == ApiOperation::Responses {
            ch.override_document = json!({
                "version": 1,
                "api_format": "open_ai_responses",
                "request_json": [
                    {"op": "add", "path": "/service_tier", "value": "ultrafast"},
                    {"op": "add", "path": "/reasoning", "value": {"effort": "high"}}
                ]
            });
        }
    }
    let sink = RecordingSink::default();
    let runtime = Arc::new(RuntimeConfig::new(compile_control_plane(records).unwrap()));
    let app = http::router(
        ProxyService::with_log_sink(runtime, Default::default(), Arc::new(sink.clone())).unwrap(),
    );
    let resp = app
        .oneshot(
            Request::post("/v1/responses")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(r#"{"model":"gpt-5.4","input":"hi"}"#))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let _ = resp.into_body().collect().await.unwrap();
    let events = sink.events();
    assert_eq!(events.len(), 1);
    assert_eq!(
        events[0].requested_service_tier.as_deref(),
        Some("ultrafast")
    );
    assert_eq!(events[0].service_tier.as_deref(), Some("ultrafast"));
    assert_eq!(events[0].reasoning_effort.as_deref(), Some("high"));
    // Base cost 20 * 6 (ultrafast) * 1.5 (reasoning.effort=high) = 180.
    assert_eq!(
        events[0].billing.as_ref().unwrap().cost_amount,
        Some(Decimal::from(180))
    );

    // Case 2: Retry from candidate 1 (injects ultrafast + reasoning.effort=high, returns 503)
    // to candidate 2 (no transforms, returns 200) -> candidate 1's transformed facts must NOT leak.
    let mut retry_records = build_records(&format!("http://{fail_addr}"), advanced_billing, false);
    let mut fallback_channel = retry_records
        .channels
        .iter()
        .find(|ch| ch.api_operation == ApiOperation::Responses)
        .unwrap()
        .clone();
    for ch in &mut retry_records.channels {
        if ch.api_operation == ApiOperation::Responses {
            ch.override_document = json!({
                "version": 1,
                "api_format": "open_ai_responses",
                "request_json": [
                    {"op": "add", "path": "/service_tier", "value": "ultrafast"},
                    {"op": "add", "path": "/reasoning", "value": {"effort": "high"}}
                ]
            });
        }
    }
    fallback_channel.id = Uuid::new_v4();
    fallback_channel.logical_channel_id = Uuid::new_v4();
    fallback_channel.access_id = Uuid::new_v4();
    fallback_channel.name = "responses-fallback".into();
    fallback_channel.base_url = format!("http://{ok_addr}");
    fallback_channel.override_document = json!({});
    let fallback_id = fallback_channel.id;
    retry_records.channels.push(fallback_channel);
    for rule in &mut retry_records.model_rules {
        if rule.api_operation == ApiOperation::Responses && rule.client_model == "gpt-5.4" {
            rule.routing_tiers.push(ModelRuleRoutingTier {
                priority: 1,
                selection_strategy: "weighted_random".into(),
                candidates: vec![ModelRuleRouteCandidate {
                    channel_id: fallback_id,
                    upstream_model: "gpt-5.4".into(),
                    weight: 1,
                }],
            });
        }
    }
    let retry_settings = SystemRuntimeSettings::new_with_all_and_websocket(
        UpstreamTimeoutDefaults::default(),
        RequestRetrySettings::new(true, 1, Arc::from([503_u16])),
        PassiveHealthSettings::default(),
        AutomaticDisableSettings::default(),
        ScheduledTestingSettings::default(),
        SessionAffinitySettings::default(),
        ResponsesWebSocketSettings::default(),
    );
    let retry_sink = RecordingSink::default();
    let retry_runtime = Arc::new(RuntimeConfig::new(
        compile_control_plane_with_system_settings(retry_records, retry_settings).unwrap(),
    ));
    let retry_app = http::router(
        ProxyService::with_log_sink(
            retry_runtime,
            Default::default(),
            Arc::new(retry_sink.clone()),
        )
        .unwrap(),
    );
    let retry_resp = retry_app
        .oneshot(
            Request::post("/v1/responses")
                .header("authorization", format!("Bearer {CLIENT_KEY}"))
                .header("content-type", "application/json")
                .body(Body::from(r#"{"model":"gpt-5.4","input":"hi"}"#))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(retry_resp.status(), StatusCode::OK);
    let _ = retry_resp.into_body().collect().await.unwrap();
    let retry_events = retry_sink.events();
    assert_eq!(retry_events.len(), 1);
    assert_eq!(retry_events[0].channel_id, Some(fallback_id));
    assert_eq!(
        retry_events[0].requested_service_tier.as_deref(),
        Some("default")
    );
    assert_eq!(
        retry_events[0].response_model.as_deref(),
        Some("fallback-v2")
    );
    assert_eq!(retry_events[0].service_tier.as_deref(), Some("default"));
    assert_eq!(retry_events[0].reasoning_effort, None);
    // Base cost 20 * 1x = 20 (no leak from candidate 1's 9x transforms).
    assert_eq!(
        retry_events[0].billing.as_ref().unwrap().cost_amount,
        Some(Decimal::from(20))
    );
}
