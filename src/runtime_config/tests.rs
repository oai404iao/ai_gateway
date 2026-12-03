use std::collections::BTreeMap;

use crate::domain::{ApiOperation, BillingWeekday, TimeBillingMultiplier};
use crate::persistence::{
    ApiKeyRecord, ChannelGroupRecord, ChannelRecord, ConfigTemplateRecord, ControlPlaneRecords,
    ModelRecord, ModelRuleRecord, ModelRuleRouteCandidate, ModelRuleRoutingTier, ProxyRecord,
    RuntimeConfigRecords, SystemPassiveHealthSettingsInput, SystemRequestRetrySettingsInput,
    SystemSessionAffinityKeySourceInput, SystemSessionAffinityRuleInput,
    SystemSessionAffinitySettingsInput, SystemSettingsInput, SystemSettingsRecord,
    SystemUpstreamSettingsInput,
};

use super::*;

#[test]
fn rejects_multiplier_overflow_independently_of_zero_model_prices() {
    let advanced_billing = crate::domain::CompiledAdvancedBilling::compile(AdvancedBilling {
        time_multipliers: vec![TimeBillingMultiplier {
            label: "peak".into(),
            weekdays: BillingWeekday::ALL.to_vec(),
            start_time: "01:00".into(),
            end_time: "04:00".into(),
            multiplier: rust_decimal::Decimal::MAX,
        }],
        ..AdvancedBilling::default()
    })
    .unwrap();

    assert!(
        maximum_effective_billing_multiplier(&advanced_billing, rust_decimal::Decimal::from(2),)
            .is_none()
    );
    assert_eq!(
        rust_decimal::Decimal::ZERO.checked_mul(rust_decimal::Decimal::MAX),
        Some(rust_decimal::Decimal::ZERO)
    );
}

fn route_records(
    first_priority: i32,
    first_strategy: &str,
    second_priority: i32,
    second_strategy: &str,
    direct_duplicate: bool,
) -> ControlPlaneRecords {
    let first_group = Uuid::from_u128(1);
    let second_group = Uuid::from_u128(2);
    let first_channel = Uuid::from_u128(11);
    let second_channel = Uuid::from_u128(12);
    let group = |id| ChannelGroupRecord {
        id,
        name: id.to_string(),
        enabled: true,
    };
    let channel = |id, group_id| ChannelRecord {
        credential: None,
        credential_binding_revision: id,
        id,
        channel_group_id: group_id,
        logical_channel_id: id,
        access_id: id,
        api_operation: ApiOperation::ChatCompletions,
        connector_kind: crate::domain::ConnectorKind::OpenAiCompatible,
        request_compression: crate::domain::RequestCompression::Default,
        access_revision: id,
        capability_revision: id,
        name: id.to_string(),
        base_url: format!("https://{id}.test"),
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
        available_models: vec!["upstream".into(), "upstream-alt".into()],
        test_model: None,
        test_pricing_model_id: None,
    };
    let mut routing_tiers = BTreeMap::<(i32, String), Vec<ModelRuleRouteCandidate>>::new();
    for (_group_id, channel_id, priority, strategy) in [
        (first_group, first_channel, first_priority, first_strategy),
        (
            second_group,
            second_channel,
            second_priority,
            second_strategy,
        ),
    ] {
        routing_tiers
            .entry((priority, strategy.into()))
            .or_default()
            .push(ModelRuleRouteCandidate {
                channel_id,
                upstream_model: "upstream".into(),
                weight: 1,
            });
        if direct_duplicate && channel_id == first_channel {
            routing_tiers
                .get_mut(&(priority, strategy.into()))
                .expect("routing tier exists")
                .push(ModelRuleRouteCandidate {
                    channel_id,
                    upstream_model: "upstream-alt".into(),
                    weight: 1,
                });
        }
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
    ControlPlaneRecords {
        api_keys: vec![],
        groups: vec![group(first_group), group(second_group)],
        channels: vec![
            channel(first_channel, first_group),
            channel(second_channel, second_group),
        ],
        models: vec![],
        model_rules: vec![ModelRuleRecord {
            id: Uuid::from_u128(20),
            client_model: "client".into(),
            api_format: "open_ai_chat_completions".into(),
            api_operation: ApiOperation::ChatCompletions,
            model_id: Uuid::from_u128(21),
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
    }
}

fn set_all_group_target(records: &mut ControlPlaneRecords, group_id: Uuid) {
    let candidates = records
        .channels
        .iter()
        .filter(|channel| channel.channel_group_id == group_id)
        .map(|channel| ModelRuleRouteCandidate {
            channel_id: channel.id,
            upstream_model: "upstream".into(),
            weight: 1,
        })
        .collect();
    records.model_rules[0].routing_tiers = vec![ModelRuleRoutingTier {
        priority: 0,
        selection_strategy: "weighted_random".into(),
        candidates,
    }];
}

fn set_selected_channel_target(rule: &mut ModelRuleRecord, _group_id: Uuid, channel_id: Uuid) {
    rule.routing_tiers = vec![ModelRuleRoutingTier {
        priority: 0,
        selection_strategy: "weighted_random".into(),
        candidates: vec![ModelRuleRouteCandidate {
            channel_id,
            upstream_model: "upstream".into(),
            weight: 1,
        }],
    }];
}

#[test]
fn compiler_rejects_non_usd_model_prices() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    records.model_rules[0].model_currency = "EUR".into();
    assert!(compile_control_plane(records).is_err());
}

#[test]
fn compiler_rejects_crossed_operations_even_within_one_format() {
    for (rule, capability) in [
        (ApiOperation::Responses, ApiOperation::ResponsesWebSocket),
        (ApiOperation::ResponsesWebSocket, ApiOperation::Responses),
        (ApiOperation::ImagesGeneration, ApiOperation::ImagesEdit),
        (ApiOperation::ImagesEdit, ApiOperation::ImagesGeneration),
    ] {
        let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
        records.model_rules[0].api_operation = rule;
        records.model_rules[0].api_format = rule.api_format().as_str().into();
        for channel in &mut records.channels {
            channel.api_operation = capability;
        }
        let error = compile_control_plane(records).unwrap_err();
        assert!(error.to_string().contains("different operation"), "{error}");
    }
}

#[test]
fn compiler_accepts_zstd_only_for_http_responses_capabilities() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    records.channels[0].request_compression = crate::domain::RequestCompression::Zstd;
    let error = compile_control_plane(records).unwrap_err().to_string();
    assert!(error.contains("compression requires HTTP Responses"));

    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    for channel in &mut records.channels {
        channel.api_operation = ApiOperation::Responses;
    }
    records.model_rules[0].api_format = "open_ai_responses".into();
    records.model_rules[0].api_operation = ApiOperation::Responses;
    records.channels[0].request_compression = crate::domain::RequestCompression::Zstd;

    let snapshot = compile_control_plane(records).unwrap();
    let channel = snapshot
        .channel(Uuid::from_u128(11))
        .expect("Responses channel should compile");
    assert_eq!(
        channel.request_compression(),
        crate::domain::RequestCompression::Zstd
    );
}

#[test]
fn compiler_rejects_request_json_transforms_on_standalone_search_channels() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    for channel in &mut records.channels {
        channel.api_operation = ApiOperation::StandaloneWebSearch;
    }
    records.channels[0].override_document = serde_json::json!({
        "version": 1,
        "api_format": "open_ai_responses",
        "request_json": [
            {"op": "add", "path": "/settings/test", "value": true}
        ]
    });
    records.model_rules[0].api_format = "open_ai_responses".into();
    records.model_rules[0].api_operation = ApiOperation::StandaloneWebSearch;

    let error = compile_control_plane(records).unwrap_err();
    assert!(
        error
            .to_string()
            .contains("standalone web search channels do not support request JSON transforms")
    );
}

#[test]
fn compiler_rejects_unsafe_custom_auth_headers() {
    for name in [
        "forwarded",
        "x-forwarded-for",
        "cf-connecting-ip",
        "content-encoding",
        "accept-encoding",
    ] {
        let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
        records.channels[0].upstream_auth_kind = "header".into();
        records.channels[0].upstream_auth_header_name = Some(name.into());
        records.channels[0].upstream_api_key = Some("credential".into());
        let error = compile_control_plane(records).unwrap_err().to_string();
        assert!(error.contains("unsafe upstream auth header name"), "{name}");
    }
}

#[test]
fn compiler_resolves_scheduled_test_pricing_independently_by_id() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    records.channels[0].test_model = Some("upstream".into());
    records.channels[0].test_pricing_model_id = Some(Uuid::new_v4());
    let error = compile_control_plane(records).unwrap_err().to_string();
    assert!(error.contains("pricing model does not exist"));

    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    records.channels[0].test_model = Some("upstream".into());
    let model_id = records.model_rules[0].model_id;
    records.channels[0].test_pricing_model_id = Some(model_id);
    let channel_id = records.channels[0].id;
    records.models.push(ModelRecord {
        id: model_id,
        source_model_id: "independent-pricing-model".into(),
        display_name: "Independent Pricing Model".into(),
        currency: "USD".into(),
        price_unit_tokens: 1_000_000,
        price_effective_at: chrono::Utc::now(),
        input_unit_price: rust_decimal::Decimal::new(10, 2),
        cached_input_unit_price: rust_decimal::Decimal::new(5, 2),
        cache_write_unit_price: rust_decimal::Decimal::new(20, 2),
        output_unit_price: rust_decimal::Decimal::new(30, 2),
        advanced_billing: serde_json::json!({
            "long_context_tiers": [],
            "request_multipliers": [],
        }),
    });

    let snapshot = compile_control_plane(records).unwrap();
    let scheduled = snapshot.scheduled_test_model(channel_id).unwrap();
    assert_eq!(scheduled.id(), model_id);
    assert_eq!(
        scheduled.price_snapshot().output_unit_price(),
        rust_decimal::Decimal::new(30, 2)
    );
}

#[test]
fn compiler_rejects_scheduled_test_models_for_images_channels() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    for channel in &mut records.channels {
        channel.api_operation = ApiOperation::ImagesGeneration;
    }
    records.model_rules[0].api_format = "open_ai_images".into();
    records.model_rules[0].api_operation = ApiOperation::ImagesGeneration;
    records.channels[0].test_model = Some("upstream".into());
    records.channels[0].test_pricing_model_id = Some(records.model_rules[0].model_id);

    let error = compile_control_plane(records).unwrap_err().to_string();

    assert!(error.contains("invalid capability probe configuration"));
}

#[test]
fn bootstrap_rejects_dynamic_toml() {
    let value = "[server]\nhost='x'\nport=1\nshutdown_grace_period_seconds=1\n[database]\nurl='postgres://x'\nmax_connections=1\nconnect_timeout_seconds=1\n[upstream]\nconnect_timeout_seconds=1\nresponse_header_timeout_seconds=2\nstream_idle_timeout_seconds=1\n[runtime_config]\nreload_interval_seconds=1\n[request_logging]\nqueue_capacity=1\n[observability]\nfilter='info'\n[[api_keys]]\nid='bad'";
    assert!(toml::from_str::<AppConfig>(value).is_err());
}

#[test]
fn bootstrap_rejects_removed_server_body_limit() {
    let value = "[server]\nhost='x'\nport=1\nmax_request_body_bytes=1\n[database]\nurl='postgres://x'\nmax_connections=1\nconnect_timeout_seconds=1\n[upstream]\nconnect_timeout_seconds=1\nresponse_header_timeout_seconds=2\nstream_idle_timeout_seconds=1\n[runtime_config]\nreload_interval_seconds=1\n[observability]\nfilter='info'";
    assert!(toml::from_str::<AppConfig>(value).is_err());
}

#[test]
fn bootstrap_defaults_long_running_response_header_timeouts_for_older_toml() {
    let value = "[server]\nhost='x'\nport=1\n[database]\nurl='postgres://x'\nmax_connections=1\nconnect_timeout_seconds=1\n[upstream]\nconnect_timeout_seconds=1\nresponse_header_timeout_seconds=2\nstream_idle_timeout_seconds=1\n[runtime_config]\nreload_interval_seconds=1\n[observability]\nfilter='info'";
    let config = toml::from_str::<AppConfig>(value).unwrap();

    assert_eq!(
        config.upstream.images_response_header_timeout_seconds,
        DEFAULT_IMAGES_RESPONSE_HEADER_TIMEOUT_SECONDS
    );
    assert_eq!(
        config
            .upstream
            .standalone_web_search_response_header_timeout_seconds,
        DEFAULT_STANDALONE_WEB_SEARCH_RESPONSE_HEADER_TIMEOUT_SECONDS
    );
}

#[test]
fn production_example_configuration_parses_and_validates() {
    toml::from_str::<AppConfig>(include_str!("../../config.example.toml"))
        .unwrap()
        .validate()
        .unwrap();
}

#[test]
fn commented_session_affinity_examples_are_usable_responses_rules() {
    #[derive(Deserialize)]
    struct Example {
        session_affinity: SessionAffinityConfig,
    }

    for (path, template) in [
        (
            "config.example.toml",
            include_str!("../../config.example.toml"),
        ),
        (
            "deploy/compose/config.example.toml",
            include_str!("../../deploy/compose/config.example.toml"),
        ),
    ] {
        let example = template
            .lines()
            .map(|line| line.trim_start().strip_prefix('#'))
            .skip_while(|line| {
                line.and_then(|line| line.trim().strip_prefix("[["))
                    .and_then(|header| header.strip_suffix("]]"))
                    .is_none_or(|table| table.trim() != "session_affinity.rules")
            })
            .map_while(|line| line)
            .collect::<Vec<_>>()
            .join("\n");
        let config = toml::from_str::<Example>(&example)
            .unwrap_or_else(|error| panic!("{path}: {error}"))
            .session_affinity;
        validate_session_affinity_config(&config).unwrap_or_else(|error| panic!("{path}: {error}"));
        let [rule] = config.rules.as_slice() else {
            panic!("{path}: expected one example rule");
        };
        assert!(rule.enabled, "{path}");
        assert_eq!(rule.api_formats, ["open_ai_responses"], "{path}");
        let sources = rule
            .key_sources
            .iter()
            .map(|source| match source {
                SystemSessionAffinityKeySourceInput::JsonPointer { pointer } => {
                    ("json_pointer", pointer.as_str())
                }
                SystemSessionAffinityKeySourceInput::RequestHeader { name } => {
                    ("request_header", name.as_str())
                }
            })
            .collect::<Vec<_>>();
        assert_eq!(
            sources,
            [
                ("json_pointer", "/prompt_cache_key"),
                ("json_pointer", "/id"),
                ("request_header", "session-id"),
                ("request_header", "thread-id"),
            ],
            "{path}"
        );
    }
}

#[test]
fn removed_codex_sharing_configuration_is_rejected() {
    let mut document: toml::Value =
        toml::from_str(include_str!("../../config.example.toml")).unwrap();
    document.as_table_mut().unwrap().insert(
        "codex_sharing".into(),
        toml::Value::Table(
            [("enabled".into(), toml::Value::Boolean(true))]
                .into_iter()
                .collect(),
        ),
    );
    assert!(document.try_into::<AppConfig>().is_err());
}

#[test]
fn plugin_directory_does_not_load_code_during_config_parsing() {
    let example = include_str!("../../config.example.toml");
    let mut document: toml::Value = toml::from_str(example).unwrap();
    document["plugins"] = toml::Value::Table(toml::map::Map::from_iter([(
        "directory".into(),
        toml::Value::String("/nonexistent/plugins".into()),
    )]));
    let config = document
        .clone()
        .try_into::<AppConfig>()
        .unwrap()
        .validate()
        .unwrap();
    assert_eq!(
        config.plugins.directory,
        PathBuf::from("/nonexistent/plugins")
    );
    document["plugins"]["directory"] = toml::Value::String("../plugins".into());
    assert!(
        document
            .try_into::<AppConfig>()
            .unwrap()
            .validate()
            .is_err()
    );
}

#[test]
fn container_example_configuration_matches_the_embedded_image_contract() {
    let example = include_str!("../../deploy/compose/config.example.toml");
    let file = toml::from_str::<AppConfig>(example).unwrap();

    #[cfg(not(feature = "embedded-console-ui"))]
    assert!(file.validate().is_err());

    #[cfg(feature = "embedded-console-ui")]
    {
        let config = file.validate().unwrap();
        assert_eq!(config.server.host, "0.0.0.0");
        assert_eq!(
            config.database.url,
            "postgres://ai_gateway@postgres:5432/ai_gateway"
        );
        assert_eq!(
            config.request_logging.spool_directory,
            PathBuf::from("/var/lib/ai-gateway/request-log-spool")
        );
        assert_eq!(
            config.request_limits.image_edit_spool_directory,
            PathBuf::from("/var/lib/ai-gateway/image-edit-spool")
        );
        assert!(config.console.unwrap().ui_enabled);
    }
}

#[test]
fn compiler_uses_database_backed_forwarding_settings() {
    let records = RuntimeConfigRecords {
        plugin_records: Default::default(),
        control_plane: route_records(0, "weighted_random", 1, "weighted_random", false),
        system_settings: SystemSettingsRecord {
            setting_key: FORWARDING_SETTINGS_KEY.into(),
            value: serde_json::to_value(SystemSettingsInput {
                api_hosts: Vec::new(),
                upstream: SystemUpstreamSettingsInput {
                    connect_timeout_seconds: 2,
                    response_header_timeout_seconds: 5,
                    images_response_header_timeout_seconds: 300,
                    standalone_web_search_response_header_timeout_seconds: 300,
                    stream_idle_timeout_seconds: 8,
                },
                request_retry: SystemRequestRetrySettingsInput {
                    enabled: true,
                    max_retries: 3,
                    retryable_status_codes: vec![429, 503],
                },
                passive_health: SystemPassiveHealthSettingsInput {
                    connection_failure_threshold: 4,
                    cooldown_seconds: 45,
                },
                automatic_disable: crate::persistence::SystemAutomaticDisableSettingsInput {
                    enabled: true,
                    error_status_codes: vec![429],
                    error_message_keywords: vec!["quota exceeded".into()],
                },
                scheduled_testing: crate::persistence::SystemScheduledTestingSettingsInput {
                    mode: "failure_only".into(),
                    auto_recover: false,
                    interval_minutes: 7,
                    prompt: "reply '1'".into(),
                },
                session_affinity: Default::default(),
                websocket: Default::default(),
                diagnostics: Default::default(),
            })
            .unwrap(),
            updated_at: chrono::Utc::now(),
        },
    };
    let snapshot = compile_runtime_config_with_plugins(records, &Default::default()).unwrap();
    let settings = snapshot.system_settings();
    assert_eq!(
        settings.upstream_timeouts().connect(),
        std::time::Duration::from_secs(2)
    );
    assert_eq!(
        settings.upstream_timeouts().response_header(),
        std::time::Duration::from_secs(5)
    );
    assert_eq!(
        settings.upstream_timeouts().images_response_header(),
        std::time::Duration::from_secs(300)
    );
    assert_eq!(
        settings
            .upstream_timeouts()
            .standalone_web_search_response_header(),
        std::time::Duration::from_secs(300)
    );
    assert!(settings.request_retry().enabled());
    assert_eq!(settings.request_retry().max_retries(), 3);
    assert_eq!(settings.passive_health().connection_failure_threshold(), 4);
    assert_eq!(
        settings.passive_health().cooldown(),
        std::time::Duration::from_secs(45)
    );
    assert!(settings.automatic_disable().matches_status(429));
    assert_eq!(
        settings.scheduled_testing().mode(),
        ScheduledTestingMode::FailureOnly
    );
    assert!(!settings.scheduled_testing().auto_recover());
    assert_eq!(
        settings.scheduled_testing().interval(),
        std::time::Duration::from_secs(7 * 60)
    );
}

#[test]
fn compiler_prevalidates_session_affinity_rules() {
    let compiled = compile_system_settings_input(&SystemSettingsInput {
        api_hosts: Vec::new(),
        upstream: SystemUpstreamSettingsInput {
            connect_timeout_seconds: 1,
            response_header_timeout_seconds: 2,
            images_response_header_timeout_seconds: 300,
            standalone_web_search_response_header_timeout_seconds: 300,
            stream_idle_timeout_seconds: 3,
        },
        request_retry: Default::default(),
        passive_health: SystemPassiveHealthSettingsInput {
            connection_failure_threshold: 3,
            cooldown_seconds: 30,
        },
        automatic_disable: Default::default(),
        scheduled_testing: Default::default(),
        session_affinity: SystemSessionAffinitySettingsInput {
            enabled: true,
            max_entries: 100,
            default_ttl_seconds: 60,
            rules: vec![SystemSessionAffinityRuleInput {
                name: "codex".into(),
                enabled: true,
                api_formats: vec!["open_ai_responses".into()],
                model_regex: vec!["^gpt-.*$".into()],
                key_sources: vec![
                    SystemSessionAffinityKeySourceInput::JsonPointer {
                        pointer: "/prompt_cache_key".into(),
                    },
                    SystemSessionAffinityKeySourceInput::RequestHeader {
                        name: "session_id".into(),
                    },
                    SystemSessionAffinityKeySourceInput::RequestHeader {
                        name: "thread_id".into(),
                    },
                ],
                value_regex: None,
                ttl_seconds: None,
            }],
        },
        websocket: Default::default(),
        diagnostics: Default::default(),
    })
    .unwrap();

    assert!(compiled.session_affinity().enabled());
    assert_eq!(compiled.session_affinity().max_entries(), 100);
    assert_eq!(compiled.session_affinity().rules().len(), 1);
    assert_eq!(compiled.session_affinity().rules()[0].name(), "codex");
    assert_eq!(
        compiled.session_affinity().rules()[0].ttl(),
        std::time::Duration::from_secs(60)
    );
}

#[test]
fn compiler_rejects_unsafe_session_affinity_sources() {
    let input = SystemSessionAffinitySettingsInput {
        enabled: true,
        max_entries: 100,
        default_ttl_seconds: 60,
        rules: vec![SystemSessionAffinityRuleInput {
            name: "unsafe".into(),
            enabled: true,
            api_formats: vec!["open_ai_responses".into()],
            model_regex: vec![],
            key_sources: vec![SystemSessionAffinityKeySourceInput::RequestHeader {
                name: "Authorization".into(),
            }],
            value_regex: None,
            ttl_seconds: None,
        }],
    };

    assert!(compile_session_affinity_settings(&input).is_err());
}

#[test]
fn compiler_rejects_session_affinity_headers_outside_the_client_allowlist() {
    let input = SystemSessionAffinitySettingsInput {
        enabled: true,
        max_entries: 100,
        default_ttl_seconds: 60,
        rules: vec![SystemSessionAffinityRuleInput {
            name: "unknown-header".into(),
            enabled: true,
            api_formats: vec!["open_ai_responses".into()],
            model_regex: vec![],
            key_sources: vec![SystemSessionAffinityKeySourceInput::RequestHeader {
                name: "x-private-session".into(),
            }],
            value_regex: None,
            ttl_seconds: None,
        }],
    };

    let error = compile_session_affinity_settings(&input)
        .unwrap_err()
        .to_string();
    assert!(error.contains("not allowed by the client request policy"));
}

#[test]
fn compiler_rejects_images_session_affinity_rules() {
    let input = SystemSessionAffinitySettingsInput {
        enabled: true,
        max_entries: 100,
        default_ttl_seconds: 60,
        rules: vec![SystemSessionAffinityRuleInput {
            name: "images".into(),
            enabled: true,
            api_formats: vec!["open_ai_images".into()],
            model_regex: vec![],
            key_sources: vec![SystemSessionAffinityKeySourceInput::RequestHeader {
                name: "x-session-id".into(),
            }],
            value_regex: None,
            ttl_seconds: None,
        }],
    };

    let error = compile_session_affinity_settings(&input)
        .unwrap_err()
        .to_string();

    assert!(error.contains("Images requests do not support session affinity"));
}

#[test]
fn malformed_toml_error_never_retains_or_formats_raw_config() {
    let token = "fake-jwt-key-path-must-never-appear-in-an-error";
    let path = std::env::temp_dir().join(format!("ai-gateway-invalid-{}.toml", Uuid::new_v4()));
    std::fs::write(
        &path,
        format!("[auth]\nsigning_key_path = '{token}'\nnot valid toml"),
    )
    .unwrap();
    let error = match AppConfig::load(&path) {
        Err(error) => error,
        Ok(_) => panic!("malformed TOML unexpectedly parsed"),
    };
    let display = error.to_string();
    let debug = format!("{error:?}");
    std::fs::remove_file(path).unwrap();
    assert!(!display.contains(token));
    assert!(!debug.contains(token));
}

#[test]
fn bootstrap_rejects_zero_shutdown_grace_period() {
    let value = "[server]\nhost='x'\nport=1\nshutdown_grace_period_seconds=0\n[database]\nurl='postgres://x'\nmax_connections=1\nconnect_timeout_seconds=1\n[upstream]\nconnect_timeout_seconds=1\nresponse_header_timeout_seconds=2\nstream_idle_timeout_seconds=1\n[runtime_config]\nreload_interval_seconds=1\n[request_logging]\nqueue_capacity=1\n[observability]\nfilter='info'";
    assert!(
        toml::from_str::<AppConfig>(value)
            .unwrap()
            .validate()
            .is_err()
    );
}

#[test]
fn bootstrap_defaults_stage_two_settings_when_absent() {
    let value = "[server]\nhost='x'\nport=1\n[database]\nurl='postgres://x'\nmax_connections=1\nconnect_timeout_seconds=1\n[upstream]\nconnect_timeout_seconds=1\nresponse_header_timeout_seconds=2\nstream_idle_timeout_seconds=1\n[runtime_config]\nreload_interval_seconds=1\n[observability]\nfilter='info'";
    let config = toml::from_str::<AppConfig>(value)
        .unwrap()
        .validate()
        .unwrap();
    assert_eq!(config.server.shutdown_grace_period_seconds, 60);
    assert_eq!(config.request_logging.queue_capacity, 1_024);
    assert_eq!(config.request_logging.database_max_connections, 4);
    assert_eq!(config.request_logging.ingest_batch_size, 4_096);
    assert_eq!(config.request_logging.projection_batch_size, 2_048);
    assert_eq!(config.request_logging.settlement_batch_size, 4_096);
    assert_eq!(config.request_logging.settlement_interval_milliseconds, 500);
    assert_eq!(
        config.request_logging.spool_directory,
        PathBuf::from("./data/request-log-spool")
    );
    assert_eq!(
        config.request_logging.spool_compaction_threshold_bytes,
        256 * 1_024 * 1_024
    );
    assert_eq!(config.request_logging.metrics_interval_seconds, 0);
    assert_eq!(config.request_logging.spool_max_bytes, 1_073_741_824);
    assert_eq!(config.request_logging.spool_min_free_bytes, 67_108_864);
    assert!(config.request_retry.enabled);
    assert_eq!(config.request_retry.max_retries, 1);
    assert_eq!(config.passive_health.connection_failure_threshold, 3);
    assert_eq!(config.passive_health.cooldown_seconds, 30);
    assert!(!config.automatic_disable.enabled);
    assert!(config.automatic_disable.error_status_codes.is_empty());
    assert!(config.automatic_disable.error_message_keywords.is_empty());
    assert_eq!(config.scheduled_testing.mode, "global");
    assert!(config.scheduled_testing.auto_recover);
    assert_eq!(config.scheduled_testing.interval_minutes, 5);
    assert_eq!(config.scheduled_testing.prompt, "reply '1'");
    assert!(!config.session_affinity.enabled);
    assert_eq!(config.session_affinity.max_entries, 100_000);
    assert_eq!(config.session_affinity.default_ttl_seconds, 3_600);
    assert!(config.session_affinity.rules.is_empty());
    assert_eq!(config.request_limits.proxy_body_bytes, 1_048_576);
    assert_eq!(
        config.request_limits.image_edit_body_bytes,
        64 * 1_024 * 1_024
    );
    assert_eq!(
        config.request_limits.image_edit_file_bytes,
        50 * 1_024 * 1_024
    );
    assert_eq!(config.request_limits.image_edit_memory_bytes, 1_048_576);
    assert_eq!(
        config.request_limits.image_edit_spool_directory,
        PathBuf::from("./data/image-edit-spool")
    );
    assert_eq!(config.request_limits.console_body_bytes, 262_144);
    assert_eq!(config.request_limits.auth_body_bytes, 16_384);
}

#[test]
fn bootstrap_rejects_sub_ten_second_request_log_metrics_heartbeat() {
    let value = "[server]\nhost='x'\nport=1\n[database]\nurl='postgres://x'\nmax_connections=1\nconnect_timeout_seconds=1\n[upstream]\nconnect_timeout_seconds=1\nresponse_header_timeout_seconds=2\nstream_idle_timeout_seconds=1\n[runtime_config]\nreload_interval_seconds=1\n[request_logging]\nmetrics_interval_seconds=9\n[observability]\nfilter='info'";
    assert!(
        toml::from_str::<AppConfig>(value)
            .unwrap()
            .validate()
            .is_err()
    );
}

#[test]
fn bootstrap_rejects_incoherent_spool_capacity() {
    let validate = |max_bytes, compaction_threshold_bytes| {
        let mut config =
            toml::from_str::<AppConfig>(include_str!("../../config.example.toml")).unwrap();
        config.request_logging.spool_max_bytes = max_bytes;
        config.request_logging.spool_compaction_threshold_bytes = compaction_threshold_bytes;
        config.validate()
    };
    let minimum_capacity = 2 * crate::request_log_admission::RESERVATION_BYTES;

    assert!(validate(minimum_capacity - 1, 1).is_err());
    validate(minimum_capacity, 1).unwrap();

    validate(minimum_capacity, minimum_capacity).unwrap();
    assert!(validate(minimum_capacity, minimum_capacity + 1).is_err());
}

#[test]
fn bootstrap_rejects_incoherent_image_edit_body_limits() {
    let invalid_memory = RequestLimitsFileConfig {
        image_edit_body_bytes: 1_024,
        image_edit_file_bytes: 1_024,
        image_edit_memory_bytes: 2_048,
        ..Default::default()
    };
    assert!(RequestLimitsConfig::resolve(invalid_memory).is_err());

    let invalid_file = RequestLimitsFileConfig {
        image_edit_body_bytes: 1_024,
        image_edit_file_bytes: 2_048,
        image_edit_memory_bytes: 1_024,
        ..Default::default()
    };
    assert!(RequestLimitsConfig::resolve(invalid_file).is_err());

    let empty_directory = RequestLimitsFileConfig {
        image_edit_spool_directory: PathBuf::new(),
        ..Default::default()
    };
    assert!(RequestLimitsConfig::resolve(empty_directory).is_err());
}

#[test]
fn bootstrap_preserves_ipv6_console_socket_address() {
    let value = "[server]\nhost='127.0.0.1'\nport=1\nshutdown_grace_period_seconds=1\n[database]\nurl='postgres://x'\nmax_connections=1\nconnect_timeout_seconds=1\n[upstream]\nconnect_timeout_seconds=1\nresponse_header_timeout_seconds=2\nstream_idle_timeout_seconds=1\n[runtime_config]\nreload_interval_seconds=1\n[observability]\nfilter='info'\n[console]\nenabled=true\nhost='::1'\nport=9443\nallowed_origins=['https://console.example.test']\n[auth]\nissuer='ai-gateway'\naudience='ai-gateway-console'\naccess_token_ttl_seconds=900\nrefresh_token_ttl_seconds=3600\nkey_id='test'\nsigning_key_path='/tmp/private.pem'\nverification_key_path='/tmp/public.pem'";
    let config = toml::from_str::<AppConfig>(value)
        .unwrap()
        .validate()
        .unwrap();

    assert_eq!(
        config.console.unwrap().address,
        std::net::SocketAddr::new(std::net::Ipv6Addr::LOCALHOST.into(), 9443)
    );
}

#[test]
fn bootstrap_rejects_zero_request_log_queue_capacity() {
    let value = "[server]\nhost='x'\nport=1\nshutdown_grace_period_seconds=1\n[database]\nurl='postgres://x'\nmax_connections=1\nconnect_timeout_seconds=1\n[upstream]\nconnect_timeout_seconds=1\nresponse_header_timeout_seconds=2\nstream_idle_timeout_seconds=1\n[runtime_config]\nreload_interval_seconds=1\n[request_logging]\nqueue_capacity=0\n[observability]\nfilter='info'";
    assert!(
        toml::from_str::<AppConfig>(value)
            .unwrap()
            .validate()
            .is_err()
    );
}

#[test]
fn database_password_file_is_applied_without_exposing_it_in_toml() {
    let path =
        std::env::temp_dir().join(format!("ai-gateway-database-password-{}", Uuid::new_v4()));
    std::fs::write(&path, "production-secret\r\n").unwrap();
    let config = DatabaseConfig {
        url: "postgres://user@127.0.0.1/database".into(),
        password_file: Some(path.clone()),
        max_connections: 1,
        connect_timeout_seconds: 1,
    };

    validate_database(&config).unwrap();
    config.connect_options().unwrap();
    std::fs::remove_file(path).unwrap();
}

#[test]
fn database_password_file_cannot_compete_with_url_password() {
    let config = DatabaseConfig {
        url: "postgres://user:inline-secret@127.0.0.1/database".into(),
        password_file: Some(PathBuf::from("/run/secrets/database-password")),
        max_connections: 1,
        connect_timeout_seconds: 1,
    };

    assert!(validate_database(&config).is_err());
}

#[test]
fn database_password_file_cannot_compete_with_query_password() {
    let config = DatabaseConfig {
        url: "postgres://user@127.0.0.1/database?password=inline-secret".into(),
        password_file: Some(PathBuf::from("/run/secrets/database-password")),
        max_connections: 1,
        connect_timeout_seconds: 1,
    };

    assert!(validate_database(&config).is_err());
}

#[test]
fn compiler_builds_sorted_priority_tiers() {
    let snapshot = compile_control_plane(route_records(
        10,
        "weighted_random",
        2,
        "weighted_random",
        false,
    ))
    .unwrap();
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert_eq!(rule.tiers().len(), 2);
    assert_eq!(rule.tiers()[0].priority(), 2);
    assert_eq!(rule.tiers()[1].priority(), 10);
}

#[test]
fn compiler_builds_flat_channel_model_candidates_across_priorities() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let channel_a = records.channels[0].id;
    let channel_b = records.channels[1].id;
    records.model_rules[0].client_model = "deepseek".into();
    records.channels[0].available_models = vec!["m_1".into(), "m_2".into(), "m_3".into()];
    records.channels[1].available_models = vec!["m_1".into(), "m_2".into()];
    records.model_rules[0].routing_tiers = vec![
        ModelRuleRoutingTier {
            priority: 0,
            selection_strategy: "weighted_random".into(),
            candidates: vec![ModelRuleRouteCandidate {
                channel_id: channel_a,
                upstream_model: "m_1".into(),
                weight: 1,
            }],
        },
        ModelRuleRoutingTier {
            priority: 1,
            selection_strategy: "weighted_random".into(),
            candidates: vec![
                ModelRuleRouteCandidate {
                    channel_id: channel_b,
                    upstream_model: "m_1".into(),
                    weight: 1,
                },
                ModelRuleRouteCandidate {
                    channel_id: channel_a,
                    upstream_model: "m_2".into(),
                    weight: 2,
                },
                ModelRuleRouteCandidate {
                    channel_id: channel_a,
                    upstream_model: "m_3".into(),
                    weight: 3,
                },
            ],
        },
    ];

    let snapshot = compile_control_plane(records).unwrap();
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "deepseek")
        .unwrap();
    assert_eq!(rule.target_candidate_count(), 4);
    assert_eq!(rule.model_capable_candidate_count(), 4);
    assert_eq!(rule.active_candidate_count(), 4);
    assert_eq!(rule.tiers()[0].priority(), 0);
    assert_eq!(
        rule.tiers()[0].candidates()[0].upstream_model().as_ref(),
        "m_1"
    );
    let fallback = rule.tiers()[1]
        .candidates()
        .iter()
        .map(|candidate| {
            (
                candidate.channel().id(),
                candidate.upstream_model().to_string(),
                candidate.weight(),
            )
        })
        .collect::<Vec<_>>();
    assert_eq!(
        fallback,
        vec![
            (channel_a, "m_2".into(), 2),
            (channel_a, "m_3".into(), 3),
            (channel_b, "m_1".into(), 1),
        ]
    );
}

#[test]
fn compiler_reuses_one_candidate_slot_for_an_exact_pair_across_tiers() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let channel = records.channels[0].id;
    let candidate = ModelRuleRouteCandidate {
        channel_id: channel,
        upstream_model: "upstream".into(),
        weight: 1,
    };
    records.model_rules[0].routing_tiers = vec![
        ModelRuleRoutingTier {
            priority: 0,
            selection_strategy: "weighted_random".into(),
            candidates: vec![candidate.clone()],
        },
        ModelRuleRoutingTier {
            priority: 1,
            selection_strategy: "weighted_random".into(),
            candidates: vec![candidate],
        },
    ];

    let snapshot = compile_control_plane(records).unwrap();
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert_eq!(
        rule.tiers()[0].candidates()[0].candidate_slot(),
        rule.tiers()[1].candidates()[0].candidate_slot()
    );
}

#[test]
fn compiler_keeps_route_weights_isolated_per_model_rule() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let group_id = records.groups[0].id;
    let channel_id = records.channels[0].id;
    set_selected_channel_target(&mut records.model_rules[0], group_id, channel_id);
    records.model_rules[0].routing_tiers[0].candidates[0].weight = 3;

    let mut second_rule = records.model_rules[0].clone();
    second_rule.id = Uuid::from_u128(99);
    second_rule.client_model = "second-client".into();
    second_rule.routing_tiers[0].candidates[0].weight = 9;
    records.model_rules.push(second_rule);

    let snapshot = compile_control_plane(records).unwrap();
    let first = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    let second = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "second-client")
        .unwrap();
    assert_eq!(first.tiers()[0].candidates()[0].weight(), 3);
    assert_eq!(second.tiers()[0].candidates()[0].weight(), 9);
    assert_eq!(
        first.tiers()[0].candidates()[0].channel().id(),
        second.tiers()[0].candidates()[0].channel().id()
    );
}

#[test]
fn compiler_keeps_explicit_route_candidates_exact() {
    let mut all_records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let group_id = all_records.groups[0].id;
    all_records.channels[1].channel_group_id = group_id;

    set_all_group_target(&mut all_records, group_id);
    let all_snapshot = compile_control_plane(all_records).unwrap();
    let all_rule = all_snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert_eq!(all_rule.active_candidate_count(), 2);

    let mut selected_records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let group_id = selected_records.groups[0].id;
    let first_channel = selected_records.channels[0].id;
    selected_records.channels[1].channel_group_id = group_id;
    set_selected_channel_target(
        &mut selected_records.model_rules[0],
        group_id,
        first_channel,
    );
    let selected_snapshot = compile_control_plane(selected_records).unwrap();
    let selected_rule = selected_snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert_eq!(selected_rule.active_candidate_count(), 1);
    assert_eq!(selected_rule.tiers()[0].channel_ids(), &[first_channel]);
}

#[test]
fn compiler_rejects_strategy_mismatch_in_any_priority_tier() {
    assert!(
        compile_control_plane(route_records(
            0,
            "weighted_random",
            0,
            "weighted_round_robin",
            false,
        ))
        .is_err()
    );
}

#[test]
fn disabled_candidates_do_not_hide_a_rule_tier_conflict() {
    let mut records = route_records(0, "weighted_random", 0, "weighted_round_robin", false);
    records.channels[1].enabled = false;
    assert!(compile_control_plane(records).is_err());
}

#[test]
fn compiler_keeps_distinct_models_on_the_same_channel() {
    let snapshot = compile_control_plane(route_records(
        0,
        "weighted_random",
        1,
        "weighted_random",
        true,
    ))
    .unwrap();
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert_eq!(
        rule.tiers()
            .iter()
            .map(|tier| tier.channel_ids().len())
            .sum::<usize>(),
        3
    );
    let first_tier = &rule.tiers()[0];
    assert_eq!(first_tier.candidates().len(), 2);
    assert_eq!(
        first_tier.candidates()[0].channel().id(),
        first_tier.candidates()[1].channel().id()
    );
    assert_ne!(
        first_tier.candidates()[0].upstream_model(),
        first_tier.candidates()[1].upstream_model()
    );
}

#[test]
fn compiler_deduplicates_authorization_profiles_and_precomputes_accessible_routes() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let first_group = records.groups[0].id;
    let second_group = records.groups[1].id;
    let first_channel = records.channels[0].id;
    set_all_group_target(&mut records, first_group);
    let key = |id: u128, secret: &str, groups, channels| ApiKeyRecord {
        id: Uuid::from_u128(id),
        user_id: Uuid::from_u128(id + 100),
        user_status: "active".into(),
        user_websocket_enabled: false,
        user_filter_fast_mode: false,
        secret_value: secret.into(),
        status: "active".into(),
        expires_at: None,
        permissions: vec!["proxy".into(), "models.read".into()],
        allowed_group_ids: groups,
        allowed_channel_ids: channels,
        requests_per_minute: None,
        max_concurrent_requests: None,
        quota_limit_amount: None,
        quota_used_amount: Default::default(),
    };
    records.api_keys = vec![
        key(30, "group-key", vec![first_group], vec![]),
        key(31, "channel-key", vec![], vec![first_channel]),
        key(32, "inaccessible-key", vec![second_group], vec![]),
    ];

    let snapshot = compile_control_plane(records).unwrap();
    let group_key = snapshot.authenticate("group-key").unwrap();
    let channel_key = snapshot.authenticate("channel-key").unwrap();
    let inaccessible_key = snapshot.authenticate("inaccessible-key").unwrap();
    assert!(group_key.shares_authorization_profile(&channel_key));
    assert!(!group_key.shares_authorization_profile(&inaccessible_key));
    assert_ne!(
        group_key.routing_scope_fingerprint(),
        inaccessible_key.routing_scope_fingerprint()
    );
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert!(group_key.permits_route(rule.route_slot()));
    assert!(!inaccessible_key.permits_route(rule.route_slot()));
    assert_eq!(
        snapshot.models_for(&group_key, ApiFormat::OpenAiChatCompletions),
        vec![Arc::from("client")]
    );
    assert!(
        snapshot
            .models_for(&inaccessible_key, ApiFormat::OpenAiChatCompletions)
            .is_empty()
    );
}

#[test]
fn target_scope_keeps_a_disconnected_route_known_without_advertising_it() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let shared_group = records.groups[0].id;
    let incompatible_channel = records.channels[1].id;
    records.channels[1].channel_group_id = shared_group;
    records.channels[0].available_models = vec!["different-upstream".into()];
    records.channels[1].available_models = vec!["different-upstream".into()];
    set_all_group_target(&mut records, shared_group);
    records.api_keys.push(ApiKeyRecord {
        id: Uuid::from_u128(33),
        user_id: Uuid::from_u128(133),
        user_status: "active".into(),
        user_websocket_enabled: false,
        user_filter_fast_mode: false,
        secret_value: "incompatible-channel-key".into(),
        status: "active".into(),
        expires_at: None,
        permissions: vec!["proxy".into(), "models.read".into()],
        allowed_group_ids: vec![],
        allowed_channel_ids: vec![incompatible_channel],
        requests_per_minute: None,
        max_concurrent_requests: None,
        quota_limit_amount: None,
        quota_used_amount: Default::default(),
    });

    let snapshot = compile_control_plane(records).unwrap();
    let key = snapshot.authenticate("incompatible-channel-key").unwrap();
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert!(key.permits_route(rule.route_slot()));
    assert!(
        snapshot
            .models_for(&key, ApiFormat::OpenAiChatCompletions)
            .is_empty()
    );
    assert!(matches!(
        crate::routing::RoutingRuntime::new(Default::default()).select_operation_with_affinity(
            &snapshot,
            &key,
            ApiOperation::ChatCompletions,
            crate::domain::RequestProtocol::NonStream,
            "client",
            None
        ),
        crate::routing::SelectionResult::NoHealthyChannel { .. }
    ));
}

#[test]
fn incompatible_scope_does_not_reveal_a_rule_with_other_capable_targets() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let shared_group = records.groups[0].id;
    let incompatible_channel = records.channels[1].id;
    records.channels[1].channel_group_id = shared_group;
    records.channels[0].available_models = vec!["upstream".into()];
    records.channels[1].available_models = vec!["different-upstream".into()];
    set_all_group_target(&mut records, shared_group);
    records.api_keys.push(ApiKeyRecord {
        id: Uuid::from_u128(34),
        user_id: Uuid::from_u128(134),
        user_status: "active".into(),
        user_websocket_enabled: false,
        user_filter_fast_mode: false,
        secret_value: "incompatible-only-key".into(),
        status: "active".into(),
        expires_at: None,
        permissions: vec!["proxy".into(), "models.read".into()],
        allowed_group_ids: vec![],
        allowed_channel_ids: vec![incompatible_channel],
        requests_per_minute: None,
        max_concurrent_requests: None,
        quota_limit_amount: None,
        quota_used_amount: Default::default(),
    });

    let snapshot = compile_control_plane(records).unwrap();
    let key = snapshot.authenticate("incompatible-only-key").unwrap();
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert!(!key.permits_route(rule.route_slot()));
    assert!(
        snapshot
            .models_for(&key, ApiFormat::OpenAiChatCompletions)
            .is_empty()
    );
    assert!(matches!(
        crate::routing::RoutingRuntime::new(Default::default()).select_operation_with_affinity(
            &snapshot,
            &key,
            ApiOperation::ChatCompletions,
            crate::domain::RequestProtocol::NonStream,
            "client",
            None
        ),
        crate::routing::SelectionResult::UnknownOrInaccessibleModel
    ));
}

#[test]
fn route_candidates_select_an_upstream_model_per_channel() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let shared_group = records.groups[0].id;
    let first_channel = records.channels[0].id;
    let second_channel = records.channels[1].id;
    records.channels[1].channel_group_id = shared_group;
    records.channels[0].available_models = vec!["upstream-a".into()];
    records.channels[1].available_models = vec!["upstream-b".into()];
    records.model_rules[0].client_model = "client-a".into();
    records.model_rules[0].routing_tiers = vec![ModelRuleRoutingTier {
        priority: 0,
        selection_strategy: "weighted_random".into(),
        candidates: vec![ModelRuleRouteCandidate {
            channel_id: first_channel,
            upstream_model: "upstream-a".into(),
            weight: 1,
        }],
    }];
    records.model_rules.push(ModelRuleRecord {
        id: Uuid::from_u128(22),
        client_model: "client-b".into(),
        api_format: "open_ai_chat_completions".into(),
        api_operation: ApiOperation::ChatCompletions,
        model_id: Uuid::from_u128(23),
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
                channel_id: second_channel,
                upstream_model: "upstream-b".into(),
                weight: 1,
            }],
        }],
        enabled: true,
    });

    let snapshot = compile_control_plane(records).unwrap();
    assert_eq!(
        snapshot
            .operation_rule(ApiOperation::ChatCompletions, "client-a")
            .unwrap()
            .tiers()[0]
            .channel_ids(),
        &[first_channel]
    );
    assert_eq!(
        snapshot
            .operation_rule(ApiOperation::ChatCompletions, "client-b")
            .unwrap()
            .tiers()[0]
            .channel_ids(),
        &[second_channel]
    );
}

#[test]
fn compiler_keeps_disabled_model_capable_channels_as_unavailable() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let group_id = records.groups[0].id;
    let channel_id = records.channels[0].id;
    records.channels[0].enabled = false;
    set_all_group_target(&mut records, group_id);

    let snapshot = compile_control_plane(records).unwrap();
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert!(rule.tiers().is_empty());
    assert_eq!(rule.unavailable_candidates().len(), 1);
    assert_eq!(rule.unavailable_candidates()[0].channel_id(), channel_id);
}

#[test]
fn compiler_keeps_model_incompatible_direct_channel_as_a_disconnected_target() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    let channel_id = records.channels[0].id;
    let group_id = records.channels[0].channel_group_id;
    records.channels[0].available_models = vec!["different-upstream".into()];
    set_selected_channel_target(&mut records.model_rules[0], group_id, channel_id);

    let snapshot = compile_control_plane(records).unwrap();
    let rule = snapshot
        .operation_rule(ApiOperation::ChatCompletions, "client")
        .unwrap();
    assert_eq!(rule.target_candidate_count(), 1);
    assert_eq!(rule.model_capable_candidate_count(), 0);
    assert_eq!(rule.active_candidate_count(), 0);
    assert!(rule.tiers().is_empty());
    assert!(rule.unavailable_candidates().is_empty());
}

#[test]
fn compiler_rejects_nonempty_channel_documents_even_when_disabled() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    records.channels[0].enabled = false;
    records.channels[0].override_document = serde_json::json!({
        "headers": {"Authorization": "must-not-be-accepted"}
    });

    assert!(compile_control_plane(records).is_err());
}

#[test]
fn models_listing_unions_operations_of_one_format_without_duplicates() {
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    for channel in &mut records.channels {
        channel.api_operation = ApiOperation::ImagesGeneration;
    }
    records.model_rules[0].api_format = "open_ai_images".into();
    records.model_rules[0].api_operation = ApiOperation::ImagesGeneration;
    let mut edit = records.model_rules[0].clone();
    edit.id = Uuid::from_u128(30);
    edit.api_operation = ApiOperation::ImagesEdit;
    for candidate in edit
        .routing_tiers
        .iter_mut()
        .flat_map(|tier| &mut tier.candidates)
    {
        let mut channel = records
            .channels
            .iter()
            .find(|channel| channel.id == candidate.channel_id)
            .unwrap()
            .clone();
        channel.id = Uuid::new_v4();
        channel.capability_revision = Uuid::new_v4();
        channel.api_operation = ApiOperation::ImagesEdit;
        candidate.channel_id = channel.id;
        records.channels.push(channel);
    }
    records.model_rules.push(edit);
    records.api_keys.push(ApiKeyRecord {
        id: Uuid::from_u128(40),
        user_id: Uuid::from_u128(140),
        user_status: "active".into(),
        user_websocket_enabled: false,
        user_filter_fast_mode: false,
        secret_value: "images-key".into(),
        status: "active".into(),
        expires_at: None,
        permissions: vec!["proxy".into(), "models.read".into()],
        allowed_group_ids: records.groups.iter().map(|group| group.id).collect(),
        allowed_channel_ids: vec![],
        requests_per_minute: None,
        max_concurrent_requests: None,
        quota_limit_amount: None,
        quota_used_amount: Default::default(),
    });

    let snapshot = compile_control_plane(records).unwrap();
    let key = snapshot.authenticate("images-key").unwrap();
    assert!(
        snapshot
            .operation_rule(ApiOperation::ImagesGeneration, "client")
            .is_some()
    );
    assert!(
        snapshot
            .operation_rule(ApiOperation::ImagesEdit, "client")
            .is_some()
    );
    assert_eq!(
        snapshot.models_for(&key, ApiFormat::OpenAiImages),
        vec![Arc::from("client")]
    );
}

fn proxy(id: Uuid, url: &str, enabled: bool) -> ProxyRecord {
    ProxyRecord {
        id,
        name: "egress".into(),
        proxy_url: url.into(),
        username: Some("proxy-user".into()),
        password: Some("proxy-password".into()),
        no_proxy_hosts: vec!["internal.test".into()],
        enabled,
    }
}

fn template(id: Uuid, format: &str, enabled: bool) -> ConfigTemplateRecord {
    ConfigTemplateRecord {
        id,
        name: "defaults".into(),
        description: None,
        document: serde_json::json!({
            "version": 1,
            "api_format": format,
            "request_headers": {"set": {"x-template": "template-default"}}
        }),
        enabled,
    }
}

#[test]
fn compiler_validates_proxy_schemes_no_proxy_hosts_and_never_leaks_credentials() {
    for scheme in ["http", "https", "socks5", "socks5h"] {
        let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
        let id = Uuid::new_v4();
        records.proxies = vec![proxy(id, &format!("{scheme}://proxy.test:1080"), true)];
        records.channels[0].proxy_id = Some(id);
        assert!(
            compile_control_plane(records).is_ok(),
            "{scheme} should compile"
        );
    }

    for scheme in ["socks4", "socks4a"] {
        let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
        let id = Uuid::new_v4();
        records.proxies = vec![ProxyRecord {
            username: None,
            password: None,
            ..proxy(id, &format!("{scheme}://proxy.test:1080"), true)
        }];
        records.channels[0].proxy_id = Some(id);
        assert!(
            compile_control_plane(records).is_ok(),
            "{scheme} without credentials should compile"
        );
    }

    let mut invalid_scheme = route_records(0, "weighted_random", 1, "weighted_random", false);
    let id = Uuid::new_v4();
    invalid_scheme.proxies = vec![proxy(id, "ftp://proxy.test", true)];
    invalid_scheme.channels[0].proxy_id = Some(id);
    let error = compile_control_plane(invalid_scheme)
        .unwrap_err()
        .to_string();
    assert!(!error.contains("proxy-password"));
    assert!(!error.contains("proxy-user"));

    for hosts in [
        vec![" ".into()],
        vec!["same.test".into(), "same.test".into()],
    ] {
        let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
        records.proxies = vec![ProxyRecord {
            no_proxy_hosts: hosts,
            ..proxy(Uuid::new_v4(), "https://proxy.test", true)
        }];
        assert!(compile_control_plane(records).is_err());
    }
}

#[test]
fn compiler_rejects_invalid_socks_credentials_without_leaking_them() {
    const USERNAME: &str = "socks-credential-username-sentinel";
    const PASSWORD: &str = "socks-credential-password-sentinel";

    let compile_proxy = |scheme: &str, username: Option<String>, password: Option<String>| {
        let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
        records.proxies = vec![ProxyRecord {
            username,
            password,
            ..proxy(Uuid::new_v4(), &format!("{scheme}://proxy.test:1080"), true)
        }];
        compile_control_plane(records)
    };

    for scheme in ["socks4", "socks4a"] {
        for (username, password) in [
            (Some(USERNAME.to_owned()), None),
            (None, Some(PASSWORD.to_owned())),
            (Some(USERNAME.to_owned()), Some(PASSWORD.to_owned())),
        ] {
            let error = compile_proxy(scheme, username, password).unwrap_err();
            let rendered = format!("{error:?} {error}");
            assert!(!rendered.contains(USERNAME));
            assert!(!rendered.contains(PASSWORD));
        }
    }

    for scheme in ["socks5", "socks5h"] {
        assert!(compile_proxy(scheme, None, None).is_ok());
        assert!(compile_proxy(scheme, Some("u".repeat(255)), Some("p".repeat(255)),).is_ok());

        for (username, password) in [
            (Some(USERNAME.to_owned()), None),
            (None, Some(PASSWORD.to_owned())),
            (Some("é".repeat(128)), Some(PASSWORD.to_owned())),
            (Some(USERNAME.to_owned()), Some("é".repeat(128))),
        ] {
            let error = compile_proxy(scheme, username, password).unwrap_err();
            let rendered = format!("{error:?} {error}");
            assert!(!rendered.contains(USERNAME));
            assert!(!rendered.contains(PASSWORD));
        }
    }
}

#[test]
fn compiler_validates_channel_resources_timeouts_and_template_composition() {
    let proxy_id = Uuid::new_v4();
    let template_id = Uuid::new_v4();
    let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
    records.proxies = vec![proxy(proxy_id, "https://proxy.test", true)];
    records.templates = vec![template(template_id, "open_ai_chat_completions", true)];
    records.channels[0].proxy_id = Some(proxy_id);
    records.channels[0].config_template_id = Some(template_id);
    records.channels[0].override_document = serde_json::json!({
        "version": 1,
        "api_format": "open_ai_chat_completions",
        "request_headers": {"set": {"x-channel": "channel-override"}}
    });
    records.channels[0].connect_timeout_ms = Some(10);
    records.channels[0].response_header_timeout_ms = Some(20);
    records.channels[0].stream_idle_timeout_ms = Some(30);
    let channel_id = records.channels[0].id;

    let snapshot = compile_control_plane(records).unwrap();
    let channel = snapshot.channel(channel_id).unwrap();
    let policy = channel.upstream_policy();
    assert_eq!(policy.proxy().unwrap().id(), proxy_id);
    assert_eq!(policy.template().unwrap().id(), template_id);
    assert_eq!(
        policy.timeouts().connect(),
        Some(std::time::Duration::from_millis(10))
    );
    assert_eq!(
        policy.timeouts().response_header(),
        Some(std::time::Duration::from_millis(20))
    );
    assert_eq!(
        policy.timeouts().stream_idle(),
        Some(std::time::Duration::from_millis(30))
    );
    assert_eq!(
        policy
            .effective_transforms()
            .request_headers()
            .operations()
            .len(),
        2
    );

    let invalid_records = [
        (Some(Uuid::new_v4()), None, None, None),
        (Some(proxy_id), None, None, Some(false)),
        (None, Some(Uuid::new_v4()), None, None),
        (None, Some(template_id), None, Some(false)),
        (None, Some(template_id), Some(0), None),
    ];
    for (missing_proxy, template_reference, timeout, disabled) in invalid_records {
        let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
        let proxy_enabled = disabled.unwrap_or(true);
        records.proxies = vec![proxy(proxy_id, "https://proxy.test", proxy_enabled)];
        records.templates = vec![template(
            template_id,
            "open_ai_responses",
            disabled.unwrap_or(true),
        )];
        records.channels[0].proxy_id = missing_proxy;
        records.channels[0].config_template_id = template_reference;
        records.channels[0].connect_timeout_ms = timeout;
        let error = compile_control_plane(records).unwrap_err().to_string();
        assert!(!error.contains("proxy-password"));
        assert!(!error.contains("template-default"));
    }
}

#[test]
fn compiler_validates_disabled_resources_without_leaking_record_values() {
    let url_user = "sentinel-proxy-url-user";
    let url_password = "sentinel-proxy-url-password";
    let document_value = "sentinel-disabled-template-value";

    let mut invalid_proxy = route_records(0, "weighted_random", 1, "weighted_random", false);
    invalid_proxy.proxies = vec![proxy(
        Uuid::new_v4(),
        &format!("https://{url_user}:{url_password}@proxy.test"),
        false,
    )];
    let proxy_error = compile_control_plane(invalid_proxy).unwrap_err();
    let proxy_rendered = format!("{proxy_error:?} {proxy_error}");
    assert!(!proxy_rendered.contains(url_user));
    assert!(!proxy_rendered.contains(url_password));

    let mut invalid_template = route_records(0, "weighted_random", 1, "weighted_random", false);
    invalid_template.templates = vec![ConfigTemplateRecord {
        document: serde_json::json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "unknown": document_value
        }),
        ..template(Uuid::new_v4(), "open_ai_chat_completions", false)
    }];
    let template_error = compile_control_plane(invalid_template).unwrap_err();
    let template_rendered = format!("{template_error:?} {template_error}");
    assert!(!template_rendered.contains(document_value));
}

#[test]
fn compiler_validates_resources_referenced_by_disabled_and_auto_disabled_channels() {
    let cases = [
        (
            false,
            false,
            None,
            None,
            Some(Uuid::new_v4()),
            None,
            "missing proxy",
        ),
        (
            true,
            true,
            Some(false),
            None,
            Some(Uuid::new_v4()),
            None,
            "disabled proxy",
        ),
        (
            false,
            false,
            None,
            None,
            None,
            Some(Uuid::new_v4()),
            "missing template",
        ),
        (
            true,
            true,
            None,
            Some(false),
            None,
            Some(Uuid::new_v4()),
            "disabled template",
        ),
    ];
    for (enabled, auto_disabled, proxy_enabled, template_enabled, proxy_id, template_id, label) in
        cases
    {
        let mut records = route_records(0, "weighted_random", 1, "weighted_random", false);
        records.channels[0].enabled = enabled;
        records.channels[0].auto_disabled = auto_disabled;
        records.channels[0].proxy_id = proxy_id;
        records.channels[0].config_template_id = template_id;
        if let Some(proxy_enabled) = proxy_enabled {
            records.proxies = vec![proxy(
                proxy_id.unwrap(),
                "https://proxy.test",
                proxy_enabled,
            )];
        }
        if let Some(template_enabled) = template_enabled {
            records.templates = vec![template(
                template_id.unwrap(),
                "open_ai_chat_completions",
                template_enabled,
            )];
        }
        assert!(
            compile_control_plane(records).is_err(),
            "{label} was accepted"
        );
    }

    let mut cross_format = route_records(0, "weighted_random", 1, "weighted_random", false);
    cross_format.channels[0].enabled = false;
    let template_id = Uuid::new_v4();
    cross_format.channels[0].config_template_id = Some(template_id);
    cross_format.templates = vec![template(template_id, "open_ai_responses", true)];
    assert!(compile_control_plane(cross_format).is_err());
}

#[test]
fn no_proxy_hosts_normalize_and_match_only_the_accepted_grammar() {
    let exact = NoProxyHost::parse("API.Example.Test").unwrap();
    assert_eq!(exact.dns_name(), Some("api.example.test"));
    assert!(exact.matches_host("api.example.test"));
    assert!(!exact.matches_host("sub.api.example.test"));

    let ipv4 = NoProxyHost::parse("192.0.2.1").unwrap();
    assert_eq!(ipv4.ip_addr(), Some("192.0.2.1".parse().unwrap()));
    assert!(ipv4.matches_host("192.0.2.1"));
    assert!(!ipv4.matches_host("192.0.2.2"));
    let ipv6 = NoProxyHost::parse("::1").unwrap();
    assert!(ipv6.matches_host("::1"));

    let suffix = NoProxyHost::parse("*.Example.Test").unwrap();
    assert!(suffix.is_dns_suffix());
    assert_eq!(suffix.dns_name(), Some("example.test"));
    assert!(suffix.matches_host("api.example.test"));
    assert!(suffix.matches_host("deep.api.example.test"));
    assert!(!suffix.matches_host("example.test"));
    assert!(!suffix.matches_host("other-example.test"));

    for malformed in [
        "sentinel malformed pattern",
        "api.example.test:443",
        "http://api.example.test",
        "*",
        "*.bad_underscore.test",
        "999.0.0.1",
        "api..example.test",
        "api.example.test.",
        "api*example.test",
    ] {
        let error = NoProxyHost::parse(malformed).unwrap_err();
        let rendered = format!("{error:?} {error}");
        assert!(!rendered.contains(malformed));
    }
}

#[test]
fn host_and_compose_config_templates_share_the_same_field_keys() {
    fn collect_toml_keys(
        prefix: &str,
        value: &toml::Value,
        out: &mut std::collections::BTreeSet<String>,
    ) {
        if let Some(table) = value.as_table() {
            for (key, child) in table {
                let path = if prefix.is_empty() {
                    key.clone()
                } else {
                    format!("{prefix}.{key}")
                };
                match child {
                    toml::Value::Table(_) => collect_toml_keys(&path, child, out),
                    toml::Value::Array(items)
                        if items.iter().all(toml::Value::is_table) && !items.is_empty() =>
                    {
                        out.insert(path.clone());
                        for item in items {
                            collect_toml_keys(&path, item, out);
                        }
                    }
                    _ => {
                        out.insert(path);
                    }
                }
            }
        }
    }

    fn template_keys(template: &str) -> std::collections::BTreeSet<String> {
        let mut keys = std::collections::BTreeSet::new();
        let active: toml::Value = toml::from_str(template).unwrap();
        collect_toml_keys("", &active, &mut keys);

        let mut current_section = String::new();
        for line in template.lines() {
            let trimmed = line.trim();
            if let Some(header) = trimmed
                .strip_prefix("[[")
                .and_then(|s| s.strip_suffix("]]"))
                .or_else(|| trimmed.strip_prefix('[').and_then(|s| s.strip_suffix(']')))
            {
                current_section = header.trim().to_string();
                continue;
            }
            let Some(comment) = trimmed.strip_prefix('#') else {
                continue;
            };
            let candidate = comment.trim_start();
            if let Some(header) = candidate
                .strip_prefix("[[")
                .and_then(|s| s.strip_suffix("]]"))
                .or_else(|| {
                    candidate
                        .strip_prefix('[')
                        .and_then(|s| s.strip_suffix(']'))
                })
            {
                if header
                    .chars()
                    .all(|ch| ch.is_ascii_alphanumeric() || ch == '_' || ch == '.')
                {
                    current_section = header.trim().to_string();
                }
                continue;
            }
            if let Some((raw_key, _)) = candidate.split_once('=') {
                let key = raw_key.trim();
                if !key.is_empty()
                    && key
                        .chars()
                        .all(|ch| ch.is_ascii_lowercase() || ch.is_ascii_digit() || ch == '_')
                {
                    let path = if current_section.is_empty() {
                        key.to_string()
                    } else {
                        format!("{current_section}.{key}")
                    };
                    keys.insert(path);
                }
            }
        }
        keys
    }

    let host_keys = template_keys(include_str!("../../config.example.toml"));
    let compose_keys = template_keys(include_str!("../../deploy/compose/config.example.toml"));
    assert!(host_keys.contains("console.ui_enabled"));
    assert!(host_keys.contains("auth.signing_key_path"));
    assert_eq!(host_keys, compose_keys);
}
