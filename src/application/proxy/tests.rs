use axum::{
    body::Bytes,
    http::{
        HeaderMap, HeaderValue, StatusCode,
        header::{ACCEPT_ENCODING, CONNECTION},
    },
};
use std::{sync::Arc, time::Duration};

use regex::Regex;
use reqwest::header::HeaderName;
use rust_decimal::Decimal;

use super::{
    AttemptedCandidateSlots, PreparedRequestBody,
    request_parsing::{
        forward_request_headers, forward_response_headers, match_session_affinity,
        parse_bearer_token, parse_request,
    },
    response_stream::{response_error_body_is_textual, response_has_no_body},
};
use crate::{
    application::billing::{RequestBillingFactors, calculate_cost, request_billing},
    application::usage::ResponseUsage,
    domain::{
        AdvancedBilling, ApiFormat, ApiOperation, BillingWeekday, CompiledAdvancedBilling,
        LongContextTier, ModelPriceSnapshot, RequestBillingMultiplier, RequestLogOutcome,
        RequestPriceSnapshot, RequestUsage, SessionAffinityKeySource, SessionAffinityRule,
        SessionAffinitySettings, TimeBillingMultiplier,
    },
};
use serde_json::json;

#[tokio::test]
async fn proxy_uses_published_body_limits_for_new_requests() {
    use crate::{
        domain::{RequestLimitsSettings, SystemRuntimeSettings},
        persistence::{ApiKeyRecord, ControlPlaneRecords},
        runtime_config::{RuntimeConfig, compile_control_plane_with_system_settings},
    };
    use axum::{body::Body, http::Request};
    use uuid::Uuid;

    let snapshot = |max_bytes| {
        compile_control_plane_with_system_settings(
            ControlPlaneRecords {
                api_keys: vec![ApiKeyRecord {
                    id: Uuid::from_u128(1),
                    user_id: Uuid::from_u128(2),
                    user_status: "active".into(),
                    secret_value: "test-secret".into(),
                    status: "active".into(),
                    expires_at: None,
                    permissions: vec!["proxy".into()],
                    allowed_group_ids: vec![],
                    allowed_channel_ids: vec![],
                    requests_per_minute: None,
                    max_concurrent_requests: None,
                    quota_limit_amount: None,
                    quota_used_amount: Decimal::ZERO,
                }],
                ..Default::default()
            },
            SystemRuntimeSettings::default()
                .with_request_limits(RequestLimitsSettings::new(max_bytes, 1, 1, 1)),
        )
        .unwrap()
    };
    let runtime = Arc::new(RuntimeConfig::new(snapshot(1024)));
    let proxy = super::ProxyService::new(runtime.clone(), Default::default()).unwrap();
    runtime.replace_snapshot(Arc::new(snapshot(8)));
    for operation in [
        ApiOperation::ChatCompletions,
        ApiOperation::Responses,
        ApiOperation::ImagesGeneration,
        ApiOperation::StandaloneWebSearch,
    ] {
        let request = Request::post("/")
            .header("authorization", "Bearer test-secret")
            .body(Body::from(r#"{"stream":true}"#))
            .unwrap();
        assert_eq!(
            proxy.proxy(operation, request).await.unwrap_err().status,
            StatusCode::PAYLOAD_TOO_LARGE
        );
    }
    for json in [
        "{}".to_owned(),
        json!({"input": "x".repeat(256)}).to_string(),
    ] {
        let encoded = zstd::stream::encode_all(json.as_bytes(), 3).unwrap();
        let limit = encoded.len().max(json.len());
        for (max_bytes, expected) in [
            (limit - 1, StatusCode::PAYLOAD_TOO_LARGE),
            (limit, StatusCode::BAD_REQUEST),
        ] {
            runtime.replace_snapshot(Arc::new(snapshot(max_bytes)));
            let request = Request::post("/v1/responses")
                .header("authorization", "Bearer test-secret")
                .header("content-encoding", "zstd")
                .body(Body::from(encoded.clone()))
                .unwrap();
            let error = proxy
                .proxy(ApiOperation::Responses, request)
                .await
                .unwrap_err();
            assert_eq!(error.status, expected);
        }
    }
}

#[tokio::test]
async fn responses_limits_both_encoded_and_decoded_zstd_request_sizes() {
    use super::request_parsing::{JsonRequestBodyError, read_json_request_body};
    use axum::body::Body;

    let mut headers = HeaderMap::new();
    headers.insert("content-encoding", HeaderValue::from_static("zstd"));
    for json in [
        "{}".to_owned(),
        json!({"input": "x".repeat(256)}).to_string(),
    ] {
        let encoded = zstd::stream::encode_all(json.as_bytes(), 3).unwrap();
        let limit = encoded.len().max(json.len());
        let read = |max_bytes| {
            read_json_request_body(
                ApiOperation::Responses,
                &headers,
                Body::from(encoded.clone()),
                max_bytes,
            )
        };
        assert_eq!(read(limit - 1).await, Err(JsonRequestBodyError::TooLarge));
        assert_eq!(read(limit).await.unwrap().0, json);
    }
}

#[cfg(target_os = "linux")]
#[tokio::test]
async fn response_adapter_errors_end_the_body_stream_on_the_next_poll() {
    use super::{
        CompletionGuard,
        response_stream::{BodyStreamError, timed_upstream_stream},
    };
    use crate::{
        application::response_adapter::{ResponseAdapterConfig, SseResponseAdapter},
        transforms::{SseEventPatchPlan, SseTransformer},
    };
    use ai_gateway_connector_host::Plugin;
    use futures_util::{StreamExt, stream};
    use sha2::{Digest, Sha256};
    use std::{os::unix::fs::PermissionsExt, path::PathBuf, process::Command};

    let root = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
    let target_dir = std::env::current_exe()
        .unwrap()
        .parent()
        .unwrap()
        .to_path_buf();
    let directory = tempfile::tempdir_in(&target_dir).unwrap();
    let path = directory.path().join("stream-fixture.so");
    assert!(
        Command::new("cc")
            .args([
                "-shared",
                "-fPIC",
                "-Wall",
                "-Wextra",
                "-Werror",
                "-DFIXTURE_RESPONSE_ADAPTER",
                "-DFIXTURE_DESCRIPTOR_MODE=6",
            ])
            .arg(root.join("crates/connector-sdk/tests/fixture.c"))
            .arg("-o")
            .arg(&path)
            .status()
            .unwrap()
            .success()
    );
    std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o444)).unwrap();
    let digest: String = Sha256::digest(std::fs::read(&path).unwrap())
        .iter()
        .map(|byte| format!("{byte:02x}"))
        .collect();
    let plugin = Plugin::load(&path, &digest, "fixture").unwrap();
    let sources: Vec<super::response_stream::UpstreamByteStream> = vec![
        stream::iter([Ok(Bytes::from_static(b"data: {\"choices\":[]}\n\n"))]).boxed(),
        stream::empty().boxed(),
        stream::iter([Err(
            Box::new(std::io::Error::other("synthetic")) as BodyStreamError
        )])
        .boxed(),
        stream::pending().boxed(),
    ];
    for upstream in sources {
        let config = ResponseAdapterConfig {
            plugin: Arc::clone(&plugin),
            operation: ApiOperation::Responses,
            mode: ai_gateway_connector_sdk::ResponseMode::Sse,
        };
        let completion = CompletionGuard {
            context: None,
            lease: None,
            _admission: None,
            automatic_disable: None,
        };
        let body = timed_upstream_stream(
            upstream,
            Duration::from_millis(10),
            completion,
            true,
            None,
            Some(SseTransformer::new(SseEventPatchPlan::empty(
                ApiFormat::OpenAiResponses,
            ))),
            Some(SseResponseAdapter::new(
                config,
                200,
                ApiFormat::OpenAiResponses,
            )),
            SseEventPatchPlan::empty(ApiFormat::OpenAiResponses),
            false,
        );
        let mut body = Box::pin(body);
        assert!(body.next().await.unwrap().is_err());
        assert!(body.next().await.is_none());
        assert!(body.next().await.is_none());
    }
}

fn affinity_settings(sources: Vec<SessionAffinityKeySource>) -> SessionAffinitySettings {
    SessionAffinitySettings::new(
        true,
        100,
        Duration::from_secs(60),
        vec![SessionAffinityRule::new(
            Arc::from("test"),
            [1; 32],
            vec![ApiFormat::OpenAiResponses].into(),
            vec![Regex::new("^gpt-.*$").unwrap()].into(),
            sources.into(),
            Some(Regex::new("^session-").unwrap()),
            Duration::from_secs(60),
        )]
        .into(),
    )
}

#[test]
fn rejects_malformed_bearer_values() {
    let mut headers = HeaderMap::new();
    headers.insert(
        "authorization",
        HeaderValue::from_static("Basic client-key"),
    );

    assert!(parse_bearer_token(&headers).is_err());
}

#[test]
fn parses_deepseek_reasoning_effort_and_openai_service_tier_from_chat_requests() {
    let parsed = parse_request(
        ApiOperation::ChatCompletions,
        &PreparedRequestBody::Json(Bytes::from_static(
            br#"{
            "model":"deepseek-v4",
            "reasoning_effort":"MAX",
            "service_tier":"priority"
        }"#,
        )),
        &HeaderMap::new(),
    )
    .unwrap();

    assert_eq!(parsed.log_metadata.reasoning_effort.as_deref(), Some("max"));
    assert_eq!(
        parsed.log_metadata.service_tier.as_deref(),
        Some("priority")
    );
}

#[test]
fn parses_openai_nested_reasoning_effort_before_the_compatible_fallback() {
    let parsed = parse_request(
        ApiOperation::Responses,
        &PreparedRequestBody::Json(Bytes::from_static(
            br#"{
            "model":"gpt-5",
            "reasoning":{"effort":"xhigh"},
            "reasoning_effort":"low",
            "service_tier":"default"
        }"#,
        )),
        &HeaderMap::new(),
    )
    .unwrap();

    assert_eq!(
        parsed.log_metadata.reasoning_effort.as_deref(),
        Some("xhigh")
    );
    assert_eq!(parsed.log_metadata.service_tier.as_deref(), Some("default"));
}

#[test]
fn ignores_unbounded_or_non_string_request_mode_metadata_without_rejecting() {
    let parsed = parse_request(
        ApiOperation::Responses,
        &PreparedRequestBody::Json(Bytes::from_static(
            br#"{
            "model":"gpt-5",
            "reasoning":{"effort":{"unexpected":true}},
            "reasoning_effort":"this-label-is-longer-than-thirty-two-characters",
            "service_tier":42
        }"#,
        )),
        &HeaderMap::new(),
    )
    .unwrap();

    assert_eq!(parsed.log_metadata.reasoning_effort, None);
    assert_eq!(parsed.log_metadata.service_tier, None);
}

#[test]
fn rejects_image_streaming_until_the_protocol_is_supported() {
    let Err(error) = parse_request(
        ApiOperation::ImagesGeneration,
        &PreparedRequestBody::Json(Bytes::from_static(
            br#"{"model":"gpt-image-2","prompt":"test","stream":true}"#,
        )),
        &HeaderMap::new(),
    ) else {
        panic!("streaming Images request should be rejected");
    };

    assert_eq!(error.code, Some("image_streaming_unsupported"));
}

#[test]
fn attempted_candidate_slots_spill_only_after_the_inline_retry_capacity() {
    let mut slots = AttemptedCandidateSlots::new();
    for slot in 0..20 {
        slots.push(slot);
    }
    assert_eq!(slots.as_slice(), (0..20).collect::<Vec<_>>());
}

#[test]
fn extracts_session_affinity_from_ordered_header_and_json_sources() {
    let settings = affinity_settings(vec![
        SessionAffinityKeySource::RequestHeader(HeaderName::from_static("x-session-id")),
        SessionAffinityKeySource::JsonPointer(Arc::from("/id")),
    ]);
    let headers = HeaderMap::new();
    let matched = match_session_affinity(
        &settings,
        ApiFormat::OpenAiResponses,
        "gpt-5",
        &headers,
        br#"{"id":"session-body","model":"gpt-5"}"#,
    );
    assert!(matched.is_some());
}

#[test]
fn ignores_non_scalar_or_overlong_session_affinity_values() {
    let settings = affinity_settings(vec![SessionAffinityKeySource::JsonPointer(Arc::from(
        "/metadata",
    ))]);
    let headers = HeaderMap::new();
    assert!(
        match_session_affinity(
            &settings,
            ApiFormat::OpenAiResponses,
            "gpt-5",
            &headers,
            br#"{"model":"gpt-5","metadata":{"session":"session-object"}}"#,
        )
        .is_none()
    );

    let mut headers = HeaderMap::new();
    headers.insert(
        "x-session-id",
        HeaderValue::from_str(&format!("session-{}", "x".repeat(8200))).unwrap(),
    );
    let header_settings = affinity_settings(vec![SessionAffinityKeySource::RequestHeader(
        HeaderName::from_static("x-session-id"),
    )]);
    assert!(
        match_session_affinity(
            &header_settings,
            ApiFormat::OpenAiResponses,
            "gpt-5",
            &headers,
            br#"{"model":"gpt-5"}"#,
        )
        .is_none()
    );
}

#[test]
fn client_cookie_is_removed_before_explicit_upstream_cookie_authentication() {
    let mut incoming = HeaderMap::new();
    incoming.insert("cookie", HeaderValue::from_static("client-secret"));
    incoming.insert(CONNECTION, HeaderValue::from_static("cookie"));
    let filtered = crate::request_policy::filter_client_headers(
        crate::request_policy::RequestInterface::ResponsesHttp,
        &incoming,
    )
    .unwrap();
    let mut forwarded = forward_request_headers(&filtered);
    assert!(!forwarded.contains_key("cookie"));
    let channel = crate::domain::CompiledChannel::from_capability(
        uuid::Uuid::new_v4(),
        uuid::Uuid::new_v4(),
        crate::domain::ChannelIdentity::for_test(crate::domain::ApiOperation::Responses),
        crate::domain::ConnectorKind::OpenAiCompatible,
        crate::domain::RequestCompression::Default,
        reqwest::Url::parse("https://example.test").unwrap(),
        rust_decimal::Decimal::ONE,
        crate::domain::UpstreamAuth::compile(
            "header",
            Some("Cookie"),
            Some("upstream-session=secret"),
        )
        .unwrap(),
        std::collections::HashSet::new(),
        false,
        false,
        None,
        crate::domain::CompiledChannelUpstreamPolicy::transparent(ApiFormat::OpenAiResponses),
    );
    crate::application::connector::inject_standard_auth(&mut forwarded, &channel).unwrap();
    crate::application::sanitize_outbound_request_headers(&mut forwarded);
    assert_eq!(forwarded["cookie"], "upstream-session=secret");
    assert!(crate::request_policy::connector_header_is_forbidden(
        &HeaderName::from_static("cookie")
    ));
}

#[test]
fn removes_static_and_connection_declared_hop_by_hop_request_headers() {
    let mut headers = HeaderMap::new();
    headers.insert(
        CONNECTION,
        HeaderValue::from_bytes(b"x-internal-hop,\xff").unwrap(),
    );
    headers.insert("x-internal-hop", HeaderValue::from_static("discard"));
    headers.insert(
        "authorization",
        HeaderValue::from_static("Bearer client-key"),
    );
    headers.insert(ACCEPT_ENCODING, HeaderValue::from_static("br"));
    headers.insert("x-request-id", HeaderValue::from_static("keep"));

    let forwarded = forward_request_headers(&headers);
    assert!(forwarded.get(CONNECTION).is_none());
    assert!(forwarded.get("x-internal-hop").is_none());
    assert!(forwarded.get("authorization").is_none());
    assert!(forwarded.get(ACCEPT_ENCODING).is_none());
    assert_eq!(forwarded.get("x-request-id").unwrap(), "keep");
}

#[test]
fn removes_common_proxy_and_cdn_forwarding_metadata_from_requests() {
    let mut headers = HeaderMap::new();
    headers.insert("forwarded", HeaderValue::from_static("discard"));
    headers.insert("x-forwarded-for", HeaderValue::from_static("discard"));
    headers.insert("cf-connecting-ip", HeaderValue::from_static("discard"));
    headers.insert(
        "x-forwarded-custom",
        HeaderValue::from_static("keep-similar-name"),
    );
    headers.insert("x-request-id", HeaderValue::from_static("keep"));

    let forwarded = forward_request_headers(&headers);

    assert!(forwarded.get("forwarded").is_none());
    assert!(forwarded.get("x-forwarded-for").is_none());
    assert!(forwarded.get("cf-connecting-ip").is_none());
    assert_eq!(
        forwarded.get("x-forwarded-custom").unwrap(),
        "keep-similar-name"
    );
    assert_eq!(forwarded.get("x-request-id").unwrap(), "keep");
}

#[test]
fn removes_static_and_connection_declared_hop_by_hop_response_headers() {
    let mut headers = HeaderMap::new();
    headers.insert(CONNECTION, HeaderValue::from_static("x-upstream-hop"));
    headers.insert("x-upstream-hop", HeaderValue::from_static("discard"));
    headers.insert("transfer-encoding", HeaderValue::from_static("chunked"));
    headers.append("set-cookie", HeaderValue::from_static("first=value"));
    headers.append("set-cookie", HeaderValue::from_static("second=value"));

    let forwarded = forward_response_headers(&headers);
    assert!(forwarded.get(CONNECTION).is_none());
    assert!(forwarded.get("x-upstream-hop").is_none());
    assert!(forwarded.get("transfer-encoding").is_none());
    assert_eq!(forwarded.get_all("set-cookie").iter().count(), 2);
}

#[test]
fn identifies_statuses_for_which_axum_will_not_poll_a_body() {
    assert!(response_has_no_body(StatusCode::NO_CONTENT));
    assert!(response_has_no_body(StatusCode::NOT_MODIFIED));
    assert!(response_has_no_body(StatusCode::CONTINUE));
    assert!(!response_has_no_body(StatusCode::OK));
}

#[test]
fn error_body_capture_excludes_binary_media_types() {
    let mut headers = HeaderMap::new();
    assert!(response_error_body_is_textual(&headers));
    headers.insert(
        "content-type",
        HeaderValue::from_static("application/problem+json"),
    );
    assert!(response_error_body_is_textual(&headers));
    headers.insert("content-type", HeaderValue::from_static("IMAGE/PNG"));
    assert!(!response_error_body_is_textual(&headers));
    headers.insert(
        "content-type",
        HeaderValue::from_static("application/octet-stream"),
    );
    assert!(!response_error_body_is_textual(&headers));
}

#[test]
fn bills_cached_input_cache_writes_and_output_from_the_selected_snapshot() {
    let price = RequestPriceSnapshot {
        currency: "USD".into(),
        price_unit_tokens: 1,
        price_effective_at: chrono::Utc::now(),
        input_unit_price: Decimal::ONE,
        cached_input_unit_price: Decimal::new(5, 1),
        cache_write_unit_price: Decimal::new(25, 2),
        output_unit_price: Decimal::from(2_i64),
    };
    let usage = RequestUsage {
        input_tokens: 10,
        cached_input_tokens: 2,
        cache_write_tokens: 1,
        output_tokens: 4,
        reasoning_tokens: 1,
    };
    assert_eq!(calculate_cost(&usage, &price), Decimal::new(1725, 2));

    let snapshot = ModelPriceSnapshot::new(
        "USD".into(),
        1,
        price.price_effective_at,
        price.input_unit_price,
        price.cached_input_unit_price,
        price.cache_write_unit_price,
        price.output_unit_price,
    );
    let billing = request_billing(
        &snapshot,
        &CompiledAdvancedBilling::default(),
        RequestBillingFactors::new(price.price_effective_at, Decimal::ONE, Decimal::ONE),
        Some(ResponseUsage {
            input_tokens: 10,
            cached_input_tokens: 2,
            cache_write_tokens: 1,
            output_tokens: 4,
            reasoning_tokens: 1,
        }),
        2_000,
        Some(500),
        RequestLogOutcome::Succeeded,
    );
    assert_eq!(billing.cost_amount, Some(Decimal::new(1725, 2)));
    assert!(!billing.peak_pricing);
    assert_eq!(
        billing.output_tokens_per_second,
        Some(Decimal::new(26667, 4))
    );

    let missing_ttft = request_billing(
        &snapshot,
        &CompiledAdvancedBilling::default(),
        RequestBillingFactors::new(price.price_effective_at, Decimal::ONE, Decimal::ONE),
        Some(ResponseUsage {
            input_tokens: 10,
            cached_input_tokens: 2,
            cache_write_tokens: 1,
            output_tokens: 4,
            reasoning_tokens: 1,
        }),
        2_000,
        None,
        RequestLogOutcome::Succeeded,
    );
    assert_eq!(missing_ttft.output_tokens_per_second, None);
}

#[test]
fn applies_the_selected_channel_billing_multiplier_to_price_and_cost() {
    let snapshot = ModelPriceSnapshot::new(
        "USD".into(),
        1,
        chrono::Utc::now(),
        Decimal::ONE,
        Decimal::new(5, 1),
        Decimal::new(25, 2),
        Decimal::from(2_i64),
    );
    let billing = request_billing(
        &snapshot,
        &CompiledAdvancedBilling::default(),
        RequestBillingFactors::new(
            snapshot.price_effective_at(),
            Decimal::new(15, 1),
            Decimal::ONE,
        ),
        Some(ResponseUsage {
            input_tokens: 10,
            cached_input_tokens: 2,
            cache_write_tokens: 1,
            output_tokens: 4,
            reasoning_tokens: 1,
        }),
        2_000,
        Some(500),
        RequestLogOutcome::Succeeded,
    );

    assert_eq!(billing.price.input_unit_price, Decimal::new(15, 1));
    assert_eq!(billing.price.cached_input_unit_price, Decimal::new(75, 2));
    assert_eq!(billing.price.cache_write_unit_price, Decimal::new(375, 3));
    assert_eq!(billing.price.output_unit_price, Decimal::from(3_i64));
    assert_eq!(billing.cost_amount, Some(Decimal::new(25875, 3)));
}

#[test]
fn applies_context_tier_then_time_channel_and_request_multipliers() {
    let snapshot = ModelPriceSnapshot::new(
        "USD".into(),
        1,
        chrono::Utc::now(),
        Decimal::ONE,
        Decimal::new(5, 1),
        Decimal::new(25, 2),
        Decimal::from(2_i64),
    );
    let advanced = CompiledAdvancedBilling::compile(AdvancedBilling {
        long_context_tiers: vec![LongContextTier {
            input_tokens_threshold: 10,
            input_unit_price: Decimal::from(3_i64),
            cached_input_unit_price: Decimal::from(2_i64),
            cache_write_unit_price: Decimal::from(4_i64),
            output_unit_price: Some(Decimal::from(5_i64)),
        }],
        request_multipliers: vec![RequestBillingMultiplier {
            json_pointer: "/reasoning/effort".into(),
            value: json!("high"),
            multiplier: Decimal::new(2, 0),
        }],
        time_multipliers: vec![TimeBillingMultiplier {
            label: "peak".into(),
            weekdays: BillingWeekday::ALL.to_vec(),
            start_time: "01:00".into(),
            end_time: "04:00".into(),
            multiplier: Decimal::from(2),
        }],
        ..AdvancedBilling::default()
    })
    .unwrap();
    let billing = request_billing(
        &snapshot,
        &advanced,
        RequestBillingFactors::new(
            "2026-08-17T01:30:00Z".parse().unwrap(),
            Decimal::new(15, 1),
            advanced.request_multiplier(&json!({"reasoning": {"effort": "high"}})),
        ),
        Some(ResponseUsage {
            input_tokens: 10,
            cached_input_tokens: 2,
            cache_write_tokens: 1,
            output_tokens: 4,
            reasoning_tokens: 1,
        }),
        2_000,
        Some(500),
        RequestLogOutcome::Succeeded,
    );

    assert_eq!(billing.price.input_unit_price, Decimal::from(18_i64));
    assert_eq!(billing.price.cached_input_unit_price, Decimal::from(12_i64));
    assert_eq!(billing.price.cache_write_unit_price, Decimal::from(24_i64));
    assert_eq!(billing.price.output_unit_price, Decimal::from(30_i64));
    assert_eq!(billing.cost_amount, Some(Decimal::from(312_i64)));
    assert!(billing.peak_pricing);
}

#[test]
fn discount_time_multiplier_is_not_peak_pricing() {
    let started_at = "2026-08-17T01:30:00Z".parse().unwrap();
    let snapshot = ModelPriceSnapshot::new(
        "USD".into(),
        1,
        started_at,
        Decimal::ONE,
        Decimal::ONE,
        Decimal::ONE,
        Decimal::ONE,
    );
    let advanced = CompiledAdvancedBilling::compile(AdvancedBilling {
        time_multipliers: vec![TimeBillingMultiplier {
            label: "off peak".into(),
            weekdays: BillingWeekday::ALL.to_vec(),
            start_time: "01:00".into(),
            end_time: "04:00".into(),
            multiplier: Decimal::new(5, 1),
        }],
        ..AdvancedBilling::default()
    })
    .unwrap();

    let billing = request_billing(
        &snapshot,
        &advanced,
        RequestBillingFactors::new(started_at, Decimal::ONE, Decimal::ONE),
        None,
        1,
        None,
        RequestLogOutcome::Succeeded,
    );

    assert_eq!(billing.price.input_unit_price, Decimal::new(5, 1));
    assert!(!billing.peak_pricing);
}

#[test]
fn failed_and_cancelled_requests_have_zero_cost_even_with_usage() {
    let started_at = chrono::Utc::now();
    let snapshot = ModelPriceSnapshot::new(
        "USD".into(),
        1,
        started_at,
        Decimal::ONE,
        Decimal::ONE,
        Decimal::ONE,
        Decimal::ONE,
    );
    for outcome in [RequestLogOutcome::Failed, RequestLogOutcome::Cancelled] {
        let billing = request_billing(
            &snapshot,
            &CompiledAdvancedBilling::default(),
            RequestBillingFactors::new(started_at, Decimal::ONE, Decimal::ONE),
            Some(ResponseUsage {
                input_tokens: 10,
                cached_input_tokens: 2,
                cache_write_tokens: 1,
                output_tokens: 4,
                reasoning_tokens: 1,
            }),
            2_000,
            Some(500),
            outcome,
        );

        assert_eq!(billing.cost_amount, Some(Decimal::ZERO));
    }
}
