use std::{
    collections::{BTreeMap, VecDeque},
    sync::{
        Arc, Barrier, Mutex,
        atomic::{AtomicU64, AtomicUsize, Ordering},
    },
    time::Duration,
};

use crate::{
    domain::{
        ApiFormat, ApiOperation, AutomaticDisableSettings, CompiledRuntimeConfig,
        PassiveHealthSettings, RequestProtocol, ScheduledTestingSettings, SessionAffinityRule,
        SessionAffinitySettings, SystemRuntimeSettings, UpstreamTimeoutDefaults,
    },
    persistence::{
        ApiKeyRecord, ChannelGroupRecord, ChannelRecord, ControlPlaneRecords, ModelRuleRecord,
        ModelRuleRouteCandidate, ModelRuleRoutingTier, ProxyRecord,
    },
    runtime_config::{compile_control_plane, compile_control_plane_with_system_settings},
};
use regex::Regex;
use uuid::Uuid;

use super::{
    Clock, Entropy, PassiveHealthPolicy, RoutingRuntime, SelectionResult, SessionAffinityMatch,
};

struct TestClock(AtomicU64);
impl TestClock {
    fn advance(&self, duration: Duration) {
        self.0
            .fetch_add(duration.as_millis() as u64, Ordering::Relaxed);
    }
}
impl Clock for TestClock {
    fn now(&self) -> Duration {
        Duration::from_millis(self.0.load(Ordering::Relaxed))
    }
}
struct Tickets(Mutex<VecDeque<u64>>);
impl Entropy for Tickets {
    fn next_u64(&self) -> u64 {
        self.0.lock().unwrap().pop_front().unwrap_or(0)
    }
}

fn snapshot(groups: &[(i32, &str)], weights: &[i32]) -> (CompiledRuntimeConfig, String) {
    snapshot_with_base(groups, weights, None)
}

fn snapshot_with_base(
    groups: &[(i32, &str)],
    weights: &[i32],
    base_url: Option<&str>,
) -> (CompiledRuntimeConfig, String) {
    snapshot_with_base_and_settings(groups, weights, base_url, SystemRuntimeSettings::default())
}

fn snapshot_with_base_and_settings(
    groups: &[(i32, &str)],
    weights: &[i32],
    base_url: Option<&str>,
    system_settings: SystemRuntimeSettings,
) -> (CompiledRuntimeConfig, String) {
    let (records, secret) =
        records_for_operation(groups, weights, base_url, ApiOperation::ChatCompletions);
    (
        compile_control_plane_with_system_settings(records, system_settings).unwrap(),
        secret,
    )
}

fn records_for_operation(
    groups: &[(i32, &str)],
    weights: &[i32],
    base_url: Option<&str>,
    operation: ApiOperation,
) -> (ControlPlaneRecords, String) {
    assert_eq!(groups.len(), weights.len());
    let group_ids = (0..groups.len())
        .map(|index| Uuid::from_u128(index as u128 + 1))
        .collect::<Vec<_>>();
    let channel_ids = (0..groups.len())
        .map(|index| Uuid::from_u128(index as u128 + 100))
        .collect::<Vec<_>>();
    let secret = "routing-test-key".to_owned();
    let mut routing_tiers = BTreeMap::<(i32, String), Vec<ModelRuleRouteCandidate>>::new();
    for (((_group_id, channel_id), (priority, strategy)), weight) in
        group_ids.iter().zip(&channel_ids).zip(groups).zip(weights)
    {
        routing_tiers
            .entry((*priority, (*strategy).into()))
            .or_default()
            .push(ModelRuleRouteCandidate {
                channel_id: *channel_id,
                upstream_model: "upstream".into(),
                weight: *weight,
            });
    }
    let routing_tiers = routing_tiers
        .into_iter()
        .map(
            |((priority, selection_strategy), candidates)| ModelRuleRoutingTier {
                priority,
                selection_strategy,
                candidates,
            },
        )
        .collect();
    let records = ControlPlaneRecords {
        api_keys: vec![ApiKeyRecord {
            id: Uuid::from_u128(1_000),
            user_id: Uuid::from_u128(1_001),
            user_status: "active".into(),
            user_websocket_enabled: false,
            user_filter_fast_mode: false,
            secret_value: secret.clone(),
            status: "active".into(),
            expires_at: None,
            permissions: vec!["proxy".into()],
            allowed_group_ids: group_ids.clone(),
            allowed_channel_ids: vec![],
            requests_per_minute: None,
            max_concurrent_requests: None,
            quota_limit_amount: None,
            quota_used_amount: Default::default(),
        }],
        groups: group_ids
            .iter()
            .zip(groups)
            .map(|(id, _)| ChannelGroupRecord {
                id: *id,
                name: id.to_string(),
                enabled: true,
            })
            .collect(),
        channels: channel_ids
            .iter()
            .zip(group_ids.iter())
            .map(|(id, group_id)| ChannelRecord {
                credential: None,
                credential_binding_revision: *id,
                id: *id,
                channel_group_id: *group_id,
                logical_channel_id: *id,
                access_id: *id,
                api_operation: operation,
                connector_kind: crate::domain::ConnectorKind::OpenAiCompatible,
                request_compression: crate::domain::RequestCompression::Default,
                access_revision: *id,
                capability_revision: *id,
                name: id.to_string(),
                base_url: base_url
                    .map(ToOwned::to_owned)
                    .unwrap_or_else(|| format!("https://{id}.test")),
                enabled: true,
                auto_disabled: false,
                auto_disable_allowed: false,
                billing_multiplier: rust_decimal::Decimal::ONE,
                proxy_id: None,
                config_template_id: None,
                override_document: serde_json::json!({}),
                connect_timeout_ms: None,
                response_header_timeout_ms: None,
                stream_idle_timeout_ms: None,
                upstream_auth_kind: "none".into(),
                upstream_auth_header_name: None,
                upstream_api_key: None,
                available_models: vec!["upstream".into()],
                test_model: None,
                test_pricing_model_id: None,
            })
            .collect(),
        models: vec![],
        model_rules: vec![ModelRuleRecord {
            id: Uuid::from_u128(1_002),
            client_model: "model".into(),
            api_format: operation.api_format().as_str().into(),
            api_operation: operation,
            model_id: Uuid::from_u128(1_003),
            model_enabled: true,
            model_currency: "USD".into(),
            price_unit_tokens: 1_000_000,
            price_effective_at: chrono::Utc::now(),
            input_unit_price: Default::default(),
            cached_input_unit_price: Default::default(),
            cache_write_unit_price: Default::default(),
            output_unit_price: Default::default(),
            advanced_billing: serde_json::json!({
                "long_context_tiers": [],
                "request_multipliers": [],
            }),
            routing_tiers,
            enabled: true,
        }],
        proxies: vec![],
        templates: vec![],
    };
    (records, secret)
}

#[test]
fn response_operations_gate_each_dispatch_protocol() {
    use crate::domain::{ConnectorKind, RequestProtocol as P};
    for (connector, operation, expected) in [
        (
            ConnectorKind::OpenAiCompatible,
            ApiOperation::Responses,
            [true, true, false],
        ),
        (
            ConnectorKind::OpenAiCompatible,
            ApiOperation::ResponsesWebSocket,
            [false, false, true],
        ),
        (
            ConnectorKind::CodexOauth,
            ApiOperation::Responses,
            [true, true, false],
        ),
        (
            ConnectorKind::CodexOauth,
            ApiOperation::ResponsesWebSocket,
            [false, false, true],
        ),
    ] {
        let (mut records, _) =
            records_for_operation(&[(1, "weighted_random")], &[1], None, operation);
        records.channels[0].connector_kind = connector;
        let config = compile_control_plane(records).unwrap();
        let channel = config.channels().next().unwrap();
        for (protocol, allowed) in [P::NonStream, P::Sse, P::WebSocket]
            .into_iter()
            .zip(expected)
        {
            assert_eq!(
                super::ChannelCapability::for_operation(operation, protocol).permits(channel),
                allowed,
                "{connector:?} {operation:?} {protocol:?}"
            );
        }
    }
}

#[test]
fn codex_responses_selection_respects_the_compiled_protocol_mask() {
    use crate::domain::{CapabilityTransport as T, ConnectorKind, RequestProtocol as P};
    let (mut records, _) = records_for_operation(
        &[(1, "weighted_random")],
        &[1],
        None,
        ApiOperation::Responses,
    );
    records.channels[0].connector_kind = ConnectorKind::CodexOauth;
    let config = compile_control_plane(records).unwrap();
    let configured = config.channels().next().unwrap().as_ref().clone();
    let capability = super::ChannelCapability::for_operation(ApiOperation::Responses, P::NonStream);
    assert!(capability.permits(&configured));
    let explicit = configured.restrict_transports(&[T::HttpSse]);
    assert!(!capability.permits(&explicit));
    assert!(
        super::ChannelCapability::for_operation(ApiOperation::Responses, P::Sse).permits(&explicit)
    );
    assert!(!capability.permits(&explicit.restrict_transports(&[])));
}

fn affinity_system_settings(fingerprint: [u8; 32], ttl: Duration) -> SystemRuntimeSettings {
    SystemRuntimeSettings::new_with_all(
        UpstreamTimeoutDefaults::default(),
        crate::domain::RequestRetrySettings::default(),
        PassiveHealthSettings::default(),
        AutomaticDisableSettings::default(),
        ScheduledTestingSettings::default(),
        SessionAffinitySettings::new(
            true,
            100,
            ttl,
            vec![SessionAffinityRule::new(
                Arc::from("test-affinity"),
                fingerprint,
                vec![ApiFormat::OpenAiChatCompletions].into(),
                vec![Regex::new("^model$").unwrap()].into(),
                Vec::new().into(),
                None,
                ttl,
            )]
            .into(),
        ),
    )
}

fn select(
    runtime: &RoutingRuntime,
    snapshot: &CompiledRuntimeConfig,
    secret: &str,
) -> super::SelectedRoute {
    let key = snapshot.authenticate(secret).unwrap();
    match runtime.select_operation_with_affinity(
        snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        None,
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("fixture must select a route"),
    }
}

fn round_robin_len(runtime: &RoutingRuntime) -> usize {
    runtime
        .inner
        .round_robin
        .iter()
        .map(|shard| shard.lock().unwrap().len())
        .sum()
}

fn same_channel_candidate_snapshot(
    strategy: &str,
    candidates: &[(&str, i32)],
) -> (CompiledRuntimeConfig, String) {
    let (mut records, secret) =
        records_for_operation(&[(0, strategy)], &[1], None, ApiOperation::ChatCompletions);
    let channel_id = records.channels[0].id;
    records.channels[0].available_models = candidates
        .iter()
        .map(|(model, _)| (*model).to_owned())
        .collect();
    records.model_rules[0].routing_tiers[0].candidates = candidates
        .iter()
        .map(|(model, weight)| ModelRuleRouteCandidate {
            channel_id,
            upstream_model: (*model).to_owned(),
            weight: *weight,
        })
        .collect();
    (compile_control_plane(records).unwrap(), secret)
}

#[test]
fn round_robin_tracks_channel_model_candidates_independently() {
    let (snapshot, secret) =
        same_channel_candidate_snapshot("weighted_round_robin", &[("wire-a", 1), ("wire-b", 1)]);
    let runtime = RoutingRuntime::new(PassiveHealthPolicy::default());
    let selected = (0..4)
        .map(|_| {
            select(&runtime, &snapshot, &secret)
                .upstream_model
                .to_string()
        })
        .collect::<Vec<_>>();
    assert_eq!(selected, vec!["wire-a", "wire-b", "wire-a", "wire-b"]);
}

#[test]
fn retry_excludes_only_the_attempted_channel_model_candidate() {
    let (snapshot, secret) =
        same_channel_candidate_snapshot("weighted_random", &[("wire-a", 1), ("wire-b", 1)]);
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::from([0, 0])))),
    );
    let first = select(&runtime, &snapshot, &secret);
    let first_channel = first.channel.id();
    let first_slot = first.candidate_slot;
    let first_model = first.upstream_model.to_string();
    drop(first);
    let key = snapshot.authenticate(&secret).unwrap();
    let SelectionResult::Selected(second) = runtime.select_operation_with_affinity_excluding(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        None,
        &[first_slot],
    ) else {
        panic!("another model on the same channel must remain retryable");
    };
    assert_eq!(second.channel.id(), first_channel);
    assert_ne!(second.upstream_model.as_ref(), first_model);
}

#[test]
fn operation_routing_is_exact_and_never_borrows_a_sibling_pool() {
    let runtime = RoutingRuntime::new(PassiveHealthPolicy::default());

    // A Responses-format channel that configured only `responses` must not
    // serve standalone search.
    let (mut records, secret) = records_for_operation(
        &[(0, "weighted_random")],
        &[1],
        None,
        ApiOperation::Responses,
    );
    records.model_rules[0].api_operation = ApiOperation::Responses;
    let snapshot = compile_control_plane(records).unwrap();
    let key = snapshot.authenticate(&secret).unwrap();
    assert!(
        snapshot
            .operation_rule(ApiOperation::Responses, "model")
            .is_some()
    );
    assert!(
        snapshot
            .operation_rule(ApiOperation::StandaloneWebSearch, "model")
            .is_none()
    );
    assert!(matches!(
        runtime.select_operation_with_affinity(
            &snapshot,
            &key,
            ApiOperation::StandaloneWebSearch,
            crate::domain::RequestProtocol::NonStream,
            "model",
            None,
        ),
        SelectionResult::UnknownOrInaccessibleModel
    ));

    // An Images-format channel that configured only generation must not
    // serve image edits, while generation itself still selects.
    let (mut records, secret) = records_for_operation(
        &[(0, "weighted_random")],
        &[1],
        None,
        ApiOperation::ImagesGeneration,
    );
    records.model_rules[0].api_operation = ApiOperation::ImagesGeneration;
    let snapshot = compile_control_plane(records).unwrap();
    let key = snapshot.authenticate(&secret).unwrap();
    assert!(
        snapshot
            .operation_rule(ApiOperation::ImagesEdit, "model")
            .is_none()
    );
    assert!(matches!(
        runtime.select_operation_with_affinity(
            &snapshot,
            &key,
            ApiOperation::ImagesEdit,
            crate::domain::RequestProtocol::NonStream,
            "model",
            None,
        ),
        SelectionResult::UnknownOrInaccessibleModel
    ));
    assert!(matches!(
        runtime.select_operation_with_affinity(
            &snapshot,
            &key,
            ApiOperation::ImagesGeneration,
            crate::domain::RequestProtocol::NonStream,
            "model",
            None,
        ),
        SelectionResult::Selected(_)
    ));
}

#[test]
fn websocket_preflight_does_not_advance_weights_or_claim_recovery_probes() {
    let (records, secret) = records_for_operation(
        &[(0, "weighted_round_robin")],
        &[1],
        None,
        ApiOperation::ResponsesWebSocket,
    );
    let snapshot = compile_control_plane(records).unwrap();
    let clock = Arc::new(TestClock(AtomicU64::new(0)));
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy {
            connection_failure_threshold: 1,
            cooldown: Duration::from_secs(10),
        },
        clock.clone(),
        Arc::new(Tickets(Mutex::new(VecDeque::new()))),
    );
    let key = snapshot.authenticate(&secret).unwrap();
    assert!(runtime.has_available_websocket_route(&snapshot, &key, |_| true));
    assert!(!runtime.has_available_websocket_route(&snapshot, &key, |_| false));
    assert_eq!(round_robin_len(&runtime), 0);
    assert_eq!(runtime.pressure_snapshot().in_flight_requests, 0);
    let SelectionResult::Selected(mut failed) = runtime.select_operation_with_affinity_excluding(
        &snapshot,
        &key,
        ApiOperation::ResponsesWebSocket,
        RequestProtocol::WebSocket,
        "model",
        None,
        &[],
    ) else {
        panic!("fixture must select a WS channel");
    };
    let channel = Arc::clone(&failed.channel);
    failed.lease.connection_failed();
    drop(failed);
    assert!(!runtime.has_available_websocket_route(&snapshot, &key, |_| true));
    clock.advance(Duration::from_secs(11));
    assert!(runtime.has_available_websocket_route(&snapshot, &key, |_| true));
    assert!(runtime.has_available_websocket_route(&snapshot, &key, |_| true));
    assert!(!runtime.health(&channel).half_open_probe);
    assert_eq!(runtime.health(&channel).in_flight, 0);
    let SelectionResult::Selected(probe) = runtime.select_operation_with_affinity_excluding(
        &snapshot,
        &key,
        ApiOperation::ResponsesWebSocket,
        RequestProtocol::WebSocket,
        "model",
        None,
        &[],
    ) else {
        panic!("recovery probe must be available");
    };
    assert!(!runtime.has_available_websocket_route(&snapshot, &key, |_| true));
    drop(probe);
    assert!(runtime.has_available_websocket_route(&snapshot, &key, |_| true));
}

fn snapshot_with_outbound_policy(
    proxy_url: &str,
    username: &str,
    password: &str,
    no_proxy_hosts: &[&str],
    connect_timeout_ms: Option<i32>,
) -> (CompiledRuntimeConfig, String) {
    let group_id = Uuid::from_u128(1);
    let channel_id = Uuid::from_u128(100);
    let proxy_id = Uuid::from_u128(200);
    let secret = "routing-network-policy-key".to_owned();
    let records = ControlPlaneRecords {
        api_keys: vec![ApiKeyRecord {
            id: Uuid::from_u128(300),
            user_id: Uuid::from_u128(301),
            user_status: "active".into(),
            user_websocket_enabled: false,
            user_filter_fast_mode: false,
            secret_value: secret.clone(),
            status: "active".into(),
            expires_at: None,
            permissions: vec!["proxy".into()],
            allowed_group_ids: vec![group_id],
            allowed_channel_ids: vec![],
            requests_per_minute: None,
            max_concurrent_requests: None,
            quota_limit_amount: None,
            quota_used_amount: Default::default(),
        }],
        groups: vec![ChannelGroupRecord {
            id: group_id,
            name: "group".into(),
            enabled: true,
        }],
        channels: vec![ChannelRecord {
            credential: None,
            credential_binding_revision: channel_id,
            id: channel_id,
            channel_group_id: group_id,
            logical_channel_id: channel_id,
            access_id: channel_id,
            api_operation: ApiOperation::ChatCompletions,
            connector_kind: crate::domain::ConnectorKind::OpenAiCompatible,
            request_compression: crate::domain::RequestCompression::Default,
            access_revision: channel_id,
            capability_revision: channel_id,
            name: "channel".into(),
            base_url: "https://upstream.test".into(),
            enabled: true,
            auto_disabled: false,
            auto_disable_allowed: false,
            billing_multiplier: rust_decimal::Decimal::ONE,
            proxy_id: Some(proxy_id),
            config_template_id: None,
            override_document: serde_json::json!({}),
            connect_timeout_ms,
            response_header_timeout_ms: None,
            stream_idle_timeout_ms: None,
            upstream_auth_kind: "none".into(),
            upstream_auth_header_name: None,
            upstream_api_key: None,
            available_models: vec!["upstream".into()],
            test_model: None,
            test_pricing_model_id: None,
        }],
        models: vec![],
        model_rules: vec![ModelRuleRecord {
            id: Uuid::from_u128(400),
            client_model: "model".into(),
            api_format: "open_ai_chat_completions".into(),
            api_operation: ApiOperation::ChatCompletions,
            model_id: Uuid::from_u128(401),
            model_enabled: true,
            model_currency: "USD".into(),
            price_unit_tokens: 1_000_000,
            price_effective_at: chrono::Utc::now(),
            input_unit_price: Default::default(),
            cached_input_unit_price: Default::default(),
            cache_write_unit_price: Default::default(),
            output_unit_price: Default::default(),
            advanced_billing: serde_json::json!({
                "long_context_tiers": [],
                "request_multipliers": [],
            }),
            routing_tiers: vec![ModelRuleRoutingTier {
                priority: 0,
                selection_strategy: "weighted_random".into(),
                candidates: vec![ModelRuleRouteCandidate {
                    channel_id,
                    upstream_model: "upstream".into(),
                    weight: 1,
                }],
            }],
            enabled: true,
        }],
        proxies: vec![ProxyRecord {
            id: proxy_id,
            name: "egress".into(),
            proxy_url: proxy_url.into(),
            username: Some(username.into()),
            password: Some(password.into()),
            no_proxy_hosts: no_proxy_hosts.iter().map(|host| (*host).into()).collect(),
            enabled: true,
        }],
        templates: vec![],
    };
    (compile_control_plane(records).unwrap(), secret)
}

#[test]
fn priority_then_authorized_tier_selects_lowest_usable_channel() {
    let (snapshot, secret) = snapshot(&[(10, "weighted_random"), (0, "weighted_random")], &[1, 1]);
    let clock = Arc::new(TestClock(AtomicU64::new(0)));
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        clock,
        Arc::new(Tickets(Mutex::new(VecDeque::from([0])))),
    );
    let route = select(&runtime, &snapshot, &secret);
    assert_eq!(route.rule.tiers()[0].priority(), 0);
    assert_eq!(route.channel.id(), route.rule.tiers()[0].channel_ids()[0]);
}

#[test]
fn stateful_transport_can_pin_a_preferred_channel_within_the_active_priority_tier() {
    let websocket_snapshot = |groups: &[(i32, &str)], weights: &[i32]| {
        let (records, secret) =
            records_for_operation(groups, weights, None, ApiOperation::ResponsesWebSocket);
        (compile_control_plane(records).unwrap(), secret)
    };
    let (flat_snapshot, secret) =
        websocket_snapshot(&[(0, "weighted_random"), (0, "weighted_random")], &[1, 1]);
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::from([0])))),
    );
    runtime.reconcile(&flat_snapshot);
    let key = flat_snapshot.authenticate(&secret).unwrap();
    let rule = flat_snapshot
        .operation_rule(ApiOperation::ResponsesWebSocket, "model")
        .unwrap();
    let preferred = rule.tiers()[0].channel_ids()[1];

    let selected = runtime
        .select_preferred_websocket_candidate(
            &flat_snapshot,
            &key,
            "model",
            preferred,
            "upstream",
            None,
            &[],
        )
        .expect("preferred channel should remain eligible");
    assert_eq!(selected.channel.id(), preferred);
    let preferred_slot = selected.candidate_slot;
    drop(selected);

    assert!(
        runtime
            .select_preferred_websocket_candidate(
                &flat_snapshot,
                &key,
                "model",
                preferred,
                "upstream",
                None,
                &[preferred_slot],
            )
            .is_none()
    );

    let (tiered_snapshot, tiered_secret) =
        websocket_snapshot(&[(0, "weighted_random"), (10, "weighted_random")], &[1, 1]);
    runtime.reconcile(&tiered_snapshot);
    let tiered_key = tiered_snapshot.authenticate(&tiered_secret).unwrap();
    let tiered_rule = tiered_snapshot
        .operation_rule(ApiOperation::ResponsesWebSocket, "model")
        .unwrap();
    assert!(
        runtime
            .select_preferred_websocket_candidate(
                &tiered_snapshot,
                &tiered_key,
                "model",
                tiered_rule.tiers()[1].channel_ids()[0],
                "upstream",
                None,
                &[],
            )
            .is_none(),
        "stateful reuse must not bypass a healthier higher-priority tier"
    );
}

#[test]
fn weighted_random_uses_exact_ticket_boundaries() {
    let (snapshot, secret) = snapshot(&[(0, "weighted_random"), (0, "weighted_random")], &[2, 3]);
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::from([0, 1, 2, 3, 4])))),
    );
    let expected = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "model")
        .unwrap()
        .tiers()[0]
        .channel_ids()
        .to_vec();
    let selected = (0..5)
        .map(|_| select(&runtime, &snapshot, &secret).channel.id())
        .collect::<Vec<_>>();
    assert_eq!(
        selected,
        vec![
            expected[0],
            expected[0],
            expected[1],
            expected[1],
            expected[1]
        ]
    );
}

#[test]
fn successful_session_affinity_reuses_the_selected_channel() {
    let fingerprint = [7; 32];
    let ttl = Duration::from_secs(60);
    let (snapshot, secret) = snapshot_with_base_and_settings(
        &[(0, "weighted_random"), (0, "weighted_random")],
        &[1, 1],
        None,
        affinity_system_settings(fingerprint, ttl),
    );
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::from([0, 1])))),
    );
    runtime.reconcile(&snapshot);
    let key = snapshot.authenticate(&secret).unwrap();
    let affinity =
        || SessionAffinityMatch::new(Arc::from("test-affinity"), fingerprint, [9; 32], ttl);

    let mut first = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("first affinity request must select"),
    };
    assert!(!first.session_affinity.as_ref().unwrap().cache_hit());
    let first_channel = first.channel.id();
    first.lease.request_succeeded();
    drop(first);

    let second = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("second affinity request must select"),
    };
    assert!(second.session_affinity.as_ref().unwrap().cache_hit());
    assert_eq!(second.channel.id(), first_channel);
}

#[test]
fn transport_mismatch_neither_erases_nor_rebinds_healthy_affinity() {
    use crate::domain::{ConnectorKind, RequestProtocol as P};
    let plugins = crate::test_plugins::codex_plugins();
    for alternate in [false, true] {
        let fingerprint = [7; 32];
        let ttl = Duration::from_secs(60);
        let (mut records, secret) = records_for_operation(
            &[(0, "weighted_random"), (0, "weighted_random")],
            &[1, 1],
            None,
            ApiOperation::Responses,
        );
        records.channels[0].connector_kind = ConnectorKind::CodexOauth;
        if !alternate {
            records.channels[1].connector_kind = ConnectorKind::CodexOauth;
        }
        let snapshot = crate::runtime_config::compile_control_plane_for_plugins(
            records,
            affinity_system_settings(fingerprint, ttl),
            Some(&plugins),
        )
        .unwrap();
        let runtime = RoutingRuntime::with_seams(
            PassiveHealthPolicy::default(),
            Arc::new(TestClock(AtomicU64::new(0))),
            Arc::new(Tickets(Mutex::new(VecDeque::from([0, 0])))),
        );
        runtime.reconcile(&snapshot);
        let key = snapshot.authenticate(&secret).unwrap();
        let select = |protocol| {
            runtime.select_operation_with_affinity(
                &snapshot,
                &key,
                ApiOperation::Responses,
                protocol,
                "model",
                Some(SessionAffinityMatch::new(
                    Arc::from("test-affinity"),
                    fingerprint,
                    [9; 32],
                    ttl,
                )),
            )
        };
        let SelectionResult::Selected(mut first) = select(P::Sse) else {
            panic!("SSE must select");
        };
        let first_channel = first.channel.id();
        first.lease.request_succeeded();
        drop(first);
        match select(P::NonStream) {
            SelectionResult::Selected(mut other) if alternate => {
                assert_ne!(other.channel.id(), first_channel);
                assert!(!other.session_affinity.as_ref().unwrap().cache_hit());
                other.lease.request_succeeded();
            }
            SelectionResult::NoHealthyChannel { .. } if !alternate => {}
            _ => {
                panic!("nonstream must either select the alternate or reject without dispatch")
            }
        }
        let SelectionResult::Selected(again) = select(P::Sse) else {
            panic!("SSE affinity must remain");
        };
        assert!(again.session_affinity.as_ref().unwrap().cache_hit());
        assert_eq!(again.channel.id(), first_channel);
    }
}

#[test]
fn session_affinity_cache_reports_only_valid_entries_and_supports_manual_clear() {
    let fingerprint = [6; 32];
    let ttl = Duration::from_secs(60);
    let (snapshot, secret) = snapshot_with_base_and_settings(
        &[(0, "weighted_random"), (0, "weighted_random")],
        &[1, 1],
        None,
        affinity_system_settings(fingerprint, ttl),
    );
    let clock = Arc::new(TestClock(AtomicU64::new(0)));
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        clock.clone(),
        Arc::new(Tickets(Mutex::new(VecDeque::from([0, 1])))),
    );
    runtime.reconcile(&snapshot);
    let key = snapshot.authenticate(&secret).unwrap();
    let affinity =
        || SessionAffinityMatch::new(Arc::from("test-affinity"), fingerprint, [8; 32], ttl);

    let mut selected = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("affinity request must select"),
    };
    selected.lease.request_succeeded();
    drop(selected);

    let report = runtime.session_affinity_cache_snapshot();
    assert_eq!(report.total_entries, 1);
    assert_eq!(report.rules[0].name, "test-affinity");
    assert_eq!(report.rules[0].entries, 1);
    assert!(
        runtime
            .clear_session_affinity_cache(Some("missing-rule"))
            .is_none()
    );

    let cleared = runtime
        .clear_session_affinity_cache(Some("TEST-AFFINITY"))
        .unwrap();
    assert_eq!(cleared.cleared_entries, 1);
    assert_eq!(cleared.cache.total_entries, 0);

    let mut selected = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("affinity request must select after clear"),
    };
    selected.lease.request_succeeded();
    drop(selected);
    clock.advance(Duration::from_secs(61));

    let expired = runtime.session_affinity_cache_snapshot();
    assert_eq!(expired.total_entries, 0);
    assert_eq!(expired.rules[0].entries, 0);
}

#[test]
fn failed_affinity_hit_is_removed_before_the_next_selection() {
    let fingerprint = [8; 32];
    let ttl = Duration::from_secs(60);
    let (snapshot, secret) = snapshot_with_base_and_settings(
        &[(0, "weighted_random"), (0, "weighted_random")],
        &[1, 1],
        None,
        affinity_system_settings(fingerprint, ttl),
    );
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::from([0, 1])))),
    );
    runtime.reconcile(&snapshot);
    let key = snapshot.authenticate(&secret).unwrap();
    let affinity =
        || SessionAffinityMatch::new(Arc::from("test-affinity"), fingerprint, [10; 32], ttl);

    let mut first = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("first affinity request must select"),
    };
    let first_channel = first.channel.id();
    first.lease.request_succeeded();
    drop(first);

    let mut hit = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("affinity hit must select"),
    };
    assert!(hit.session_affinity.as_ref().unwrap().cache_hit());
    hit.lease.request_failed();
    drop(hit);

    let next = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("post-failure request must select"),
    };
    assert!(!next.session_affinity.as_ref().unwrap().cache_hit());
    assert_ne!(next.channel.id(), first_channel);
}

#[test]
fn expired_session_affinity_returns_to_weighted_selection() {
    let fingerprint = [11; 32];
    let ttl = Duration::from_secs(60);
    let (snapshot, secret) = snapshot_with_base_and_settings(
        &[(0, "weighted_random"), (0, "weighted_random")],
        &[1, 1],
        None,
        affinity_system_settings(fingerprint, ttl),
    );
    let clock = Arc::new(TestClock(AtomicU64::new(0)));
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        clock.clone(),
        Arc::new(Tickets(Mutex::new(VecDeque::from([0, 1])))),
    );
    runtime.reconcile(&snapshot);
    let key = snapshot.authenticate(&secret).unwrap();
    let affinity =
        || SessionAffinityMatch::new(Arc::from("test-affinity"), fingerprint, [12; 32], ttl);

    let mut first = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("first affinity request must select"),
    };
    let first_channel = first.channel.id();
    first.lease.request_succeeded();
    drop(first);

    clock.advance(Duration::from_secs(61));
    let after_expiry = match runtime.select_operation_with_affinity(
        &snapshot,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        Some(affinity()),
    ) {
        SelectionResult::Selected(route) => route,
        _ => panic!("expired affinity request must select"),
    };
    assert!(!after_expiry.session_affinity.as_ref().unwrap().cache_hit());
    assert_ne!(after_expiry.channel.id(), first_channel);
}

#[test]
fn smooth_weighted_round_robin_has_a_deterministic_sequence() {
    let (snapshot, secret) = snapshot(
        &[(0, "weighted_round_robin"), (0, "weighted_round_robin")],
        &[2, 1],
    );
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::new()))),
    );
    let ids = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "model")
        .unwrap()
        .tiers()[0]
        .channel_ids()
        .to_vec();
    let selected = (0..6)
        .map(|_| select(&runtime, &snapshot, &secret).channel.id())
        .collect::<Vec<_>>();
    assert_eq!(
        selected,
        vec![ids[0], ids[1], ids[0], ids[0], ids[1], ids[0]]
    );
}

#[test]
fn round_robin_state_follows_candidate_identity_when_slots_shift() {
    let (old_records, secret) = records_for_operation(
        &[(1, "weighted_round_robin"), (1, "weighted_round_robin")],
        &[2, 1],
        None,
        ApiOperation::ChatCompletions,
    );
    let old = compile_control_plane(old_records).unwrap();
    let (mut next_records, _) = records_for_operation(
        &[(1, "weighted_round_robin"), (1, "weighted_round_robin")],
        &[2, 1],
        None,
        ApiOperation::ChatCompletions,
    );
    let first_channel_id = next_records.channels[0].id;
    next_records.channels[0]
        .available_models
        .push("earlier-tier-model".into());
    next_records.model_rules[0].routing_tiers.insert(
        0,
        ModelRuleRoutingTier {
            priority: 0,
            selection_strategy: "weighted_round_robin".into(),
            candidates: vec![ModelRuleRouteCandidate {
                channel_id: first_channel_id,
                upstream_model: "earlier-tier-model".into(),
                weight: 1,
            }],
        },
    );
    let next = compile_control_plane(next_records).unwrap();
    let runtime = RoutingRuntime::new(PassiveHealthPolicy::default());
    runtime.reconcile(&next);

    drop(select(&runtime, &old, &secret));

    let next_rule = next
        .operation_rule(ApiOperation::ChatCompletions, "model")
        .unwrap();
    let earlier_candidate_slot = next_rule.tiers()[0].candidates()[0].candidate_slot();
    let expected = next_rule.tiers()[1].channel_ids()[1];
    let key = next.authenticate(&secret).unwrap();
    let SelectionResult::Selected(selected) = runtime.select_operation_with_affinity_excluding(
        &next,
        &key,
        ApiOperation::ChatCompletions,
        RequestProtocol::NonStream,
        "model",
        None,
        &[earlier_candidate_slot],
    ) else {
        panic!("unchanged lower tier must remain selectable");
    };
    assert_eq!(selected.channel.id(), expected);
}

#[test]
fn breaker_cooldown_admits_one_probe_and_headers_recover() {
    let (snapshot, secret) = snapshot(&[(0, "weighted_random")], &[1]);
    let clock = Arc::new(TestClock(AtomicU64::new(0)));
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy {
            connection_failure_threshold: 2,
            cooldown: Duration::from_secs(10),
        },
        clock.clone(),
        Arc::new(Tickets(Mutex::new(VecDeque::new()))),
    );
    let channel = snapshot
        .channel(
            snapshot
                .operation_rule(ApiOperation::ChatCompletions, "model")
                .unwrap()
                .tiers()[0]
                .channel_ids()[0],
        )
        .unwrap();
    let mut first = select(&runtime, &snapshot, &secret);
    first.lease.connection_failed();
    drop(first);
    let mut second = select(&runtime, &snapshot, &secret);
    second.lease.connection_failed();
    drop(second);
    assert!(matches!(
        runtime.select_operation_with_affinity(
            &snapshot,
            &snapshot.authenticate(&secret).unwrap(),
            ApiOperation::ChatCompletions,
            RequestProtocol::NonStream,
            "model",
            None
        ),
        SelectionResult::NoHealthyChannel { .. }
    ));
    clock.advance(Duration::from_secs(10));
    let mut probe = select(&runtime, &snapshot, &secret);
    assert!(matches!(
        runtime.select_operation_with_affinity(
            &snapshot,
            &snapshot.authenticate(&secret).unwrap(),
            ApiOperation::ChatCompletions,
            RequestProtocol::NonStream,
            "model",
            None
        ),
        SelectionResult::NoHealthyChannel { .. }
    ));
    probe.lease.response_headers_received();
    drop(probe);
    let health = runtime.health(&channel);
    assert_eq!(health.consecutive_connection_failures, 0);
    assert!(!health.cooling_down);
}

#[test]
fn half_open_header_timeout_reopens_cooldown_before_release() {
    let (snapshot, secret) = snapshot(&[(0, "weighted_random")], &[1]);
    let clock = Arc::new(TestClock(AtomicU64::new(0)));
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy {
            connection_failure_threshold: 1,
            cooldown: Duration::from_secs(10),
        },
        clock.clone(),
        Arc::new(Tickets(Mutex::new(VecDeque::new()))),
    );
    let mut failed = select(&runtime, &snapshot, &secret);
    failed.lease.connection_failed();
    drop(failed);

    clock.advance(Duration::from_secs(10));
    let mut probe = select(&runtime, &snapshot, &secret);
    probe.lease.probe_failed();
    drop(probe);

    assert!(matches!(
        runtime.select_operation_with_affinity(
            &snapshot,
            &snapshot.authenticate(&secret).unwrap(),
            ApiOperation::ChatCompletions,
            RequestProtocol::NonStream,
            "model",
            None
        ),
        SelectionResult::NoHealthyChannel { .. }
    ));
    clock.advance(Duration::from_secs(10));
    assert!(matches!(
        runtime.select_operation_with_affinity(
            &snapshot,
            &snapshot.authenticate(&secret).unwrap(),
            ApiOperation::ChatCompletions,
            RequestProtocol::NonStream,
            "model",
            None
        ),
        SelectionResult::Selected(_)
    ));
}

#[test]
fn concurrent_cooldown_expiry_admits_exactly_one_half_open_probe() {
    let (snapshot, secret) = snapshot(&[(0, "weighted_random")], &[1]);
    let snapshot = Arc::new(snapshot);
    let clock = Arc::new(TestClock(AtomicU64::new(0)));
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy {
            connection_failure_threshold: 1,
            cooldown: Duration::from_secs(10),
        },
        clock.clone(),
        Arc::new(Tickets(Mutex::new(VecDeque::new()))),
    );
    let mut failed = select(&runtime, &snapshot, &secret);
    failed.lease.connection_failed();
    drop(failed);
    clock.advance(Duration::from_secs(10));

    const WORKERS: usize = 16;
    let start = Arc::new(Barrier::new(WORKERS));
    let finish = Arc::new(Barrier::new(WORKERS));
    let selected = Arc::new(AtomicUsize::new(0));
    std::thread::scope(|scope| {
        for _ in 0..WORKERS {
            let runtime = runtime.clone();
            let snapshot = Arc::clone(&snapshot);
            let start = Arc::clone(&start);
            let finish = Arc::clone(&finish);
            let selected = Arc::clone(&selected);
            let secret = secret.clone();
            scope.spawn(move || {
                let key = snapshot.authenticate(&secret).unwrap();
                start.wait();
                let route = runtime.select_operation_with_affinity(
                    &snapshot,
                    &key,
                    ApiOperation::ChatCompletions,
                    RequestProtocol::NonStream,
                    "model",
                    None,
                );
                if matches!(&route, SelectionResult::Selected(_)) {
                    selected.fetch_add(1, Ordering::SeqCst);
                }
                finish.wait();
                drop(route);
            });
        }
    });
    assert_eq!(selected.load(Ordering::SeqCst), 1);
}

#[test]
fn reconciliation_preserves_connectivity_and_discards_reconfigured_idle_state() {
    let (initial, secret) = snapshot_with_base(
        &[(0, "weighted_random")],
        &[1],
        Some("https://initial.test"),
    );
    let (unchanged, _) = snapshot_with_base(
        &[(0, "weighted_random")],
        &[1],
        Some("https://initial.test"),
    );
    let (reconfigured, _) = snapshot_with_base(
        &[(0, "weighted_random")],
        &[1],
        Some("https://replacement.test"),
    );
    let runtime = RoutingRuntime::new(PassiveHealthPolicy::default());
    let old_channel = initial
        .channel(
            initial
                .operation_rule(ApiOperation::ChatCompletions, "model")
                .unwrap()
                .tiers()[0]
                .channel_ids()[0],
        )
        .unwrap();

    let mut first = select(&runtime, &initial, &secret);
    first.lease.connection_failed();
    drop(first);
    runtime.reconcile(&unchanged);
    assert_eq!(
        runtime.health(&old_channel).consecutive_connection_failures,
        1
    );

    let mut in_flight = select(&runtime, &unchanged, &secret);
    in_flight.lease.connection_failed();
    runtime.reconcile(&reconfigured);
    let replacement = reconfigured
        .channel(
            reconfigured
                .operation_rule(ApiOperation::ChatCompletions, "model")
                .unwrap()
                .tiers()[0]
                .channel_ids()[0],
        )
        .unwrap();
    assert_eq!(
        runtime.health(&replacement).consecutive_connection_failures,
        0
    );
    assert_eq!(runtime.health(&old_channel).in_flight, 1);

    drop(in_flight);
    runtime.reconcile(&reconfigured);
    assert_eq!(
        runtime.health(&old_channel).consecutive_connection_failures,
        0
    );
}

#[test]
fn reconciliation_isolates_in_flight_failures_for_each_outbound_network_policy() {
    let initial_proxy_auth = Uuid::from_u128(1).to_string();
    let replacement_proxy_auth = Uuid::from_u128(2).to_string();
    let (initial, secret) = snapshot_with_outbound_policy(
        "http://proxy.test:8080",
        "user",
        initial_proxy_auth.as_str(),
        &["*.internal.test"],
        None,
    );
    let initial_channel = initial.channel(Uuid::from_u128(100)).unwrap();
    let initial_fingerprint = initial_channel
        .upstream_policy()
        .outbound_network_policy_fingerprint();

    for (proxy_url, username, password, no_proxy_hosts, connect_timeout_ms) in [
        (
            "http://proxy.test:8080",
            "user",
            replacement_proxy_auth.as_str(),
            vec!["*.internal.test"],
            None,
        ),
        (
            "http://replacement-proxy.test:8080",
            "user",
            initial_proxy_auth.as_str(),
            vec!["*.internal.test"],
            None,
        ),
        (
            "http://proxy.test:8080",
            "user",
            initial_proxy_auth.as_str(),
            vec!["*.replacement.internal.test"],
            None,
        ),
        (
            "http://proxy.test:8080",
            "user",
            initial_proxy_auth.as_str(),
            vec!["*.internal.test"],
            Some(500),
        ),
    ] {
        let (replacement, _) = snapshot_with_outbound_policy(
            proxy_url,
            username,
            password,
            &no_proxy_hosts,
            connect_timeout_ms,
        );
        let replacement_channel = replacement.channel(Uuid::from_u128(100)).unwrap();
        assert_ne!(
            initial_fingerprint,
            replacement_channel
                .upstream_policy()
                .outbound_network_policy_fingerprint()
        );

        let runtime = RoutingRuntime::with_seams(
            PassiveHealthPolicy {
                connection_failure_threshold: 1,
                cooldown: Duration::from_secs(10),
            },
            Arc::new(TestClock(AtomicU64::new(0))),
            Arc::new(Tickets(Mutex::new(VecDeque::new()))),
        );
        let mut old = select(&runtime, &initial, &secret);
        runtime.reconcile(&replacement);
        old.lease.connection_failed();

        assert!(runtime.health(&initial_channel).cooling_down);
        assert_eq!(runtime.health(&replacement_channel).in_flight, 0);
        assert_eq!(
            runtime
                .health(&replacement_channel)
                .consecutive_connection_failures,
            0
        );
        assert!(matches!(
            runtime.select_operation_with_affinity(
                &replacement,
                &replacement.authenticate(&secret).unwrap(),
                ApiOperation::ChatCompletions,
                RequestProtocol::NonStream,
                "model",
                None
            ),
            SelectionResult::Selected(_)
        ));
        drop(old);
    }
}

#[test]
fn round_robin_state_is_not_keyed_by_temporary_health_subsets() {
    let (snapshot, secret) = snapshot(
        &[(0, "weighted_round_robin"), (0, "weighted_round_robin")],
        &[1, 1],
    );
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy {
            connection_failure_threshold: 1,
            cooldown: Duration::from_secs(10),
        },
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::new()))),
    );
    let mut first = select(&runtime, &snapshot, &secret);
    first.lease.connection_failed();
    drop(first);
    let second = select(&runtime, &snapshot, &secret);
    drop(second);

    assert_eq!(round_robin_len(&runtime), 1);
}

#[test]
fn reconcile_clears_cursors_and_stale_snapshots_cannot_restore_them() {
    let (old, secret) = snapshot_with_base(
        &[(0, "weighted_round_robin"), (0, "weighted_round_robin")],
        &[1, 1],
        Some("https://old.test"),
    );
    let (next, _) = snapshot_with_base(
        &[(0, "weighted_round_robin"), (0, "weighted_round_robin")],
        &[1, 1],
        Some("https://new.test"),
    );
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::new()))),
    );

    drop(select(&runtime, &old, &secret));
    assert_eq!(round_robin_len(&runtime), 1);

    runtime.reconcile(&next);
    assert_eq!(round_robin_len(&runtime), 0);
    let old_identity = super::ChannelIdentity::from_channel(
        &old.channel(
            old.operation_rule(ApiOperation::ChatCompletions, "model")
                .unwrap()
                .tiers()[0]
                .channel_ids()[0],
        )
        .unwrap(),
    );
    let next_identity = super::ChannelIdentity::from_channel(
        &next
            .channel(
                next.operation_rule(ApiOperation::ChatCompletions, "model")
                    .unwrap()
                    .tiers()[0]
                    .channel_ids()[0],
            )
            .unwrap(),
    );
    assert_ne!(old_identity, next_identity);
    assert!(
        !runtime
            .inner
            .active_channels
            .read()
            .unwrap()
            .as_ref()
            .unwrap()
            .contains(&old_identity)
    );

    // An in-flight request can select from its old snapshot, but that stale
    // connectivity identity must not recreate a retained cursor.
    let stale = select(&runtime, &old, &secret);
    assert_eq!(round_robin_len(&runtime), 0);
    drop(stale);

    drop(select(&runtime, &next, &secret));
    assert_eq!(round_robin_len(&runtime), 1);
}

#[test]
fn stale_weighted_round_robin_tiers_cannot_contaminate_new_weights() {
    let (old, secret) = snapshot(
        &[(0, "weighted_round_robin"), (0, "weighted_round_robin")],
        &[1, 1],
    );
    let (next, _) = snapshot(
        &[(0, "weighted_round_robin"), (0, "weighted_round_robin")],
        &[3, 1],
    );
    let runtime = RoutingRuntime::with_seams(
        PassiveHealthPolicy::default(),
        Arc::new(TestClock(AtomicU64::new(0))),
        Arc::new(Tickets(Mutex::new(VecDeque::new()))),
    );
    runtime.reconcile(&old);
    drop(select(&runtime, &old, &secret));
    runtime.reconcile(&next);

    // An in-flight request may still use the old tier after publication.
    // Its cursor must be keyed by the old candidate weights.
    drop(select(&runtime, &old, &secret));

    let expected = next
        .operation_rule(ApiOperation::ChatCompletions, "model")
        .unwrap()
        .tiers()[0]
        .channel_ids()[0];
    assert_eq!(select(&runtime, &next, &secret).channel.id(), expected);
    assert_eq!(select(&runtime, &next, &secret).channel.id(), expected);
    assert_eq!(round_robin_len(&runtime), 2);
}

#[test]
fn dropping_a_lease_releases_in_flight_without_changing_health() {
    let (snapshot, secret) = snapshot(&[(0, "weighted_random")], &[1]);
    let runtime = RoutingRuntime::new(PassiveHealthPolicy::default());
    let route = select(&runtime, &snapshot, &secret);
    assert_eq!(runtime.health(&route.channel).in_flight, 1);
    let channel = Arc::clone(&route.channel);
    drop(route);
    let health = runtime.health(&channel);
    assert_eq!(health.in_flight, 0);
    assert_eq!(health.consecutive_connection_failures, 0);
}
