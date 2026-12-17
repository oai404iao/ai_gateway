use std::{
    net::SocketAddr,
    sync::{
        Arc, Mutex,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

use ai_gateway::{
    admission::AdmissionRuntime,
    application::{ProxyService, RecordingRequestLogSink, SystemMetricsService},
    domain::{
        ApiFormat, ApiOperation, PassiveHealthSettings, RequestProtocol,
        ResponsesWebSocketSettings, SessionAffinityKeySource, SessionAffinityRule,
        SessionAffinitySettings, SystemRuntimeSettings, UpstreamTimeoutDefaults,
    },
    http,
    persistence::{
        ApiKeyRecord, ChannelGroupRecord, ChannelRecord, ControlPlaneRecords, ModelRuleRecord,
        ModelRuleRouteCandidate, ModelRuleRoutingTier, ProxyRecord,
    },
    routing::{PassiveHealthPolicy, RoutingRuntime},
    runtime_config::{RuntimeConfig, compile_control_plane_with_system_settings},
    upstream::UpstreamClientRegistry,
};
use axum::http::{
    HeaderMap, HeaderName, HeaderValue, Method,
    header::{AUTHORIZATION, PROXY_AUTHORIZATION},
    uri::Authority,
};
use futures_util::{SinkExt, StreamExt};
use rust_decimal::Decimal;
use serde_json::{Value, json};
use sqlx::postgres::PgPoolOptions;
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::{TcpListener, TcpStream},
    task::JoinHandle,
    time::timeout,
};
use tokio_tungstenite::{
    accept_hdr_async_with_config, connect_async,
    tungstenite::{
        Error as WebSocketError, Message,
        client::IntoClientRequest,
        extensions::compression::deflate::DeflateConfig,
        handshake::server::{Request, Response},
        protocol::WebSocketConfig,
    },
};
use uuid::Uuid;

#[path = "support/proxy_trace.rs"]
mod proxy_trace;

const CLIENT_KEY: &str = "gateway-client-key";
const UPSTREAM_KEY: &str = "upstream-key";
const CLIENT_MODEL: &str = "client-model";
const UPSTREAM_MODEL: &str = "upstream-model";
const OPENAI_BETA: &str = "responses_websockets=2026-02-06";

struct TestServer {
    address: SocketAddr,
    task: JoinHandle<()>,
}

impl Drop for TestServer {
    fn drop(&mut self) {
        self.task.abort();
    }
}

async fn start_gateway(app: axum::Router) -> TestServer {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let task = tokio::spawn(async move {
        axum::serve(listener, app).await.unwrap();
    });
    TestServer { address, task }
}

#[derive(Clone, Debug)]
struct CapturedHandshake {
    uri: String,
    headers: HeaderMap,
}

#[derive(Clone, Debug)]
struct CapturedRequest {
    connection: usize,
    body: Value,
}

struct MockResponsesWebSocket {
    address: SocketAddr,
    handshakes: Arc<Mutex<Vec<CapturedHandshake>>>,
    requests: Arc<Mutex<Vec<CapturedRequest>>>,
    task: JoinHandle<()>,
}

impl Drop for MockResponsesWebSocket {
    fn drop(&mut self) {
        self.task.abort();
    }
}

impl MockResponsesWebSocket {
    fn base_url(&self) -> String {
        format!("http://{}", self.address)
    }

    fn handshakes(&self) -> Vec<CapturedHandshake> {
        self.handshakes.lock().unwrap().clone()
    }

    fn requests(&self) -> Vec<CapturedRequest> {
        self.requests.lock().unwrap().clone()
    }
}

// tokio-tungstenite fixes the handshake callback's error type to a full HTTP response.
async fn start_mock_upstream() -> MockResponsesWebSocket {
    start_mock_upstream_with_first_error(None).await
}

async fn start_mock_upstream_with_first_error(
    first_error: Option<Value>,
) -> MockResponsesWebSocket {
    start_mock_upstream_with_script(first_error, false).await
}

#[allow(clippy::result_large_err)]
async fn start_mock_upstream_with_script(
    first_error: Option<Value>,
    shared_tool_cycle: bool,
) -> MockResponsesWebSocket {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let handshakes = Arc::new(Mutex::new(Vec::new()));
    let requests = Arc::new(Mutex::new(Vec::new()));
    let first_error = Arc::new(Mutex::new(first_error));
    let next_connection = Arc::new(AtomicUsize::new(0));
    let next_response = Arc::new(AtomicUsize::new(1));
    let task = {
        let handshakes = Arc::clone(&handshakes);
        let requests = Arc::clone(&requests);
        let first_error = Arc::clone(&first_error);
        let next_connection = Arc::clone(&next_connection);
        let next_response = Arc::clone(&next_response);
        tokio::spawn(async move {
            loop {
                let (stream, _) = listener.accept().await.unwrap();
                let connection = next_connection.fetch_add(1, Ordering::SeqCst);
                let handshakes = Arc::clone(&handshakes);
                let requests = Arc::clone(&requests);
                let first_error = Arc::clone(&first_error);
                let next_response = Arc::clone(&next_response);
                tokio::spawn(async move {
                    let callback = move |request: &Request, mut response: Response| {
                        if request
                            .headers()
                            .get("x-session-id")
                            .is_some_and(|session| session == "size_advertised")
                        {
                            response.headers_mut().insert(
                                "x-codex-websocket-max-message-bytes",
                                HeaderValue::from_static("64"),
                            );
                        }
                        handshakes.lock().unwrap().push(CapturedHandshake {
                            uri: request.uri().to_string(),
                            headers: request.headers().clone(),
                        });
                        Ok(response)
                    };
                    let mut config = WebSocketConfig::default();
                    config.extensions.permessage_deflate = Some(DeflateConfig::default());
                    let mut websocket =
                        accept_hdr_async_with_config(stream, callback, Some(config))
                            .await
                            .unwrap();
                    let mut last_response_id = None::<String>;
                    while let Some(message) = websocket.next().await {
                        let Ok(Message::Text(text)) = message else {
                            break;
                        };
                        let body: Value = serde_json::from_str(&text).unwrap();
                        requests.lock().unwrap().push(CapturedRequest {
                            connection,
                            body: body.clone(),
                        });
                        let scripted_error = first_error.lock().unwrap().take();
                        if let Some(scripted_error) = scripted_error {
                            websocket
                                .send(Message::Text(scripted_error.to_string().into()))
                                .await
                                .unwrap();
                            continue;
                        }
                        let previous = body.get("previous_response_id").and_then(Value::as_str);
                        if previous.is_some() && previous != last_response_id.as_deref() {
                            websocket
                                .send(Message::Text(
                                    json!({
                                        "type": "error",
                                        "status": 404,
                                        "error": {
                                            "type": "invalid_request_error",
                                            "code": "previous_response_not_found",
                                            "message": "Previous response was not found. Retrying the full request."
                                        }
                                    })
                                    .to_string()
                                    .into(),
                                ))
                                .await
                                .unwrap();
                            continue;
                        }
                        if shared_tool_cycle && body["generate"] == false {
                            let id = format!("prewarm-{connection}");
                            let event = json!({
                                "type": "response.completed",
                                "response": {"id": id, "status": "completed", "output": []}
                            });
                            websocket
                                .send(Message::text(event.to_string()))
                                .await
                                .unwrap();
                            last_response_id = Some(id);
                            continue;
                        }
                        let response_number = next_response.fetch_add(1, Ordering::SeqCst);
                        let response_id = format!("resp-{response_number}");
                        if let Some(id) = body["client_metadata"]["delayed_ack"].as_str() {
                            websocket
                                .send(Message::text(
                                    json!({"type":"response.interrupt.accepted", "response_id":id})
                                        .to_string(),
                                ))
                                .await
                                .unwrap();
                        }
                        if body["client_metadata"]["close_size"] == true {
                            websocket
                                .close(Some(tungstenite::protocol::CloseFrame {
                                    code: tungstenite::protocol::frame::coding::CloseCode::Size,
                                    reason: "private upstream reason".into(),
                                }))
                                .await
                                .unwrap();
                            break;
                        }
                        if shared_tool_cycle {
                            for event in shared_tool_events(&response_id, response_number == 1) {
                                websocket
                                    .send(Message::Text(event.to_string().into()))
                                    .await
                                    .unwrap();
                            }
                            last_response_id = Some(response_id);
                            continue;
                        }
                        websocket
                            .send(Message::Text(
                                json!({
                                    "type": "response.created",
                                    "response": {"id": response_id, "model": format!("snapshot-{response_number}")}
                                })
                                .to_string()
                                .into(),
                            ))
                            .await
                            .unwrap();
                        let mut ack_after = None;
                        let interrupt_order = body["client_metadata"]["interrupt"].as_str();
                        if let Some(order) = interrupt_order {
                            let Some(Ok(Message::Text(text))) = websocket.next().await else {
                                break;
                            };
                            let control: Value = serde_json::from_str(&text).unwrap();
                            assert_eq!(
                                control,
                                json!({"type":"response.interrupt", "mode":"discard_partial_items", "response_id": response_id})
                            );
                            let ack = Message::text(json!({"type": "response.interrupt.accepted", "response_id": response_id}).to_string());
                            match order {
                                "ack_first" => websocket.send(ack).await.unwrap(),
                                "no_ack" => {},
                                "ack_idle" => {},
                                "foreign_terminal" => websocket.send(ack).await.unwrap(),
                                "ack_last" => ack_after = Some(ack),
                                "late_failed_ack" => ack_after = Some(Message::text(json!({"type":"response.interrupt.failed", "response_id":response_id}).to_string())),
                                "failed_ack" | "early_failed_ack" => {
                                    websocket.send(Message::text(json!({"type":"response.interrupt.failed", "response_id":response_id}).to_string())).await.unwrap();
                                }
                                "wrong_ack" => {
                                    websocket.send(Message::text(json!({"type":"response.interrupt.accepted", "response_id":"wrong"}).to_string())).await.unwrap();
                                    continue;
                                }
                                _ => unreachable!(),
                            }
                        }
                        let mut terminal = json!({
                            "type":"response.completed",
                            "response": {
                                "id": response_id,
                                "usage": {
                                    "input_tokens": 5,
                                    "input_tokens_details": {"cached_tokens": 1},
                                    "output_tokens": 2,
                                    "output_tokens_details": {"reasoning_tokens": 1},
                                    "total_tokens": 7
                                }
                            }
                        });
                        if matches!(
                            interrupt_order,
                            Some("ack_last" | "late_failed_ack" | "early_failed_ack")
                        ) {
                            terminal["type"] = json!("response.incomplete");
                            terminal["response"]["status"] = json!("incomplete");
                            terminal["response"]["incomplete_details"] =
                                json!({"reason":"interrupted"});
                        }
                        if interrupt_order == Some("foreign_terminal") {
                            terminal["response"]["id"] = json!("foreign");
                        }
                        websocket
                            .send(Message::text(terminal.to_string()))
                            .await
                            .unwrap();
                        if let Some(ack) = ack_after {
                            if interrupt_order == Some("ack_last") {
                                for _ in 0..4 {
                                    tokio::time::sleep(Duration::from_millis(75)).await;
                                    websocket.send(Message::text(json!({"type":"responsesapi.websocket_timing", "response_id":response_id}).to_string())).await.unwrap();
                                }
                            }
                            tokio::time::sleep(Duration::from_millis(50)).await;
                            websocket
                                .send(Message::text(
                                    json!({"type":"response.metadata", "response_id":response_id, "metadata":{"type":"safety_buffering"}})
                                        .to_string(),
                                ))
                                .await
                                .unwrap();
                            websocket.send(ack).await.unwrap();
                        }
                        last_response_id = (body["client_metadata"]["forget_state"] != true)
                            .then_some(response_id);
                        if body["client_metadata"]["force_residual"] == true {
                            websocket
                                .send(Message::Text(
                                    json!({
                                        "type": "response.output_text.delta",
                                        "delta": "unexpected residual event"
                                    })
                                    .to_string()
                                    .into(),
                                ))
                                .await
                                .unwrap();
                        }
                    }
                });
            }
        })
    };
    MockResponsesWebSocket {
        address,
        handshakes,
        requests,
        task,
    }
}

fn shared_tool_events(response_id: &str, tool_call: bool) -> Vec<Value> {
    let contract: Value =
        serde_json::from_str(include_str!("../mock/scenarios/responses.json")).unwrap();
    let templates: Value =
        serde_json::from_str(include_str!("../mock/scenarios/response-events.json")).unwrap();
    assert_eq!(contract["version"], 1);
    assert_eq!(templates["version"], 1);
    let scenario = &contract["scenarios"]["responses-tool-cycle"];
    let item = if tool_call {
        json!({
            "id": "fc_system_e2e", "type": "function_call", "status": "completed",
            "call_id": scenario["call_id"], "name": "exec_command",
            "arguments": json!({"cmd": format!("cat {}", scenario["marker_file"].as_str().unwrap())}).to_string()
        })
    } else {
        json!({
            "id": "msg_system_e2e", "type": "message", "role": "assistant", "status": "completed",
            "content": [{"type": "output_text", "text": scenario["final_text"], "annotations": []}]
        })
    };
    let response = json!({
        "id": response_id, "object": "response", "model": UPSTREAM_MODEL,
        "status": "completed", "output": [item.clone()], "usage": contract["usage"]
    });
    let mut partial_response = response.clone();
    partial_response["status"] = json!("in_progress");
    partial_response["output"] = json!([]);
    partial_response["usage"] = Value::Null;
    let mut partial_item = item.clone();
    partial_item["status"] = json!("in_progress");
    if tool_call {
        partial_item["arguments"] = json!("");
    } else {
        partial_item["content"] = json!([]);
    }
    let part = item["content"][0].clone();
    let variables = json!({
        "$response": response, "$partial_response": partial_response,
        "$item": item, "$partial_item": partial_item, "$item_id": item["id"],
        "$arguments": item["arguments"], "$text": part["text"], "$part": part,
        "$partial_part": {"type": "output_text", "text": "", "annotations": []}
    });
    fn render(value: &Value, variables: &Value) -> Value {
        match value {
            Value::String(key) if key.starts_with('$') => variables
                .get(key)
                .expect("unknown shared event placeholder")
                .clone(),
            Value::Array(values) => Value::Array(
                values
                    .iter()
                    .map(|value| render(value, variables))
                    .collect(),
            ),
            Value::Object(values) => Value::Object(
                values
                    .iter()
                    .map(|(key, value)| (key.clone(), render(value, variables)))
                    .collect(),
            ),
            value => value.clone(),
        }
    }
    [
        "prefix",
        if tool_call {
            "function_call"
        } else {
            "message"
        },
        "suffix",
    ]
    .into_iter()
    .flat_map(|key| templates[key].as_array().unwrap())
    .enumerate()
    .map(|(index, event)| {
        let mut event = render(event, &variables);
        event["sequence_number"] = json!(index);
        event
    })
    .collect()
}

async fn start_rejecting_upstream(status: axum::http::StatusCode) -> MockResponsesWebSocket {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let app = axum::Router::new().route(
        "/v1/responses",
        axum::routing::get(move || async move { status }),
    );
    let task = tokio::spawn(async move {
        axum::serve(listener, app).await.unwrap();
    });
    MockResponsesWebSocket {
        address,
        handshakes: Arc::new(Mutex::new(Vec::new())),
        requests: Arc::new(Mutex::new(Vec::new())),
        task,
    }
}

struct HttpConnectProxy {
    address: SocketAddr,
    request: Arc<Mutex<Option<CapturedConnectRequest>>>,
    task: JoinHandle<()>,
}

struct CapturedConnectRequest {
    method: Method,
    authority: Authority,
    headers: HeaderMap,
}

impl Drop for HttpConnectProxy {
    fn drop(&mut self) {
        self.task.abort();
    }
}

async fn start_http_connect_proxy() -> HttpConnectProxy {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let request = Arc::new(Mutex::new(None));
    let captured = Arc::clone(&request);
    let task = tokio::spawn(async move {
        let (mut client, _) = listener.accept().await.unwrap();
        let mut bytes = Vec::new();
        loop {
            let mut chunk = [0_u8; 1024];
            let read = client.read(&mut chunk).await.unwrap();
            assert!(read > 0);
            bytes.extend_from_slice(&chunk[..read]);
            if bytes.windows(4).any(|window| window == b"\r\n\r\n") {
                break;
            }
        }
        let wire = std::str::from_utf8(&bytes).unwrap();
        let (head, _) = wire.split_once("\r\n\r\n").unwrap();
        let mut lines = head.split("\r\n");
        let mut request_line = lines.next().unwrap().split_ascii_whitespace();
        let method = request_line.next().unwrap().parse().unwrap();
        let authority: Authority = request_line.next().unwrap().parse().unwrap();
        assert_eq!(request_line.next(), Some("HTTP/1.1"));
        assert_eq!(request_line.next(), None);
        let mut headers = HeaderMap::new();
        for line in lines {
            let (name, value) = line.split_once(':').unwrap();
            headers.append(
                name.parse::<HeaderName>().unwrap(),
                HeaderValue::from_str(value.trim()).unwrap(),
            );
        }
        let mut upstream = TcpStream::connect(authority.as_str()).await.unwrap();
        *captured.lock().unwrap() = Some(CapturedConnectRequest {
            method,
            authority,
            headers,
        });
        client
            .write_all(b"HTTP/1.1 200 Connection Established\r\n\r\n")
            .await
            .unwrap();
        tokio::io::copy_bidirectional(&mut client, &mut upstream)
            .await
            .unwrap();
    });
    HttpConnectProxy {
        address,
        request,
        task,
    }
}

struct Socks5Proxy {
    address: SocketAddr,
    credentials: Arc<Mutex<Option<(String, String)>>>,
    target: Arc<Mutex<Option<(String, u16)>>>,
    task: JoinHandle<()>,
}

impl Drop for Socks5Proxy {
    fn drop(&mut self) {
        self.task.abort();
    }
}

async fn start_socks5_proxy() -> Socks5Proxy {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let credentials = Arc::new(Mutex::new(None));
    let target = Arc::new(Mutex::new(None));
    let captured_credentials = Arc::clone(&credentials);
    let captured_target = Arc::clone(&target);
    let task = tokio::spawn(async move {
        let (mut client, _) = listener.accept().await.unwrap();
        let mut greeting = [0_u8; 2];
        client.read_exact(&mut greeting).await.unwrap();
        let mut methods = vec![0_u8; usize::from(greeting[1])];
        client.read_exact(&mut methods).await.unwrap();
        assert_eq!(greeting[0], 5);
        assert!(methods.contains(&2));
        client.write_all(&[5, 2]).await.unwrap();

        let mut auth = [0_u8; 2];
        client.read_exact(&mut auth).await.unwrap();
        let mut username = vec![0_u8; usize::from(auth[1])];
        client.read_exact(&mut username).await.unwrap();
        let mut password_length = [0_u8; 1];
        client.read_exact(&mut password_length).await.unwrap();
        let mut password = vec![0_u8; usize::from(password_length[0])];
        client.read_exact(&mut password).await.unwrap();
        *captured_credentials.lock().unwrap() = Some((
            String::from_utf8(username).unwrap(),
            String::from_utf8(password).unwrap(),
        ));
        client.write_all(&[1, 0]).await.unwrap();

        let mut request = [0_u8; 4];
        client.read_exact(&mut request).await.unwrap();
        assert_eq!(&request[..3], &[5, 1, 0]);
        let host = match request[3] {
            1 => {
                let mut address = [0_u8; 4];
                client.read_exact(&mut address).await.unwrap();
                std::net::Ipv4Addr::from(address).to_string()
            }
            3 => {
                let mut length = [0_u8; 1];
                client.read_exact(&mut length).await.unwrap();
                let mut host = vec![0_u8; usize::from(length[0])];
                client.read_exact(&mut host).await.unwrap();
                String::from_utf8(host).unwrap()
            }
            4 => {
                let mut address = [0_u8; 16];
                client.read_exact(&mut address).await.unwrap();
                std::net::Ipv6Addr::from(address).to_string()
            }
            address_type => panic!("unexpected SOCKS5 address type {address_type}"),
        };
        let mut port = [0_u8; 2];
        client.read_exact(&mut port).await.unwrap();
        let port = u16::from_be_bytes(port);
        *captured_target.lock().unwrap() = Some((host.clone(), port));
        let mut upstream = TcpStream::connect((host.as_str(), port)).await.unwrap();
        client
            .write_all(&[5, 0, 0, 1, 0, 0, 0, 0, 0, 0])
            .await
            .unwrap();
        tokio::io::copy_bidirectional(&mut client, &mut upstream)
            .await
            .unwrap();
    });
    Socks5Proxy {
        address,
        credentials,
        target,
        task,
    }
}

struct GatewayHarness {
    server: TestServer,
    proxy: ProxyService,
    logs: RecordingRequestLogSink,
    runtime: Arc<RuntimeConfig>,
    routing: RoutingRuntime,
    upgrade_attempts: Arc<AtomicUsize>,
}

#[derive(Clone, Copy)]
struct WebSocketControls {
    credential_revision: u128,
    credential_binding_revision: u128,
    proxy_permission: bool,
    channel_supported: bool,
    group_enabled: bool,
    channel_enabled: bool,
    auto_disabled: bool,
    other_websocket_route: bool,
    other_route_authorized: bool,
    session_affinity: bool,
    max_idle_connections: usize,
    idle_timeout: Duration,
    admitted_log_requests: usize,
    message_bytes: usize,
}

impl Default for WebSocketControls {
    fn default() -> Self {
        Self {
            credential_revision: 1,
            credential_binding_revision: 1,
            proxy_permission: true,
            channel_supported: true,
            group_enabled: true,
            channel_enabled: true,
            auto_disabled: false,
            other_websocket_route: false,
            other_route_authorized: true,
            session_affinity: false,
            max_idle_connections: 128,
            idle_timeout: Duration::from_secs(5 * 60),
            admitted_log_requests: usize::MAX,
            message_bytes: 16_777_216,
        }
    }
}

async fn gateway_harness(upstream: &MockResponsesWebSocket) -> GatewayHarness {
    gateway_harness_with_proxy(upstream, None).await
}

async fn gateway_harness_with_proxy(
    upstream: &MockResponsesWebSocket,
    outbound_proxy: Option<ProxyRecord>,
) -> GatewayHarness {
    gateway_harness_with_controls(upstream, outbound_proxy, WebSocketControls::default()).await
}

async fn gateway_harness_with_controls(
    upstream: &MockResponsesWebSocket,
    outbound_proxy: Option<ProxyRecord>,
    controls: WebSocketControls,
) -> GatewayHarness {
    gateway_harness_with_records(upstream, outbound_proxy, controls, |_| {}).await
}

async fn gateway_harness_with_records(
    upstream: &MockResponsesWebSocket,
    outbound_proxy: Option<ProxyRecord>,
    controls: WebSocketControls,
    configure_records: impl FnOnce(&mut ControlPlaneRecords),
) -> GatewayHarness {
    let api_key_id = Uuid::from_u128(101);
    let group_id = Uuid::from_u128(102);
    let channel_id = Uuid::from_u128(103);
    let proxy_id = outbound_proxy.as_ref().map(|proxy| proxy.id);
    let operation = if controls.channel_supported {
        ApiOperation::ResponsesWebSocket
    } else {
        ApiOperation::Responses
    };
    let mut records = ControlPlaneRecords {
        api_keys: vec![ApiKeyRecord {
            id: api_key_id,
            user_id: Uuid::new_v4(),
            user_status: "active".into(),
            secret_value: CLIENT_KEY.into(),
            status: "active".into(),
            expires_at: None,
            permissions: if controls.proxy_permission {
                vec!["proxy".into(), "models.read".into()]
            } else {
                vec!["models.read".into()]
            },
            allowed_group_ids: vec![group_id],
            allowed_channel_ids: vec![],
            requests_per_minute: None,
            max_concurrent_requests: None,
            quota_limit_amount: None,
            quota_used_amount: Decimal::ZERO,
        }],
        groups: vec![ChannelGroupRecord {
            id: group_id,
            name: "responses".into(),
            enabled: controls.group_enabled,
        }],
        channels: vec![ChannelRecord {
            credential: Some(ai_gateway::persistence::CredentialIdentity {
                id: Uuid::from_u128(104),
                revision: Uuid::from_u128(controls.credential_revision),
            }),
            credential_binding_revision: Uuid::from_u128(controls.credential_binding_revision),
            id: channel_id,
            channel_group_id: group_id,
            logical_channel_id: Uuid::from_u128(105),
            access_id: Uuid::from_u128(106),
            api_operation: operation,
            connector_kind: ai_gateway::domain::ConnectorKind::OpenAiCompatible,
            request_compression: ai_gateway::domain::RequestCompression::Default,
            access_revision: Uuid::from_u128(107),
            capability_revision: Uuid::from_u128(108),
            name: "responses".into(),
            base_url: upstream.base_url(),
            enabled: controls.channel_enabled,
            auto_disabled: controls.auto_disabled,
            auto_disable_allowed: false,
            billing_multiplier: Decimal::ONE,
            proxy_id,
            config_template_id: None,
            override_document: json!({
                "version": 1,
                "api_format": "open_ai_responses",
                "request_headers": {
                    // These names are also present on the downstream handshake.
                    // Re-adding them here verifies post-allowlist cleanup.
                    "set": {
                        "cf-connecting-ip": "192.0.2.2",
                        "forwarded": "for=192.0.2.2;proto=https",
                        "x-forwarded-for": "192.0.2.2",
                        "x-gateway-transform": "enabled"
                    }
                },
                "request_json": [{
                    "op": "add",
                    "path": "/metadata",
                    "value": {"gateway": true}
                }],
                "sse": [{
                    "event": "response.completed",
                    "json": [{
                        "op": "add",
                        "path": "/gateway_patched",
                        "value": true
                    }]
                }]
            }),
            connect_timeout_ms: None,
            response_header_timeout_ms: None,
            stream_idle_timeout_ms: None,
            upstream_auth_kind: "bearer".into(),
            upstream_auth_header_name: None,
            upstream_api_key: Some(UPSTREAM_KEY.into()),
            available_models: vec![UPSTREAM_MODEL.into()],
            test_model: None,
            test_pricing_model_id: None,
        }],
        models: vec![],
        model_rules: vec![ModelRuleRecord {
            id: Uuid::new_v4(),
            client_model: CLIENT_MODEL.into(),
            api_format: "open_ai_responses".into(),
            api_operation: operation,
            model_id: Uuid::new_v4(),
            model_enabled: true,
            model_currency: "USD".into(),
            price_unit_tokens: 1_000_000,
            price_effective_at: chrono::Utc::now(),
            input_unit_price: Decimal::ONE,
            cached_input_unit_price: Decimal::new(5, 1),
            cache_write_unit_price: Decimal::new(25, 2),
            output_unit_price: Decimal::from(2_i64),
            advanced_billing: json!({
                "long_context_tiers": [],
                "request_multipliers": [],
                "service_tiers": [{
                    "id": "priority",
                    "enabled": true,
                    "multiplier": "1"
                }],
            }),
            routing_tiers: vec![ModelRuleRoutingTier {
                priority: 0,
                selection_strategy: "weighted_random".into(),
                candidates: vec![ModelRuleRouteCandidate {
                    channel_id,
                    upstream_model: UPSTREAM_MODEL.into(),
                    weight: 1,
                }],
            }],
            enabled: true,
        }],
        proxies: outbound_proxy.into_iter().collect(),
        templates: vec![],
    };
    if controls.other_websocket_route {
        let group = ChannelGroupRecord {
            id: Uuid::new_v4(),
            name: "other-responses".into(),
            enabled: true,
        };
        let mut channel = records.channels[0].clone();
        channel.id = Uuid::new_v4();
        channel.channel_group_id = group.id;
        channel.enabled = true;
        channel.auto_disabled = false;
        channel.logical_channel_id = Uuid::new_v4();
        channel.capability_revision = Uuid::new_v4();
        channel.api_operation = ApiOperation::ResponsesWebSocket;
        let mut rule = records.model_rules[0].clone();
        rule.id = Uuid::new_v4();
        rule.client_model = "other-ws-model".into();
        rule.api_operation = ApiOperation::ResponsesWebSocket;
        rule.routing_tiers[0].candidates[0].channel_id = channel.id;
        if controls.other_route_authorized {
            records.api_keys[0].allowed_group_ids.push(group.id);
        }
        records.groups.push(group);
        records.channels.push(channel);
        records.model_rules.push(rule);
    }
    configure_records(&mut records);
    let runtime = Arc::new(RuntimeConfig::new(
        compile_control_plane_with_system_settings(
            records,
            SystemRuntimeSettings::new_with_all_and_websocket(
                UpstreamTimeoutDefaults::new(
                    Duration::from_secs(1),
                    Duration::from_secs(2),
                    Duration::from_secs(2),
                ),
                Default::default(),
                PassiveHealthSettings::default(),
                Default::default(),
                Default::default(),
                if controls.session_affinity {
                    let ttl = Duration::from_secs(300);
                    SessionAffinitySettings::new(
                        true,
                        100,
                        ttl,
                        vec![SessionAffinityRule::new(
                            "session".into(),
                            [1; 32],
                            vec![ApiFormat::OpenAiResponses].into(),
                            vec![].into(),
                            vec![SessionAffinityKeySource::RequestHeader(
                                "x-session-id".parse().unwrap(),
                            )]
                            .into(),
                            None,
                            ttl,
                        )]
                        .into(),
                    )
                } else {
                    SessionAffinitySettings::default()
                },
                ResponsesWebSocketSettings::new(
                    controls.max_idle_connections,
                    controls.idle_timeout,
                    Duration::from_secs(55 * 60),
                ),
            )
            .with_request_limits(ai_gateway::domain::RequestLimitsSettings::new(
                1_048_576,
                controls.message_bytes,
                1_048_576,
                1_048_576,
            )),
        )
        .unwrap(),
    ));
    let registry = Arc::new(UpstreamClientRegistry::new());
    let logs = RecordingRequestLogSink::default();
    let routing = RoutingRuntime::new(PassiveHealthPolicy::default());
    let proxy = ProxyService::with_dependencies_and_registry(
        Arc::clone(&runtime),
        Default::default(),
        Arc::clone(&registry),
        Arc::new(LimitedLogSink {
            logs: logs.clone(),
            remaining: AtomicUsize::new(controls.admitted_log_requests),
        }),
        routing.clone(),
        AdmissionRuntime::new(),
    )
    .unwrap();
    let upgrade_attempts = Arc::new(AtomicUsize::new(0));
    let counted_attempts = Arc::clone(&upgrade_attempts);
    let app = http::router(proxy.clone()).layer(axum::middleware::from_fn(
        move |request: axum::extract::Request, next: axum::middleware::Next| {
            let counted_attempts = Arc::clone(&counted_attempts);
            async move {
                if request.method() == axum::http::Method::GET
                    && request.uri().path() == "/v1/responses"
                {
                    counted_attempts.fetch_add(1, Ordering::SeqCst);
                }
                next.run(request).await
            }
        },
    ));
    let server = start_gateway(app).await;
    GatewayHarness {
        server,
        proxy,
        logs,
        runtime,
        routing,
        upgrade_attempts,
    }
}

struct LimitedLogSink {
    logs: RecordingRequestLogSink,
    remaining: AtomicUsize,
}

impl ai_gateway::application::RequestLogSink for LimitedLogSink {
    fn admit(
        &self,
        _: &ai_gateway::application::RequestLogIntent,
    ) -> Result<(), ai_gateway::application::RequestLogAdmissionError> {
        self.remaining
            .fetch_update(Ordering::SeqCst, Ordering::SeqCst, |n| n.checked_sub(1))
            .map(|_| ())
            .map_err(|_| ai_gateway::application::RequestLogAdmissionError)
    }

    fn try_record(&self, event: ai_gateway::domain::RequestLogEvent) {
        ai_gateway::application::RequestLogSink::try_record(&self.logs, event);
    }
}

#[tokio::test]
async fn log_admission_is_checked_for_each_websocket_create_before_dispatch() {
    for (allowed, continuation) in [(0, false), (1, false), (1, true)] {
        let upstream = start_mock_upstream().await;
        let gateway = gateway_harness_with_controls(
            &upstream,
            None,
            WebSocketControls {
                admitted_log_requests: allowed,
                ..Default::default()
            },
        )
        .await;
        let (mut client, _) = connect_async(websocket_request(
            gateway.server.address,
            CLIENT_KEY,
            "log-admission",
        ))
        .await
        .unwrap();
        let previous = if allowed == 1 {
            let events = response_create(&mut client, None).await;
            assert_eq!(events.last().unwrap()["type"], "response.completed");
            continuation.then(|| completed_response_id(&events).to_owned())
        } else {
            None
        };
        let events = response_create(&mut client, previous.as_deref()).await;
        assert_eq!(
            events.last().unwrap()["error"]["code"],
            "request_log_unavailable"
        );
        assert_eq!(events.last().unwrap()["status"], 503);
        assert_eq!(upstream.requests().len(), allowed);
        assert_eq!(gateway.logs.events().len(), allowed);
        if continuation {
            timeout(
                Duration::from_secs(2),
                gateway.proxy.wait_for_websocket_shutdown(),
            )
            .await
            .unwrap();
            let metrics = SystemMetricsService::new(
                PgPoolOptions::new()
                    .connect_lazy("postgres://postgres@localhost/unused")
                    .unwrap()
                    .into(),
                1,
            )
            .with_websocket_proxy(gateway.proxy.clone())
            .snapshot()
            .await;
            assert_eq!(metrics.websocket.leased_upstream_connections, 0);
            assert_eq!(metrics.websocket.idle_upstream_connections, 0);
        }
    }
}

fn websocket_request(
    gateway: SocketAddr,
    client_key: &str,
    session: &str,
) -> tokio_tungstenite::tungstenite::handshake::client::Request {
    let mut request = format!("ws://{gateway}/v1/responses")
        .into_client_request()
        .unwrap();
    request.headers_mut().insert(
        AUTHORIZATION,
        HeaderValue::from_str(&format!("Bearer {client_key}")).unwrap(),
    );
    request
        .headers_mut()
        .insert("x-session-id", HeaderValue::from_str(session).unwrap());
    request
}

async fn response_create(
    websocket: &mut tokio_tungstenite::WebSocketStream<
        tokio_tungstenite::MaybeTlsStream<tokio::net::TcpStream>,
    >,
    previous_response_id: Option<&str>,
) -> Vec<Value> {
    response_create_with_residual(websocket, previous_response_id, false).await
}

async fn response_create_with_residual(
    websocket: &mut tokio_tungstenite::WebSocketStream<
        tokio_tungstenite::MaybeTlsStream<tokio::net::TcpStream>,
    >,
    previous_response_id: Option<&str>,
    force_residual: bool,
) -> Vec<Value> {
    let mut body = json!({
        "type": "response.create",
        "model": CLIENT_MODEL,
        "input": [{"role": "user", "content": "hello"}],
        "reasoning": {"effort": "high"},
        "service_tier": "priority",
    });
    if let Some(previous_response_id) = previous_response_id {
        body["previous_response_id"] = json!(previous_response_id);
    }
    if force_residual {
        body["client_metadata"] = json!({"force_residual": true});
    }
    send_websocket_body(websocket, body).await
}

async fn send_websocket_body(
    websocket: &mut tokio_tungstenite::WebSocketStream<
        tokio_tungstenite::MaybeTlsStream<tokio::net::TcpStream>,
    >,
    body: Value,
) -> Vec<Value> {
    websocket
        .send(Message::Text(body.to_string().into()))
        .await
        .unwrap();
    let mut events = Vec::new();
    loop {
        let message = timeout(Duration::from_secs(2), websocket.next())
            .await
            .expect("gateway websocket response timed out")
            .expect("gateway websocket closed before terminal event")
            .expect("gateway websocket response failed");
        let Message::Text(text) = message else {
            continue;
        };
        let event: Value = serde_json::from_str(&text).unwrap();
        let terminal = matches!(
            event.get("type").and_then(Value::as_str),
            Some("response.completed" | "response.failed" | "error")
        );
        events.push(event);
        if terminal {
            return events;
        }
    }
}

fn completed_response_id(events: &[Value]) -> &str {
    events
        .iter()
        .find(|event| event["type"] == "response.completed")
        .and_then(|event| event["response"]["id"].as_str())
        .expect("missing response.completed id")
}

fn assert_previous_response_not_found(events: &[Value]) {
    assert_eq!(
        events,
        &[json!({
            "type": "error",
            "status": 404,
            "error": {
                "type": "invalid_request_error",
                "code": "previous_response_not_found",
                "message": "Previous response was not found. Retrying the full request."
            }
        })]
    );
}

async fn close_and_wait(
    mut websocket: tokio_tungstenite::WebSocketStream<
        tokio_tungstenite::MaybeTlsStream<tokio::net::TcpStream>,
    >,
) {
    websocket.close(None).await.unwrap();
    let _ = timeout(Duration::from_secs(1), websocket.next()).await;
}

#[tokio::test]
async fn shared_cli_fixture_preserves_websocket_tool_continuation_and_usage() {
    let upstream = start_mock_upstream_with_script(None, true).await;
    let gateway = gateway_harness(&upstream).await;
    let (mut socket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "shared-cli-fixture",
    ))
    .await
    .unwrap();
    let first = response_create(&mut socket, None).await;
    let terminal = first.last().unwrap();
    assert_eq!(terminal["type"], "response.completed");
    let call = &terminal["response"]["output"][0];
    assert_eq!(call["type"], "function_call");
    assert_eq!(call["call_id"], "call_system_e2e");
    assert_eq!(call["name"], "exec_command");
    let args: Value = serde_json::from_str(call["arguments"].as_str().unwrap()).unwrap();
    assert_eq!(args["cmd"], "cat marker.txt");
    let second = send_websocket_body(
        &mut socket,
        json!({
            "type": "response.create", "model": CLIENT_MODEL,
            "previous_response_id": completed_response_id(&first),
            "input": [{"type": "function_call_output", "call_id": call["call_id"], "output": "fixture-marker"}]
        }),
    )
    .await;
    assert_eq!(second.last().unwrap()["type"], "response.completed");
    assert_eq!(
        second.last().unwrap()["response"]["output"][0]["content"][0]["text"],
        "E2E_TOOL_OK"
    );
    close_and_wait(socket).await;
    let requests = upstream.requests();
    assert_eq!(requests.len(), 2);
    assert_eq!(requests[0].connection, requests[1].connection);
    assert_eq!(
        requests[1].body["previous_response_id"],
        completed_response_id(&first)
    );
    assert_eq!(requests[1].body["input"][0]["call_id"], "call_system_e2e");
    assert_eq!(requests[1].body["input"][0]["output"], "fixture-marker");
    for request in requests {
        assert_eq!(request.body["model"], UPSTREAM_MODEL);
    }
    let logs = gateway.logs.events();
    assert_eq!(logs.len(), 2);
    for log in logs {
        assert_eq!(log.request_protocol, RequestProtocol::WebSocket);
        assert_eq!(log.response_status_code, Some(200));
        let usage = log.billing.unwrap().usage.unwrap();
        assert_eq!(usage.input_tokens, 5);
        assert_eq!(usage.output_tokens, 2);
    }
}

#[tokio::test]
async fn responses_websocket_forwards_transforms_reuses_connection_and_logs_requests() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;

    let mut first_request = websocket_request(gateway.server.address, CLIENT_KEY, "session-a");
    first_request.headers_mut().insert(
        "forwarded",
        HeaderValue::from_static("for=192.0.2.1;proto=https"),
    );
    first_request
        .headers_mut()
        .insert("x-forwarded-for", HeaderValue::from_static("192.0.2.1"));
    first_request
        .headers_mut()
        .insert("cf-connecting-ip", HeaderValue::from_static("192.0.2.1"));

    let (mut first, response) = connect_async(first_request).await.unwrap();
    assert_eq!(response.status(), 101);
    let first_events = response_create(&mut first, None).await;
    assert_eq!(first_events[0]["type"], "response.created");
    assert_eq!(
        first_events
            .iter()
            .find(|event| event["type"] == "response.completed")
            .unwrap()["gateway_patched"],
        true
    );
    let first_response_id = completed_response_id(&first_events).to_owned();
    let second_events = response_create(&mut first, Some(&first_response_id)).await;
    assert_eq!(completed_response_id(&second_events), "resp-2");
    let second_response_id = completed_response_id(&second_events).to_owned();
    close_and_wait(first).await;

    let (mut reconnected, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "session-a",
    ))
    .await
    .unwrap();
    let reconnected_events = response_create(&mut reconnected, Some(&second_response_id)).await;
    assert_eq!(
        completed_response_id(&reconnected_events),
        "resp-3",
        "connection-local previous_response_id should survive downstream reconnect"
    );
    close_and_wait(reconnected).await;

    let (mut isolated, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "session-b",
    ))
    .await
    .unwrap();
    let isolated_events = response_create(&mut isolated, None).await;
    assert_eq!(completed_response_id(&isolated_events), "resp-4");
    close_and_wait(isolated).await;

    let handshakes = upstream.handshakes();
    assert_eq!(
        handshakes.len(),
        2,
        "same session should reuse one upstream socket while a different session is isolated"
    );
    assert_eq!(handshakes[0].uri, "/v1/responses");
    assert_eq!(
        handshakes[0].headers.get(AUTHORIZATION).unwrap(),
        "Bearer upstream-key"
    );
    assert_eq!(
        handshakes[0].headers.get("openai-beta").unwrap(),
        OPENAI_BETA
    );
    assert!(
        handshakes[0]
            .headers
            .get("sec-websocket-extensions")
            .unwrap()
            .to_str()
            .unwrap()
            .split(';')
            .next()
            .is_some_and(|extension| extension.trim() == "permessage-deflate")
    );
    assert_eq!(
        handshakes[0].headers.get("x-gateway-transform").unwrap(),
        "enabled"
    );
    assert_eq!(
        handshakes[0].headers.get("x-session-id").unwrap(),
        "session-a"
    );
    for name in ["forwarded", "x-forwarded-for", "cf-connecting-ip"] {
        assert!(
            handshakes[0].headers.get(name).is_none(),
            "{name} was forwarded"
        );
    }

    let requests = upstream.requests();
    assert_eq!(requests.len(), 4);
    assert_eq!(requests[0].connection, 0);
    assert_eq!(requests[1].connection, 0);
    assert_eq!(requests[2].connection, 0);
    assert_eq!(requests[3].connection, 1);
    assert_eq!(requests[0].body["model"], UPSTREAM_MODEL);
    assert_eq!(requests[0].body["metadata"]["gateway"], true);
    assert_eq!(requests[1].body["previous_response_id"], first_response_id);
    assert_eq!(requests[2].body["previous_response_id"], second_response_id);

    let logs = gateway.logs.events();
    assert_eq!(logs.len(), 4);
    for (index, event) in logs.into_iter().enumerate() {
        assert_eq!(
            event.response_model,
            Some(format!("snapshot-{}", index + 1))
        );
        assert_eq!(event.response_status_code, Some(200));
        assert_eq!(event.request_protocol, RequestProtocol::WebSocket);
        assert_eq!(event.reasoning_effort.as_deref(), Some("high"));
        assert_eq!(event.requested_service_tier.as_deref(), Some("priority"));
        assert_eq!(event.service_tier.as_deref(), Some("priority"));
        let usage = event.billing.unwrap().usage.unwrap();
        assert_eq!(usage.input_tokens, 5);
        assert_eq!(usage.cached_input_tokens, 1);
        assert_eq!(usage.output_tokens, 2);
        assert_eq!(usage.reasoning_tokens, 1);
    }

    let metrics = SystemMetricsService::new(
        PgPoolOptions::new()
            .connect_lazy("postgres://postgres@localhost/unused")
            .unwrap()
            .into(),
        1,
    )
    .with_websocket_proxy(gateway.proxy.clone())
    .snapshot()
    .await;
    assert_eq!(metrics.websocket.active_downstream_sessions, 0);
    assert_eq!(metrics.websocket.idle_upstream_connections, 2);
    assert_eq!(metrics.websocket.leased_upstream_connections, 0);
    assert_eq!(metrics.websocket.pool_hits_total, 2);
    assert_eq!(metrics.websocket.pool_misses_total, 2);
}

#[tokio::test]
async fn responses_websocket_preserves_size_fallback_without_replay() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;
    let (mut original, upgrade) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "original",
    ))
    .await
    .unwrap();
    assert_eq!(
        upgrade.headers()["x-codex-websocket-max-message-bytes"],
        "16777216"
    );
    let replacement = gateway_harness_with_controls(
        &upstream,
        None,
        WebSocketControls {
            message_bytes: 1_048_576,
            ..Default::default()
        },
    )
    .await;
    gateway
        .runtime
        .replace_snapshot(replacement.runtime.snapshot());
    original.close(None).await.unwrap();
    for session in ["size_local", "size_advertised", "size_close"] {
        let (mut ws, upgrade) = connect_async(websocket_request(
            gateway.server.address,
            CLIENT_KEY,
            session,
        ))
        .await
        .unwrap();
        assert_eq!(
            upgrade.headers()["x-codex-websocket-max-message-bytes"],
            "1048576"
        );
        let body = if session == "size_local" {
            "x".repeat(1_048_577)
        } else if session == "size_advertised" {
            let create =
                json!({"type":"response.create", "model":CLIENT_MODEL, "input":[]}).to_string();
            assert!(
                create.len() <= 64,
                "only the final transformed create exceeds the upstream limit"
            );
            create
        } else {
            json!({"type":"response.create", "model":CLIENT_MODEL, "input":[], "client_metadata":{"close_size":true}}).to_string()
        };
        ws.send(Message::text(body)).await.unwrap();
        let message = timeout(Duration::from_secs(2), ws.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let Message::Close(Some(frame)) = message else {
            panic!("expected immediate close: {message:?}");
        };
        assert_eq!(u16::from(frame.code), 1009);
        assert_eq!(frame.reason.as_str(), "request too large");
        assert_eq!(
            upstream.requests().len(),
            usize::from(session == "size_close")
        );
    }
}

#[tokio::test]
async fn responses_websocket_interrupt_tracks_terminal_and_correlates_optional_ack() {
    for order in [
        "ack_first",
        "ack_last",
        "wrong_ack",
        "failed_ack",
        "no_ack",
        "ack_idle",
        "foreign_terminal",
        "late_failed_ack",
        "early_failed_ack",
        "second_create",
    ] {
        let upstream = start_mock_upstream().await;
        let gateway =
            gateway_harness_with_records(&upstream, None, Default::default(), |records| {
                if matches!(order, "ack_idle" | "ack_last") {
                    records.channels[0].stream_idle_timeout_ms = Some(250);
                }
            })
            .await;
        let (mut ws, _) =
            connect_async(websocket_request(gateway.server.address, CLIENT_KEY, order))
                .await
                .unwrap();
        let create = json!({"type":"response.create", "model":CLIENT_MODEL,
            "input":[{"type":"additional_tools", "id":"at_test", "role":"developer", "tools":[
                {"type":"function", "name":"lookup", "parameters":{"type":"object"}}
            ]}, {"type":"message", "role":"developer", "content":[{"type":"input_text", "text":"Be concise."}]}],
            "reasoning":{"context":"all_turns"}, "parallel_tool_calls":false,
            "client_metadata":{"interrupt":order, "ws_request_header_x_openai_internal_codex_responses_lite":"true"}
        });
        ws.send(Message::text(create.to_string())).await.unwrap();
        let created = timeout(Duration::from_secs(2), ws.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let created: Value = serde_json::from_str(created.to_text().unwrap()).unwrap();
        assert_eq!(created["type"], "response.created");
        let id = created["response"]["id"].as_str().unwrap();
        let forwarded = &upstream.requests()[0].body;
        for field in [
            "client_metadata",
            "input",
            "reasoning",
            "parallel_tool_calls",
        ] {
            assert_eq!(forwarded[field], create[field]);
        }
        assert!(forwarded.get("tools").is_none());
        let control = if order == "second_create" {
            create
        } else {
            json!({"type":"response.interrupt","response_id":id,"mode":"discard_partial_items"})
        };
        ws.send(Message::text(control.to_string())).await.unwrap();
        if matches!(order, "wrong_ack" | "foreign_terminal" | "second_create") {
            if matches!(order, "foreign_terminal" | "second_create") {
                let error = timeout(Duration::from_secs(2), ws.next())
                    .await
                    .unwrap()
                    .unwrap()
                    .unwrap();
                let error: Value = serde_json::from_str(error.to_text().unwrap()).unwrap();
                if order == "second_create" {
                    assert_eq!(error["error"]["code"], "websocket_request_in_progress");
                } else {
                    assert_eq!(
                        error,
                        json!({"type":"response.interrupt.accepted", "response_id":id})
                    );
                }
            }
            assert!(matches!(
                timeout(Duration::from_secs(2), ws.next()).await.unwrap(),
                Some(Ok(Message::Close(_)))
            ));
            if order == "foreign_terminal" {
                assert!(
                    gateway.logs.events()[0]
                        .billing
                        .as_ref()
                        .unwrap()
                        .usage
                        .is_none()
                );
            }
            let (mut reconnected, _) =
                connect_async(websocket_request(gateway.server.address, CLIENT_KEY, order))
                    .await
                    .unwrap();
            assert_previous_response_not_found(&response_create(&mut reconnected, Some(id)).await);
            assert_eq!(upstream.requests().len(), 1);
            continue;
        }
        let expected: &[&str] = if matches!(order, "no_ack" | "ack_idle") {
            &["response.completed"]
        } else if order == "late_failed_ack" {
            &[
                "response.incomplete",
                "response.metadata",
                "response.interrupt.failed",
            ]
        } else if order == "early_failed_ack" {
            &["response.interrupt.failed", "response.incomplete"]
        } else if order == "failed_ack" {
            &["response.interrupt.failed", "response.completed"]
        } else if order == "ack_last" {
            &[
                "response.incomplete",
                "responsesapi.websocket_timing",
                "responsesapi.websocket_timing",
                "responsesapi.websocket_timing",
                "responsesapi.websocket_timing",
                "response.metadata",
                "response.interrupt.accepted",
            ]
        } else {
            &["response.interrupt.accepted", "response.completed"]
        };
        for kind in expected {
            let message = timeout(Duration::from_secs(2), ws.next())
                .await
                .unwrap()
                .unwrap()
                .unwrap();
            let event: Value = serde_json::from_str(message.to_text().unwrap()).unwrap();
            assert_eq!(event["type"], *kind);
        }
        if order == "ack_idle" {
            assert!(matches!(
                timeout(Duration::from_secs(2), ws.next()).await.unwrap(),
                Some(Ok(Message::Close(_)))
            ));
            assert_eq!(gateway.logs.events().len(), 1);
            continue;
        }
        assert_eq!(
            completed_response_id(&response_create(&mut ws, Some(id)).await),
            "resp-2"
        );
        assert_eq!(upstream.handshakes().len(), 1);
        assert_eq!(gateway.logs.events().len(), 2);
        assert_eq!(
            gateway.logs.events()[0].outcome,
            ai_gateway::domain::RequestLogOutcome::Succeeded
        );
        assert_eq!(
            gateway.logs.events()[0]
                .billing
                .as_ref()
                .unwrap()
                .usage
                .as_ref()
                .unwrap()
                .output_tokens,
            2
        );
    }
}

#[tokio::test]
async fn interrupt_crossing_successful_completion_is_answered_locally_once() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;
    let (mut ws, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "crossing",
    ))
    .await
    .unwrap();
    ws.send(Message::text(
        json!({"type":"response.create", "model":CLIENT_MODEL,"input":[]}).to_string(),
    ))
    .await
    .unwrap();
    let next = ws.next().await.unwrap().unwrap();
    let created: Value = serde_json::from_str(next.to_text().unwrap()).unwrap();
    assert_eq!(created["type"], "response.created");
    let id = created["response"]["id"].as_str().unwrap();
    timeout(Duration::from_secs(2), async {
        while gateway.logs.events().is_empty() {
            tokio::task::yield_now().await;
        }
    })
    .await
    .unwrap();
    ws.send(Message::text(
        json!({"type":"response.interrupt", "response_id":id, "mode":"discard_partial_items"})
            .to_string(),
    ))
    .await
    .unwrap();
    for kind in ["response.completed", "response.interrupt.failed"] {
        let frame = timeout(Duration::from_secs(2), ws.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let event: Value = serde_json::from_str(frame.to_text().unwrap()).unwrap();
        assert_eq!(event["type"], kind);
        if kind == "response.interrupt.failed" {
            assert_eq!(event["response_id"], id);
        }
    }
    assert_eq!(upstream.requests().len(), 1);
    assert_eq!(gateway.logs.events().len(), 1);
    assert_eq!(
        completed_response_id(&response_create(&mut ws, Some(id)).await),
        "resp-2"
    );
    assert_eq!(upstream.handshakes().len(), 1);
}

#[tokio::test]
async fn completed_drains_release_concurrency_and_do_not_need_an_ack_for_exact_continuation() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness_with_records(&upstream, None, Default::default(), |records| {
        records.api_keys[0].max_concurrent_requests = Some(1);
        records.channels[0].stream_idle_timeout_ms = Some(250);
    })
    .await;
    let (mut ws, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "drain",
    ))
    .await
    .unwrap();
    let (mut other, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "other",
    ))
    .await
    .unwrap();
    let mut previous = None;
    for round in 0..2 {
        let mut create = json!({"type":"response.create","model":CLIENT_MODEL,"input":[],"client_metadata":{"interrupt":"no_ack"}});
        if let Some(id) = previous {
            create["previous_response_id"] = id;
        }
        ws.send(Message::text(create.to_string())).await.unwrap();
        let created = timeout(Duration::from_secs(2), ws.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let created: Value = serde_json::from_str(created.to_text().unwrap()).unwrap();
        assert_eq!(created["type"], "response.created");
        let id = created["response"]["id"].clone();
        ws.send(Message::text(
            json!({"type":"response.interrupt", "mode":"discard_partial_items", "response_id":id})
                .to_string(),
        ))
        .await
        .unwrap();
        let terminal = timeout(Duration::from_secs(2), ws.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let terminal: Value = serde_json::from_str(terminal.to_text().unwrap()).unwrap();
        assert_eq!(terminal["type"], "response.completed");
        assert_eq!(terminal["response"]["id"], id);
        previous = Some(id);
        if round == 0 {
            assert_eq!(
                completed_response_id(&response_create(&mut other, None).await),
                "resp-2"
            );
        }
    }
    let mut create = json!({"type":"response.create", "model":CLIENT_MODEL,"input":[], "previous_response_id":previous, "client_metadata":{"delayed_ack":"resp-1"}});
    let events = send_websocket_body(&mut ws, create.clone()).await;
    assert_eq!(events.len(), 2);
    assert_eq!(events[0]["type"], "response.created");
    assert_eq!(completed_response_id(&events), "resp-4");
    create["previous_response_id"] = json!("resp-4");
    create["client_metadata"] = json!({"delayed_ack":"resp-3", "close_size":true});
    ws.send(Message::text(create.to_string())).await.unwrap();
    assert!(
        matches!(timeout(Duration::from_secs(2), ws.next()).await.unwrap(), Some(Ok(Message::Close(Some(frame)))) if u16::from(frame.code) == 1009)
    );
    assert_eq!(upstream.handshakes().len(), 2);
    assert_eq!(gateway.logs.events().len(), 5);
}

#[tokio::test]
async fn responses_websocket_reports_missing_state_without_dispatching_incremental_input() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness_with_controls(
        &upstream,
        None,
        WebSocketControls {
            max_idle_connections: 0,
            ..WebSocketControls::default()
        },
    )
    .await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "evicted-state",
    ))
    .await
    .unwrap();

    let first = response_create(&mut websocket, None).await;
    let first_response_id = completed_response_id(&first).to_owned();
    let missing = response_create(&mut websocket, Some(&first_response_id)).await;
    assert_previous_response_not_found(&missing);
    assert_eq!(upstream.handshakes().len(), 1);
    assert_eq!(upstream.requests().len(), 1);

    let retried = response_create(&mut websocket, None).await;
    assert_eq!(completed_response_id(&retried), "resp-2");
    close_and_wait(websocket).await;

    let requests = upstream.requests();
    assert_eq!(requests.len(), 2);
    assert_eq!(requests[0].connection, 0);
    assert_eq!(requests[1].connection, 1);
    let logs = gateway.logs.events();
    assert_eq!(logs.len(), 3);
    assert_eq!(logs[1].response_status_code, Some(404));
    assert_eq!(
        logs[1].error_code.as_deref(),
        Some("previous_response_not_found")
    );
}

async fn round_robin_gateway(
    first: &MockResponsesWebSocket,
    second: &MockResponsesWebSocket,
    controls: WebSocketControls,
) -> GatewayHarness {
    gateway_harness_with_records(first, None, controls, |records| {
        let mut alternate = records.channels[0].clone();
        alternate.id = Uuid::new_v4();
        alternate.logical_channel_id = Uuid::new_v4();
        alternate.access_id = Uuid::new_v4();
        alternate.access_revision = Uuid::new_v4();
        alternate.capability_revision = Uuid::new_v4();
        alternate.base_url = second.base_url();
        alternate.available_models = vec!["alternate-model".into()];
        let tier = &mut records.model_rules[0].routing_tiers[0];
        tier.selection_strategy = "weighted_round_robin".into();
        tier.candidates.push(ModelRuleRouteCandidate {
            channel_id: alternate.id,
            upstream_model: "alternate-model".into(),
            weight: 1,
        });
        records.channels.push(alternate);
    })
    .await
}

#[tokio::test]
async fn full_creates_follow_routing_and_continuations_reuse_the_originating_socket() {
    let upstream = start_mock_upstream().await;
    let gateway = round_robin_gateway(&upstream, &upstream, Default::default()).await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "route",
    ))
    .await
    .unwrap();
    let first = response_create(&mut websocket, None).await;
    let second = response_create(&mut websocket, None).await;
    assert_ne!(
        completed_response_id(&first),
        completed_response_id(&second)
    );
    assert_previous_response_not_found(&response_create(&mut websocket, Some("unknown-id")).await);
    assert_eq!(upstream.requests().len(), 2);
    let third = response_create(&mut websocket, Some(completed_response_id(&first))).await;
    assert_eq!(completed_response_id(&third), "resp-3");
    let requests = upstream.requests();
    assert_eq!(requests.len(), 3);
    assert_ne!(requests[0].connection, requests[1].connection);
    assert_ne!(requests[0].body["model"], requests[1].body["model"]);
    assert_eq!(requests[0].connection, requests[2].connection);
    assert_eq!(requests[0].body["model"], requests[2].body["model"]);
}

#[tokio::test]
async fn continuation_uses_origin_socket_without_replacing_rebound_affinity() {
    let upstream = start_mock_upstream().await;
    let gateway = round_robin_gateway(
        &upstream,
        &upstream,
        WebSocketControls {
            session_affinity: true,
            ..Default::default()
        },
    )
    .await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "rebound-session",
    ))
    .await
    .unwrap();
    let first = response_create(&mut websocket, None).await;
    let origin_id = completed_response_id(&first);
    let clear = gateway.routing.clear_session_affinity_cache(None).unwrap();
    assert_eq!(clear.cleared_entries, 1);
    let second = response_create(&mut websocket, None).await;
    assert_ne!(origin_id, completed_response_id(&second));

    let continuation = response_create(&mut websocket, Some(origin_id)).await;
    assert_eq!(completed_response_id(&continuation), "resp-3");
    let full = response_create(&mut websocket, None).await;
    assert_eq!(completed_response_id(&full), "resp-4");
    let requests = upstream.requests();
    assert_eq!(requests.len(), 4);
    assert_ne!(requests[0].connection, requests[1].connection);
    assert_eq!(requests[2].connection, requests[0].connection);
    assert_eq!(requests[2].body["model"], requests[0].body["model"]);
    assert_eq!(requests[3].connection, requests[1].connection);
}

#[tokio::test]
async fn colliding_provider_ids_do_not_dispatch_a_continuation() {
    let first = start_mock_upstream().await;
    let second = start_mock_upstream().await;
    let gateway = round_robin_gateway(&first, &second, Default::default()).await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "collision",
    ))
    .await
    .unwrap();
    for _ in 0..2 {
        assert_eq!(
            completed_response_id(&response_create(&mut websocket, None).await),
            "resp-1"
        );
    }
    assert_previous_response_not_found(&response_create(&mut websocket, Some("resp-1")).await);
    assert_eq!(first.requests().len(), 1);
    assert_eq!(second.requests().len(), 1);
}

#[tokio::test]
async fn transformed_continuation_cannot_dispatch_on_an_unrelated_socket() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness_with_records(&upstream, None, Default::default(), |records| {
        records.channels[0].override_document["request_json"] = json!([
            {"op":"add", "path":"/previous_response_id", "value":"injected"}
        ]);
    })
    .await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "transformed",
    ))
    .await
    .unwrap();
    assert_previous_response_not_found(&response_create(&mut websocket, None).await);
    assert!(upstream.handshakes().is_empty());
    assert!(upstream.requests().is_empty());
}

#[tokio::test]
async fn credential_disabling_rotation_and_rebinding_invalidate_pinned_continuations() {
    for controls in [
        WebSocketControls {
            channel_enabled: false,
            ..WebSocketControls::default()
        },
        WebSocketControls {
            credential_revision: 2,
            ..WebSocketControls::default()
        },
        WebSocketControls {
            credential_binding_revision: 2,
            ..WebSocketControls::default()
        },
    ] {
        let upstream = start_mock_upstream().await;
        let gateway = gateway_harness(&upstream).await;
        let (mut websocket, _) = connect_async(websocket_request(
            gateway.server.address,
            CLIENT_KEY,
            "credential-revision",
        ))
        .await
        .unwrap();
        let first = response_create(&mut websocket, None).await;
        let response_id = completed_response_id(&first).to_owned();
        let replacement = gateway_harness_with_controls(&upstream, None, controls).await;
        gateway
            .runtime
            .replace_snapshot(replacement.runtime.snapshot());
        let missing = response_create(&mut websocket, Some(&response_id)).await;
        assert_previous_response_not_found(&missing);
        assert_eq!(upstream.requests().len(), 1);
        assert_eq!(upstream.handshakes().len(), 1);
        if !controls.channel_enabled {
            let recovered = gateway_harness_with_controls(
                &upstream,
                None,
                WebSocketControls {
                    credential_revision: 3,
                    ..WebSocketControls::default()
                },
            )
            .await;
            gateway
                .runtime
                .replace_snapshot(recovered.runtime.snapshot());
        }
        let retried = response_create(&mut websocket, None).await;
        assert_eq!(completed_response_id(&retried), "resp-2");
        assert_eq!(upstream.handshakes().len(), 2);
        close_and_wait(websocket).await;
        assert!(
            gateway
                .logs
                .events()
                .iter()
                .any(|event| event.response_status_code == Some(404)
                    && event.error_code.as_deref() == Some("previous_response_not_found"))
        );
    }
}

#[tokio::test]
async fn responses_websocket_discards_upstream_state_after_previous_response_not_found() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "stale-response",
    ))
    .await
    .unwrap();

    // The gateway knows this completed ID, but the upstream independently lost its state.
    let first = send_websocket_body(
        &mut websocket,
        json!({
            "type":"response.create", "model": CLIENT_MODEL, "client_metadata":{"forget_state":true}
        }),
    )
    .await;
    let missing = response_create(&mut websocket, Some(completed_response_id(&first))).await;
    assert_previous_response_not_found(&missing);
    let retried = response_create(&mut websocket, None).await;
    assert_eq!(completed_response_id(&retried), "resp-2");
    close_and_wait(websocket).await;

    let requests = upstream.requests();
    assert_eq!(requests.len(), 3);
    assert_eq!(requests[0].connection, 0);
    assert_eq!(requests[1].connection, 0);
    assert_eq!(requests[2].connection, 1);
    let logs = gateway.logs.events();
    assert_eq!(logs[1].response_status_code, Some(404));
    assert_eq!(
        logs[1].error_code.as_deref(),
        Some("previous_response_not_found")
    );
}

#[tokio::test]
async fn responses_websocket_reconnects_after_upstream_connection_limit() {
    let connection_limit = json!({
        "type": "error",
        "status": 400,
        "error": {
            "type": "invalid_request_error",
            "code": "websocket_connection_limit_reached",
            "message": "Responses websocket connection limit reached (60 minutes). Create a new websocket connection to continue."
        }
    });
    let upstream = start_mock_upstream_with_first_error(Some(connection_limit.clone())).await;
    let gateway = gateway_harness(&upstream).await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "connection-limit",
    ))
    .await
    .unwrap();

    let limited = response_create(&mut websocket, None).await;
    assert_eq!(limited, vec![connection_limit]);
    let retried = response_create(&mut websocket, None).await;
    assert_eq!(completed_response_id(&retried), "resp-1");
    close_and_wait(websocket).await;

    let requests = upstream.requests();
    assert_eq!(requests.len(), 2);
    assert_eq!(requests[0].connection, 0);
    assert_eq!(requests[1].connection, 1);
    let logs = gateway.logs.events();
    assert_eq!(logs[0].response_status_code, Some(400));
    assert_eq!(
        logs[0].error_code.as_deref(),
        Some("websocket_connection_limit_reached")
    );
}

#[tokio::test]
async fn responses_websocket_wraps_upstream_upgrade_rejection_for_http_fallback() {
    let trace = proxy_trace::capture();
    let upstream = start_rejecting_upstream(axum::http::StatusCode::SERVICE_UNAVAILABLE).await;
    let gateway = gateway_harness(&upstream).await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "upstream-upgrade-rejected",
    ))
    .await
    .unwrap();

    let events = response_create(&mut websocket, None).await;
    let error = events.last().unwrap();
    assert_eq!(error["type"], "error");
    assert_eq!(error["status"], 426);
    assert_eq!(error["error"]["type"], "invalid_request_error");
    assert_eq!(error["error"]["code"], "websocket_unavailable");
    assert!(
        error["error"]["message"]
            .as_str()
            .unwrap()
            .contains("POST /v1/responses")
    );
    assert!(upstream.requests().is_empty());
    let logs = gateway.logs.events();
    assert_eq!(logs.len(), 1);
    assert_eq!(logs[0].response_status_code, Some(426));
    assert_eq!(logs[0].error_code.as_deref(), Some("websocket_unavailable"));
    let trace = std::fs::read_to_string(trace.path()).unwrap();
    let id = format!("request_id={}", logs[0].id);
    let correlated: Vec<_> = trace.lines().filter(|line| line.contains(&id)).collect();
    let [completed] = correlated.as_slice() else {
        panic!("expected only the terminal trace, without a create dispatch: {correlated:?}");
    };
    assert!(completed.contains("proxy_request_completed"));
    assert!(completed.contains("candidate_attempt=1"));
    assert!(completed.contains("attempt_phase=\"websocket_setup\""));
    assert!(completed.contains("dispatch_attempts=0"));
}

#[tokio::test]
async fn responses_websocket_rejects_an_invalid_gateway_api_key_during_upgrade() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;

    let error = connect_async(websocket_request(
        gateway.server.address,
        "invalid-key",
        "session-a",
    ))
    .await
    .expect_err("invalid gateway key should reject the websocket upgrade");
    let WebSocketError::Http(response) = error else {
        panic!("expected an HTTP websocket handshake error");
    };
    assert_eq!(response.status(), 401);
    assert!(upstream.handshakes().is_empty());
}

#[tokio::test]
async fn responses_websocket_preserves_permission_errors_during_upgrade() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness_with_controls(
        &upstream,
        None,
        WebSocketControls {
            proxy_permission: false,
            ..WebSocketControls::default()
        },
    )
    .await;

    let error = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "forbidden",
    ))
    .await
    .expect_err("missing Responses proxy permission must reject the upgrade");
    let WebSocketError::Http(response) = error else {
        panic!("expected an HTTP websocket handshake error");
    };
    assert_eq!(response.status(), 403);
    let body: Value = serde_json::from_slice(response.body().as_ref().unwrap()).unwrap();
    assert_eq!(body["error"]["code"], "permission_denied");
    assert!(upstream.handshakes().is_empty());
}

#[tokio::test]
async fn responses_websocket_strips_unknown_create_fields_before_dispatch() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "unknown-field-session",
    ))
    .await
    .unwrap();

    let input = json!([{"role":"user", "content":"hello", "future_field":true}]);
    let events = send_websocket_body(
        &mut websocket,
        json!({
            "type": "response.create",
            "model": CLIENT_MODEL,
            "input": input,
            "future_field": true
        }),
    )
    .await;
    assert_eq!(events.last().unwrap()["type"], "response.completed");
    close_and_wait(websocket).await;
    let requests = upstream.requests();
    assert_eq!(requests.len(), 1);
    assert_eq!(requests[0].body["type"], "response.create");
    assert_eq!(requests[0].body["input"], input);
    assert!(requests[0].body.get("future_field").is_none());
}

#[tokio::test]
async fn responses_websocket_excludes_channels_without_websocket_support() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness_with_controls(
        &upstream,
        None,
        WebSocketControls {
            channel_supported: false,
            ..WebSocketControls::default()
        },
    )
    .await;
    let error = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "unsupported-channel",
    ))
    .await
    .expect_err("an HTTP-only key must reject the upgrade");
    assert_upgrade_unavailable(error);
    assert!(upstream.handshakes().is_empty());
}

fn assert_upgrade_unavailable(error: WebSocketError) {
    let WebSocketError::Http(response) = error else {
        panic!("expected HTTP upgrade rejection, got {error:?}");
    };
    assert_eq!(response.status(), 426);
    let body: Value = serde_json::from_slice(response.body().as_ref().unwrap()).unwrap();
    assert_eq!(body["error"]["code"], "websocket_unavailable");
    assert_eq!(body["error"]["type"], "invalid_request_error");
    assert!(
        body["error"]["message"]
            .as_str()
            .unwrap()
            .contains("POST /v1/responses")
    );
}

#[tokio::test]
async fn responses_websocket_upgrade_excludes_disabled_and_unauthorized_routes() {
    for controls in [
        WebSocketControls {
            group_enabled: false,
            ..WebSocketControls::default()
        },
        WebSocketControls {
            channel_enabled: false,
            ..WebSocketControls::default()
        },
        WebSocketControls {
            auto_disabled: true,
            ..WebSocketControls::default()
        },
        WebSocketControls {
            channel_supported: false,
            other_websocket_route: true,
            other_route_authorized: false,
            ..WebSocketControls::default()
        },
    ] {
        let upstream = start_mock_upstream().await;
        let gateway = gateway_harness_with_controls(&upstream, None, controls).await;
        let error = connect_async(websocket_request(
            gateway.server.address,
            CLIENT_KEY,
            "unavailable",
        ))
        .await
        .expect_err("no eligible WS route must reject the upgrade");
        assert_upgrade_unavailable(error);
        assert!(upstream.handshakes().is_empty());
        assert_eq!(gateway.proxy.active_websocket_sessions(), 0);
    }
}

#[tokio::test]
async fn responses_websocket_model_without_ws_sends_426_after_upgrade_and_logs_it() {
    for controls in [
        WebSocketControls {
            channel_supported: false,
            ..WebSocketControls::default()
        },
        WebSocketControls {
            group_enabled: false,
            ..WebSocketControls::default()
        },
        WebSocketControls {
            channel_enabled: false,
            ..WebSocketControls::default()
        },
        WebSocketControls {
            auto_disabled: true,
            ..WebSocketControls::default()
        },
    ] {
        let upstream = start_mock_upstream().await;
        let gateway = gateway_harness_with_controls(
            &upstream,
            None,
            WebSocketControls {
                other_websocket_route: true,
                ..controls
            },
        )
        .await;
        let (mut socket, response) = connect_async(websocket_request(
            gateway.server.address,
            CLIENT_KEY,
            "mixed",
        ))
        .await
        .unwrap();
        assert_eq!(
            response.status(),
            101,
            "another accessible model still supports WS"
        );
        let events = response_create(&mut socket, None).await;
        let terminal = events.last().unwrap();
        assert_eq!(terminal["type"], "error");
        assert_eq!(terminal["status"], 426);
        assert_eq!(terminal["error"]["code"], "websocket_unavailable");
        assert!(
            upstream.handshakes().is_empty(),
            "do not dispatch or replay a rejected request"
        );
        let logs = gateway.logs.events();
        assert_eq!(logs.len(), 1);
        assert_eq!(logs[0].response_status_code, Some(426));
        assert_eq!(logs[0].error_code.as_deref(), Some("websocket_unavailable"));
    }
}

#[tokio::test]
async fn responses_websocket_upgrade_checks_passive_health_without_acquiring_a_lease() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;
    let snapshot = gateway.runtime.snapshot();
    let key = snapshot.authenticate(CLIENT_KEY).unwrap();
    for _ in 0..3 {
        let ai_gateway::routing::SelectionResult::Selected(mut selected) =
            gateway.routing.select_operation_with_affinity_excluding(
                &snapshot,
                &key,
                ApiOperation::ResponsesWebSocket,
                RequestProtocol::WebSocket,
                CLIENT_MODEL,
                None,
                &[],
            )
        else {
            panic!("expected an eligible channel");
        };
        selected.lease.connection_failed();
    }
    let pressure = gateway.routing.pressure_snapshot();
    let error = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "cooling",
    ))
    .await
    .expect_err("cooling WS route must reject the upgrade");
    assert_upgrade_unavailable(error);
    assert_eq!(
        gateway.routing.pressure_snapshot().in_flight_requests,
        pressure.in_flight_requests
    );
    assert!(upstream.handshakes().is_empty());
}

#[tokio::test]
async fn responses_websocket_mixed_routes_keep_ws_support_and_model_not_found_errors() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness_with_controls(
        &upstream,
        None,
        WebSocketControls {
            channel_supported: false,
            other_websocket_route: true,
            ..WebSocketControls::default()
        },
    )
    .await;
    let (mut socket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "mixed-models",
    ))
    .await
    .unwrap();
    let events = send_websocket_body(
        &mut socket,
        json!({
            "type": "response.create", "model": "other-ws-model",
            "input": [{"role": "user", "content": "hello"}]
        }),
    )
    .await;
    assert_eq!(completed_response_id(&events), "resp-1");
    let events = send_websocket_body(
        &mut socket,
        json!({
            "type": "response.create", "model": "unknown-model",
            "input": [{"role": "user", "content": "hello"}]
        }),
    )
    .await;
    let error = events.last().unwrap();
    assert_eq!(error["status"], 404);
    assert_eq!(error["error"]["code"], "model_not_found");
    assert_eq!(upstream.requests().len(), 1);
}

#[tokio::test]
async fn responses_websocket_zero_idle_capacity_disables_connection_reuse() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness_with_controls(
        &upstream,
        None,
        WebSocketControls {
            max_idle_connections: 0,
            ..WebSocketControls::default()
        },
    )
    .await;

    for _ in 0..2 {
        let (mut websocket, _) = connect_async(websocket_request(
            gateway.server.address,
            CLIENT_KEY,
            "no-pool-session",
        ))
        .await
        .unwrap();
        response_create(&mut websocket, None).await;
        close_and_wait(websocket).await;
    }

    assert_eq!(upstream.handshakes().len(), 2);
    let metrics = SystemMetricsService::new(
        PgPoolOptions::new()
            .connect_lazy("postgres://postgres@localhost/unused")
            .unwrap()
            .into(),
        1,
    )
    .with_websocket_proxy(gateway.proxy.clone())
    .snapshot()
    .await;
    assert_eq!(metrics.websocket.pool_capacity, 0);
    assert_eq!(metrics.websocket.idle_upstream_connections, 0);
    assert_eq!(metrics.websocket.pool_hits_total, 0);
    assert_eq!(metrics.websocket.pool_misses_total, 2);
    assert_eq!(metrics.websocket.pool_discarded_total, 2);
}

#[tokio::test]
async fn responses_websocket_shutdown_closes_idle_sessions_and_rejects_new_upgrades() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "shutdown-session",
    ))
    .await
    .unwrap();
    assert_eq!(gateway.proxy.active_websocket_sessions(), 1);

    gateway.proxy.begin_websocket_shutdown();
    let close = timeout(Duration::from_secs(1), websocket.next())
        .await
        .expect("idle websocket was not closed during shutdown")
        .expect("idle websocket ended without a close frame")
        .expect("idle websocket close failed");
    assert!(matches!(close, Message::Close(_)));
    timeout(
        Duration::from_secs(1),
        gateway.proxy.wait_for_websocket_shutdown(),
    )
    .await
    .expect("websocket lifecycle did not drain");

    let error = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "late-session",
    ))
    .await
    .expect_err("new websocket upgrades must be rejected during shutdown");
    let WebSocketError::Http(response) = error else {
        panic!("expected an HTTP websocket handshake error");
    };
    assert_eq!(response.status(), 503);
    assert!(upstream.handshakes().is_empty());
}

#[tokio::test]
async fn responses_websocket_pool_discards_connections_with_residual_events() {
    let upstream = start_mock_upstream().await;
    let gateway = gateway_harness(&upstream).await;
    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "residual-session",
    ))
    .await
    .unwrap();

    let first = response_create_with_residual(&mut websocket, None, true).await;
    assert_eq!(completed_response_id(&first), "resp-1");
    tokio::time::sleep(Duration::from_millis(50)).await;
    let second = response_create(&mut websocket, None).await;
    assert_eq!(completed_response_id(&second), "resp-2");
    close_and_wait(websocket).await;

    let requests = upstream.requests();
    assert_eq!(requests.len(), 2);
    assert_eq!(requests[0].connection, 0);
    assert_eq!(
        requests[1].connection, 1,
        "a connection with an event queued after response.completed must not be reused"
    );
}

#[tokio::test]
async fn responses_websocket_uses_authenticated_http_connect_proxy() {
    let upstream = start_mock_upstream().await;
    let outbound_proxy = start_http_connect_proxy().await;
    let gateway = gateway_harness_with_proxy(
        &upstream,
        Some(ProxyRecord {
            id: Uuid::new_v4(),
            name: "websocket-proxy".into(),
            proxy_url: format!("http://{}", outbound_proxy.address),
            username: Some("proxy-user".into()),
            password: Some("proxy-pass".into()),
            no_proxy_hosts: vec![],
            enabled: true,
        }),
    )
    .await;

    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "proxy-session",
    ))
    .await
    .unwrap();
    let events = response_create(&mut websocket, None).await;
    assert_eq!(completed_response_id(&events), "resp-1");
    close_and_wait(websocket).await;

    let request = outbound_proxy
        .request
        .lock()
        .unwrap()
        .take()
        .expect("proxy should receive CONNECT");
    assert_eq!(request.method, Method::CONNECT);
    assert_eq!(request.authority.as_str(), upstream.address.to_string());
    assert_eq!(
        request.headers[PROXY_AUTHORIZATION],
        "Basic cHJveHktdXNlcjpwcm94eS1wYXNz"
    );
}

#[tokio::test]
async fn responses_websocket_uses_authenticated_socks5h_proxy() {
    let upstream = start_mock_upstream().await;
    let outbound_proxy = start_socks5_proxy().await;
    let gateway = gateway_harness_with_proxy(
        &upstream,
        Some(ProxyRecord {
            id: Uuid::new_v4(),
            name: "websocket-socks".into(),
            proxy_url: format!("socks5h://{}", outbound_proxy.address),
            username: Some("socks-user".into()),
            password: Some("socks-pass".into()),
            no_proxy_hosts: vec![],
            enabled: true,
        }),
    )
    .await;

    let (mut websocket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "socks-session",
    ))
    .await
    .unwrap();
    let events = response_create(&mut websocket, None).await;
    assert_eq!(completed_response_id(&events), "resp-1");
    close_and_wait(websocket).await;

    assert_eq!(
        outbound_proxy.credentials.lock().unwrap().clone(),
        Some(("socks-user".into(), "socks-pass".into()))
    );
    assert_eq!(
        outbound_proxy.target.lock().unwrap().clone(),
        Some(("127.0.0.1".into(), upstream.address.port()))
    );
}

/// A paid provider is never used by this manual client-compatibility test.
async fn start_http_fallback_upstream() -> MockResponsesWebSocket {
    let requests = Arc::new(Mutex::new(Vec::new()));
    let captured = Arc::clone(&requests);
    let app = axum::Router::new().route(
        "/v1/responses",
        axum::routing::post(move |axum::Json(body): axum::Json<Value>| {
            let captured = Arc::clone(&captured);
            async move {
                captured.lock().unwrap().push(CapturedRequest { connection: 0, body });
                let item = json!({
                    "id": "msg_mock",
                    "type": "message",
                    "role": "assistant",
                    "status": "completed",
                    "content": [{"type": "output_text", "text": "MOCK_OK", "annotations": []}]
                });
                let events = [
                    json!({"type": "response.created", "response": {"id": "resp_mock", "model": UPSTREAM_MODEL}}),
                    json!({"type": "response.output_item.added", "output_index": 0, "item": {
                        "id": "msg_mock", "type": "message", "role": "assistant", "content": []
                    }}),
                    json!({"type": "response.output_text.delta", "item_id": "msg_mock", "output_index": 0, "content_index": 0, "delta": "MOCK_OK"}),
                    json!({"type": "response.output_item.done", "output_index": 0, "item": item}),
                    json!({"type": "response.completed", "response": {
                        "id": "resp_mock", "model": UPSTREAM_MODEL, "status": "completed",
                        "output": [item],
                        "usage": {"input_tokens": 5, "output_tokens": 2, "total_tokens": 7}
                    }}),
                ];
                let sse = events.iter().map(|event| {
                    format!("event: {}\ndata: {event}\n\n", event["type"].as_str().unwrap())
                }).collect::<String>();
                ([(axum::http::header::CONTENT_TYPE, "text/event-stream")], sse)
            }
        }),
    );
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let task = tokio::spawn(async move {
        axum::serve(listener, app).await.unwrap();
    });
    MockResponsesWebSocket {
        address,
        handshakes: Arc::new(Mutex::new(Vec::new())),
        requests,
        task,
    }
}

async fn run_loopback_codex(
    address: SocketAddr,
    directory: &std::path::Path,
    prompt: &str,
) -> String {
    use std::{
        fs,
        process::{Command, Stdio},
    };

    let home = directory.join("codex-home");
    let tmp = directory.join("tmp");
    fs::create_dir(&home).unwrap();
    fs::create_dir(&tmp).unwrap();
    fs::write(
        home.join("config.toml"),
        format!(
            r#"
model = "{CLIENT_MODEL}"
model_provider = "gateway_mock"
approval_policy = "never"
sandbox_mode = "read-only"
check_for_update_on_startup = false
analytics.enabled = false
feedback.enabled = false
chatgpt_base_url = "http://{address}"
[model_providers.gateway_mock]
name = "Loopback fixture"
base_url = "http://{address}/v1"
env_key = "GATEWAY_MOCK_KEY"
wire_api = "responses"
supports_websockets = true
stream_max_retries = 1
request_max_retries = 0
"#
        ),
    )
    .unwrap();
    let stderr = directory.join("stderr");
    let mut child = Command::new(std::env::var_os("CODEX_BIN").unwrap_or_else(|| "codex".into()))
        .env_clear()
        .env("PATH", std::env::var_os("PATH").unwrap_or_default())
        .env("HOME", directory)
        .env("TMPDIR", tmp)
        .env("CODEX_HOME", &home)
        .env("GATEWAY_MOCK_KEY", CLIENT_KEY)
        .env("ALL_PROXY", "http://127.0.0.1:9")
        .env("NO_PROXY", "127.0.0.1,localhost")
        .current_dir(directory)
        .args([
            "exec",
            "--ephemeral",
            "--skip-git-repo-check",
            "--output-last-message",
            "answer",
            prompt,
        ])
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(fs::File::create(&stderr).unwrap())
        .spawn()
        .expect("install Codex CLI or set CODEX_BIN");
    let status = timeout(Duration::from_secs(90), async {
        loop {
            if let Some(status) = child.try_wait().unwrap() {
                break status;
            }
            tokio::time::sleep(Duration::from_millis(25)).await;
        }
    })
    .await
    .unwrap_or_else(|_| {
        let _ = child.kill();
        let _ = child.wait();
        panic!(
            "loopback Codex test timed out: {}",
            fs::read_to_string(&stderr).unwrap()
        );
    });
    assert!(status.success(), "{}", fs::read_to_string(&stderr).unwrap());
    fs::read_to_string(directory.join("answer")).unwrap()
}

#[tokio::test]
#[ignore = "requires a local Codex CLI; isolated synthetic credentials and loopback mocks only"]
async fn codex_cli_falls_back_to_http_for_unavailable_websocket_routes() {
    for other_websocket_route in [false, true] {
        let upstream = start_http_fallback_upstream().await;
        let gateway = gateway_harness_with_controls(
            &upstream,
            None,
            WebSocketControls {
                channel_supported: false,
                other_websocket_route,
                ..WebSocketControls::default()
            },
        )
        .await;
        let directory = tempfile::tempdir().unwrap();
        let answer = run_loopback_codex(
            gateway.server.address,
            directory.path(),
            "Reply with MOCK_OK only. Do not call tools.",
        )
        .await;
        assert!(answer.contains("MOCK_OK"));
        assert!(
            gateway.upgrade_attempts.load(Ordering::SeqCst) > 0,
            "must attempt WS before falling back"
        );
        assert_eq!(
            upstream.requests().len(),
            1,
            "exactly one HTTP request, no gateway replay"
        );
        assert_eq!(upstream.requests()[0].body["model"], UPSTREAM_MODEL);
        let logs = gateway.logs.events();
        let ws_logs = logs
            .iter()
            .filter(|event| event.request_protocol == RequestProtocol::WebSocket)
            .collect::<Vec<_>>();
        if other_websocket_route {
            assert!(
                !ws_logs.is_empty(),
                "mixed capabilities must exercise the wrapped error path"
            );
            assert!(
                ws_logs
                    .iter()
                    .all(|event| event.response_status_code == Some(426))
            );
        } else {
            assert!(
                ws_logs.is_empty(),
                "rejected upgrade is not a logical request"
            );
        }
        assert!(
            logs.iter()
                .any(|event| event.response_status_code == Some(200))
        );
    }
}

#[tokio::test]
async fn websocket_strips_large_usage_attribution_while_billing_accurately() {
    let mut items = serde_json::Map::new();
    for i in 0..1200 {
        items.insert(
            format!("item_{i:04}"),
            json!({"input_tokens": 100, "output_tokens": 50, "metadata": "a".repeat(80)}),
        );
    }
    let completed = json!({
        "type": "response.completed",
        "response": {
            "id": "resp_ws_attr_1",
            "status": "completed",
            "usage": {
                "input_tokens": 120_000,
                "input_tokens_details": {"cached_tokens": 90_000},
                "output_tokens": 4_500,
                "output_tokens_details": {"reasoning_tokens": 1_200},
                "total_tokens": 124_500,
                "attribution": {"items": items},
            }
        }
    });
    let completed_text = completed.to_string();
    assert!(completed_text.len() > 100 * 1024);

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let task = tokio::spawn(async move {
        let (stream, _) = listener.accept().await.unwrap();
        let mut config = WebSocketConfig::default();
        config.extensions.permessage_deflate = Some(DeflateConfig::default());
        let mut ws = tokio_tungstenite::accept_async_with_config(stream, Some(config))
            .await
            .unwrap();
        let _ = ws.next().await;
        ws.send(Message::Text(
            r#"{"type":"response.created","response":{"id":"resp_ws_attr_1"}}"#.into(),
        ))
        .await
        .unwrap();
        ws.send(Message::Text(completed_text.into())).await.unwrap();
    });
    let upstream = MockResponsesWebSocket {
        address,
        handshakes: Arc::new(Mutex::new(Vec::new())),
        requests: Arc::new(Mutex::new(Vec::new())),
        task,
    };
    let gateway = gateway_harness(&upstream).await;
    let (mut socket, _) = connect_async(websocket_request(
        gateway.server.address,
        CLIENT_KEY,
        "ws-usage-attribution",
    ))
    .await
    .unwrap();
    let events = response_create(&mut socket, None).await;
    close_and_wait(socket).await;

    let terminal = events
        .iter()
        .find(|event| event["type"] == "response.completed")
        .expect("missing response.completed");
    assert_eq!(terminal["response"]["id"], "resp_ws_attr_1");
    assert_eq!(terminal["response"]["usage"]["input_tokens"], 120_000);
    assert_eq!(terminal["response"]["usage"]["output_tokens"], 4_500);
    assert!(terminal["response"]["usage"].get("attribution").is_none());

    let logs = gateway.logs.events();
    assert_eq!(logs.len(), 1);
    let usage = logs[0]
        .billing
        .as_ref()
        .and_then(|billing| billing.usage.as_ref())
        .expect("large websocket usage must be metered");
    assert_eq!(usage.input_tokens, 120_000);
    assert_eq!(usage.cached_input_tokens, 90_000);
    assert_eq!(usage.output_tokens, 4_500);
    assert_eq!(usage.reasoning_tokens, 1_200);
}

#[path = "support/ws_state_recovery.rs"]
mod ws_state_recovery;
