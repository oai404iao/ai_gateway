#![cfg(target_os = "linux")]

use std::{os::unix::fs::PermissionsExt, path::PathBuf, process::Command};

use ai_gateway_connector_host::{ConnectorPlugins, Plugin, PluginConfig, PluginError};
use serde_json::json;
use sha2::{Digest, Sha256};

fn fixture(abi: u32) -> (tempfile::TempDir, PathBuf, String) {
    fixture_with_flags(abi, &[])
}

fn fixture_with_flags(abi: u32, flags: &[&str]) -> (tempfile::TempDir, PathBuf, String) {
    let root = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
    let directory = tempfile::tempdir_in(&root).unwrap();
    let path = directory.path().join("fixture.so");
    let output = Command::new("cc")
        .args(["-shared", "-fPIC", "-Wall", "-Wextra", "-Werror"])
        .args(flags)
        .arg(format!("-DFIXTURE_ABI={abi}"))
        .arg(root.join("crates/connector-sdk/tests/fixture.c"))
        .arg("-o")
        .arg(&path)
        .output()
        .expect("C compiler required for native connector ABI tests");
    assert!(
        output.status.success(),
        "{}",
        String::from_utf8_lossy(&output.stderr)
    );
    std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o444)).unwrap();
    let hash = Sha256::digest(std::fs::read(&path).unwrap())
        .iter()
        .map(|byte| format!("{byte:02x}"))
        .collect();
    (directory, path, hash)
}

#[test]
fn uppercase_digest_is_rejected_before_loading_a_valid_library() {
    let (_directory, path, hash) = fixture(1);
    let error = Plugin::load(&path, &hash.to_ascii_uppercase(), "fixture").unwrap_err();
    assert!(matches!(
        error,
        PluginError::Configuration("SHA-256 must contain 64 lowercase hexadecimal digits")
    ));
    let plugin = Plugin::load(&path, &hash, "fixture").unwrap();
    assert_eq!(plugin.artifact_digest(), hash);
}

#[test]
fn codex_without_host_oauth_is_unavailable_in_both_snapshot_paths() {
    use ai_gateway::{
        persistence::{
            FORWARDING_SETTINGS_KEY, PluginArtifactRecord, PluginRuntimeRecords,
            PluginSettingsRecord, PluginStateRecord, RuntimeConfigRecords,
            SystemSessionAffinitySettingsInput, SystemSettingsRecord,
        },
        runtime_config::{
            compile_runtime_config_with_catalog, compile_runtime_config_with_plugins,
        },
    };
    use ai_gateway_connector_host::DirectoryPluginCatalog;

    let (_directory, path, digest) = fixture_with_flags(
        1,
        &[
            "-DFIXTURE_PLUGIN_ID=\"codex\"",
            "-DFIXTURE_SETTINGS",
            "-DFIXTURE_CODEX_LEGACY",
        ],
    );
    let codex = Plugin::load(&path, &digest, "codex").unwrap();
    let settings = codex
        .settings_descriptor()
        .unwrap()
        .unwrap()
        .default_document();
    let configured = codex.configured(&settings, 1).unwrap();
    configured.validate_attempt_contract().unwrap();
    let directory = tempfile::tempdir_in(env!("CARGO_MANIFEST_DIR")).unwrap();
    let catalog = DirectoryPluginCatalog::open(directory.path().join("plugins")).unwrap();
    let package = catalog.root().join("artifacts/codex").join(&digest);
    std::fs::create_dir_all(&package).unwrap();
    std::fs::copy(path, package.join("connector.so")).unwrap();
    let manifest = json!(codex.manifest());
    std::fs::write(package.join("manifest.json"), manifest.to_string()).unwrap();
    std::fs::write(
        package.join("build-info.json"),
        json!({
            "schema_version":1,"connector_abi":1,"connector_version":codex.manifest().version,
            "target":format!("{}-unknown-linux-gnu",std::env::consts::ARCH),
            "library":"connector.so","library_sha256":digest,
        })
        .to_string(),
    )
    .unwrap();
    let now = chrono::Utc::now();
    let records = || RuntimeConfigRecords {
        control_plane: Default::default(),
        system_settings: SystemSettingsRecord {
            setting_key: FORWARDING_SETTINGS_KEY.into(),
            value: json!({
                "upstream":{"connect_timeout_seconds":5,"response_header_timeout_seconds":30,"stream_idle_timeout_seconds":30},
                "passive_health":{"connection_failure_threshold":3,"cooldown_seconds":60},
                "session_affinity":SystemSessionAffinitySettingsInput::default(),
            }),
            updated_at: now,
        },
        plugin_records: PluginRuntimeRecords {
            artifacts: vec![PluginArtifactRecord {
                plugin_id: "codex".into(),
                version: codex.manifest().version.clone(),
                digest: digest.clone(),
                manifest: manifest.clone(),
                created_at: now,
            }],
            states: vec![PluginStateRecord {
                plugin_id: "codex".into(),
                enabled: true,
                artifact_digest: Some(digest.clone()),
                revision: 1,
                updated_at: now,
            }],
            settings: vec![PluginSettingsRecord {
                plugin_id: "codex".into(),
                schema_version: 1,
                values: settings.values.clone(),
                revision: 1,
                updated_at: now,
            }],
        },
    };
    let plugins = ConnectorPlugins::from_plugins([configured]).unwrap();
    let installed = compile_runtime_config_with_catalog(records(), &catalog).unwrap();
    let direct = compile_runtime_config_with_plugins(records(), &plugins).unwrap();
    for snapshot in [installed, direct] {
        assert!(
            snapshot.plugins().get("codex").is_none(),
            "registered Codex cannot initialize host OAuth"
        );
        assert_eq!(snapshot.plugin_error("codex"), Some("invalid_capabilities"));
    }
}

#[test]
fn managed_plugins_isolate_settings_and_keep_other_channels_when_missing_or_disabled() {
    use ai_gateway::{
        domain::ApiOperation,
        persistence::{
            ChannelGroupRecord, ChannelRecord, ControlPlaneRecords, PluginArtifactRecord,
            PluginRuntimeRecords, PluginSettingsRecord, PluginStateRecord, RuntimeConfigRecords,
            SystemSessionAffinitySettingsInput, SystemSettingsRecord,
        },
        runtime_config::compile_runtime_config_with_catalog,
    };
    use ai_gateway_connector_host::DirectoryPluginCatalog;
    use uuid::Uuid;

    let directory = tempfile::tempdir_in(env!("CARGO_MANIFEST_DIR")).unwrap();
    let catalog = DirectoryPluginCatalog::open(directory.path().join("plugins")).unwrap();
    let mut plugin_records = PluginRuntimeRecords::default();
    let mut control_plane = ControlPlaneRecords::default();
    for (index, id, mode) in [(1, "alpha", "default"), (2, "beta", "alternate")] {
        let id_flag = format!("-DFIXTURE_PLUGIN_ID=\"{id}\"");
        let (_source, path, digest) = fixture_with_flags(1, &["-DFIXTURE_SETTINGS", &id_flag]);
        let plugin = Plugin::load(&path, &digest, id).unwrap();
        let package = catalog.root().join("artifacts").join(id).join(&digest);
        std::fs::create_dir_all(&package).unwrap();
        std::fs::copy(path, package.join("connector.so")).unwrap();
        std::fs::write(
            package.join("manifest.json"),
            serde_json::to_vec(plugin.manifest()).unwrap(),
        )
        .unwrap();
        std::fs::write(
            package.join("build-info.json"),
            serde_json::to_vec(&json!({
                "schema_version":1,"connector_abi":1,"connector_version":plugin.manifest().version,
                "target":format!("{}-unknown-linux-gnu",std::env::consts::ARCH),
                "library":"connector.so","library_sha256":digest,
            }))
            .unwrap(),
        )
        .unwrap();
        plugin_records.artifacts.push(PluginArtifactRecord {
            plugin_id: id.into(),
            digest: digest.clone(),
            version: plugin.manifest().version.clone(),
            manifest: serde_json::to_value(plugin.manifest()).unwrap(),
            created_at: chrono::Utc::now(),
        });
        plugin_records.states.push(PluginStateRecord {
            plugin_id: id.into(),
            enabled: true,
            artifact_digest: Some(digest),
            revision: 1,
            updated_at: chrono::Utc::now(),
        });
        plugin_records.settings.push(PluginSettingsRecord {
            plugin_id: id.into(),
            schema_version: 1,
            values: json!({"mode":mode}),
            revision: 1,
            updated_at: chrono::Utc::now(),
        });
        let group = Uuid::from_u128(index);
        control_plane.groups.push(ChannelGroupRecord {
            id: group,
            name: id.into(),
            enabled: true,
        });
        control_plane.channels.push(ChannelRecord {
            id: Uuid::from_u128(index + 10),
            channel_group_id: group,
            logical_channel_id: Uuid::from_u128(index + 20),
            access_id: Uuid::from_u128(index + 30),
            api_operation: ApiOperation::Responses,
            connector_kind: ai_gateway::domain::ConnectorKind::parse(id).unwrap(),
            request_compression: ai_gateway::domain::RequestCompression::Default,
            access_revision: Uuid::new_v4(),
            capability_revision: Uuid::new_v4(),
            name: id.into(),
            base_url: "https://upstream.test/v1".into(),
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
        });
    }
    for availability in ["enabled", "missing", "disabled"] {
        let mut plugins = plugin_records.clone();
        if availability == "missing" {
            plugins
                .artifacts
                .retain(|artifact| artifact.plugin_id != "alpha");
        } else if availability == "disabled" {
            plugins.states[0].enabled = false;
        }
        let records = RuntimeConfigRecords {
            plugin_records: plugins,
            control_plane: ControlPlaneRecords {
                groups: control_plane.groups.clone(),
                channels: control_plane.channels.clone(),
                ..Default::default()
            },
            system_settings: SystemSettingsRecord {
                setting_key: ai_gateway::persistence::FORWARDING_SETTINGS_KEY.into(),
                value: json!({
                    "upstream":{"connect_timeout_seconds":5,"response_header_timeout_seconds":30,"stream_idle_timeout_seconds":30},
                    "passive_health":{"connection_failure_threshold":3,"cooldown_seconds":60},
                    "session_affinity":serde_json::to_value(SystemSessionAffinitySettingsInput::default()).unwrap(),
                }),
                updated_at: chrono::Utc::now(),
            },
        };
        let snapshot = compile_runtime_config_with_catalog(records, &catalog).unwrap();
        let beta = snapshot.plugins().get("beta").unwrap();
        assert_eq!(
            beta.call("echo", &json!({}), &[]).unwrap().metadata["settings"]["mode"],
            "alternate"
        );
        assert!(
            snapshot
                .channels()
                .any(|channel| channel.id() == Uuid::from_u128(12))
        );
        assert!(snapshot.plugin_error("beta").is_none());
        if availability == "enabled" {
            let alpha = snapshot.plugins().get("alpha").unwrap();
            assert_eq!(
                alpha.call("echo", &json!({}), &[]).unwrap().metadata["settings"]["mode"],
                "default"
            );
            assert_eq!(snapshot.channels().count(), 2);
        } else {
            assert!(snapshot.plugins().get("alpha").is_none());
            assert_eq!(snapshot.channels().count(), 1);
        }
    }
}

#[test]
fn native_abi_roundtrip_errors_and_process_lifetime() {
    let (directory, path, hash) = fixture(1);
    let registry = ConnectorPlugins::load(&[PluginConfig {
        id: "fixture".into(),
        path,
        sha256: hash,
    }])
    .unwrap();
    assert!(registry.supports_operation("fixture", "responses"));
    assert!(!registry.supports_operation("fixture", "images"));
    let plugin = registry.get("fixture").unwrap();
    drop(registry);
    drop(directory);
    let metadata = json!({"request":"control"});
    let output = plugin.call("echo", &metadata, b"\0\xffraw").unwrap();
    assert_eq!(output.metadata, metadata);
    assert_eq!(output.body, b"\0\xffraw");
    assert!(matches!(
        plugin.call("not_declared", &metadata, b""),
        Err(PluginError::UnsupportedCommand)
    ));
    assert!(matches!(
        plugin.call("echo", &json!([]), b""),
        Err(PluginError::InvalidInput)
    ));
    let error = plugin.call("error", &metadata, b"").unwrap_err();
    assert_eq!(error.code(), Some("fixture_error"));
    assert!(!format!("{error:?} {error}").contains("secret"));
    assert!(matches!(
        plugin.call("malformed", &metadata, b""),
        Err(PluginError::InvalidOutput)
    ));
}

#[test]
fn rejects_mismatched_pin_identity_and_abi() {
    let (_directory, path, hash) = fixture(1);
    assert!(matches!(
        Plugin::load(&path, &"0".repeat(64), "fixture"),
        Err(PluginError::HashMismatch)
    ));
    assert!(matches!(
        Plugin::load(&path, &hash, "other"),
        Err(PluginError::Manifest)
    ));
    let (_directory, path, hash) = fixture(2);
    assert!(matches!(
        Plugin::load(&path, &hash, "fixture"),
        Err(PluginError::Abi)
    ));
}

#[test]
fn snapshot_compilation_excludes_unavailable_plugin_channels() {
    use ai_gateway::{
        domain::ApiOperation,
        persistence::{
            ChannelGroupRecord, ChannelRecord, ControlPlaneRecords, RuntimeConfigRecords,
            SystemSessionAffinitySettingsInput, SystemSettingsRecord,
        },
        runtime_config::compile_runtime_config_with_plugins,
    };
    use uuid::Uuid;

    let (_directory, path, sha256) = fixture(1);
    let plugins = ConnectorPlugins::load(&[PluginConfig {
        id: "fixture".into(),
        path,
        sha256,
    }])
    .unwrap();
    let records = |connector: &str, operation: Option<ApiOperation>| {
        let mut control_plane = ControlPlaneRecords::default();
        if let Some(operation) = operation {
            control_plane.groups.push(ChannelGroupRecord {
                id: Uuid::from_u128(1),
                name: "group".into(),
                enabled: true,
            });
            control_plane.channels.push(ChannelRecord {
                id: Uuid::from_u128(2),
                channel_group_id: Uuid::from_u128(1),
                logical_channel_id: Uuid::from_u128(3),
                access_id: Uuid::from_u128(4),
                api_operation: operation,
                connector_kind: ai_gateway::domain::ConnectorKind::parse(connector).unwrap(),
                request_compression: ai_gateway::domain::RequestCompression::Default,
                access_revision: Uuid::from_u128(5),
                capability_revision: Uuid::from_u128(6),
                name: "draft".into(),
                base_url: "https://upstream.test/base".into(),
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
                credential_binding_revision: Uuid::from_u128(7),
            });
        }
        RuntimeConfigRecords {
            plugin_records: Default::default(),
            control_plane,
            system_settings: SystemSettingsRecord {
                setting_key: ai_gateway::persistence::FORWARDING_SETTINGS_KEY.into(),
                value: json!({
                    "upstream": { "connect_timeout_seconds": 5, "response_header_timeout_seconds": 30, "stream_idle_timeout_seconds": 30 },
                    "passive_health": { "connection_failure_threshold": 3, "cooldown_seconds": 60 },
                    "session_affinity": serde_json::to_value(SystemSessionAffinitySettingsInput::default()).unwrap(),
                }),
                updated_at: chrono::Utc::now(),
            },
        }
    };
    let snapshot = compile_runtime_config_with_plugins(records("fixture", None), &plugins).unwrap();
    assert_eq!(snapshot.channels().count(), 0);
    assert_eq!(
        compile_runtime_config_with_plugins(
            records("fixture", Some(ApiOperation::Responses)),
            &plugins
        )
        .unwrap()
        .channels()
        .count(),
        1
    );
    let unavailable = compile_runtime_config_with_plugins(
        records("fixture", Some(ApiOperation::ChatCompletions)),
        &plugins,
    )
    .unwrap();
    assert_eq!(unavailable.channels().count(), 0);
    let (_directory, path, sha256) = fixture_with_flags(1, &["-DFIXTURE_OMIT_HEADERS"]);
    let incomplete = ConnectorPlugins::load(&[PluginConfig {
        id: "fixture".into(),
        path,
        sha256,
    }])
    .unwrap();
    let unavailable = compile_runtime_config_with_plugins(
        records("fixture", Some(ApiOperation::Responses)),
        &incomplete,
    )
    .unwrap();
    assert_eq!(unavailable.channels().count(), 0);
    for id in ["unknown", "codex"] {
        let snapshot = compile_runtime_config_with_plugins(
            records(id, Some(ApiOperation::Responses)),
            &plugins,
        )
        .unwrap();
        assert_eq!(snapshot.channels().count(), 0);
    }

    let (_directory, path, sha256) = fixture_with_flags(1, &["-DFIXTURE_RESPONSE_ADAPTER"]);
    let plugins = ConnectorPlugins::load(&[PluginConfig {
        id: "fixture".into(),
        path,
        sha256,
    }])
    .unwrap();
    let snapshot = compile_runtime_config_with_plugins(
        records("fixture", Some(ApiOperation::Responses)),
        &plugins,
    )
    .unwrap();
    let channel = snapshot.channels().next().unwrap();
    assert!(channel.permits_transport(ai_gateway::domain::CapabilityTransport::HttpJson));
    assert!(!channel.permits_transport(ai_gateway::domain::CapabilityTransport::HttpSse));
    assert!(snapshot.plugin_error("fixture").is_none());

    for (mode, permits_json) in [
        ("-DFIXTURE_DESCRIPTOR_MODE=9", true),
        ("-DFIXTURE_DESCRIPTOR_MODE=6", false),
    ] {
        let (_directory, path, sha256) =
            fixture_with_flags(1, &["-DFIXTURE_RESPONSE_ADAPTER", mode]);
        let plugin = Plugin::load(&path, &sha256, "fixture").unwrap();
        let plugins = ConnectorPlugins::from_plugins([plugin]).unwrap();
        let enabled = records("fixture", Some(ApiOperation::Responses));
        let snapshot = compile_runtime_config_with_plugins(enabled, &plugins).unwrap();
        let channel = snapshot.channels().next().unwrap();
        assert_eq!(
            channel.permits_transport(ai_gateway::domain::CapabilityTransport::HttpJson),
            permits_json,
        );
        assert!(channel.permits_transport(ai_gateway::domain::CapabilityTransport::HttpSse));
        assert!(!channel.permits_transport(ai_gateway::domain::CapabilityTransport::Websocket));
        assert!(!channel.supports_websocket());
        assert!(snapshot.plugin_error("fixture").is_none());
    }

    let (_directory, path, sha256) = fixture_with_flags(
        1,
        &["-DFIXTURE_RESPONSE_ADAPTER", "-DFIXTURE_OMIT_RESPONSE_JSON"],
    );
    let plugins = ConnectorPlugins::load(&[PluginConfig {
        id: "fixture".into(),
        path,
        sha256,
    }])
    .unwrap();
    let mut enabled = records("fixture", Some(ApiOperation::Responses));
    let mut ordinary = enabled.control_plane.channels[0].clone();
    ordinary.id = Uuid::from_u128(8);
    ordinary.logical_channel_id = Uuid::from_u128(9);
    ordinary.access_id = Uuid::from_u128(10);
    ordinary.connector_kind = ai_gateway::domain::ConnectorKind::OpenAiCompatible;
    enabled.control_plane.channels.push(ordinary);
    let snapshot = compile_runtime_config_with_plugins(enabled, &plugins).unwrap();
    assert_eq!(snapshot.channels().count(), 1);
    assert_eq!(
        snapshot.plugin_error("fixture"),
        Some("invalid_capabilities")
    );
    assert!(snapshot.plugins().get("fixture").is_none());
}

#[test]
fn semantic_descriptors_are_generation_bound_for_stateless_and_configured_plugins() {
    use ai_gateway_connector_sdk::{ConnectorProtocol, ResponseMode};

    for flags in [
        vec![],
        vec!["-DFIXTURE_SETTINGS"],
        vec!["-DFIXTURE_RESPONSE_ADAPTER"],
        vec!["-DFIXTURE_RESPONSE_ADAPTER", "-DFIXTURE_SETTINGS"],
    ] {
        let (_directory, path, hash) = fixture_with_flags(1, &flags);
        let plugin = Plugin::load(&path, &hash, "fixture").unwrap();
        plugin.validate_attempt_contract().unwrap();
        let descriptor = plugin.attempt_descriptor("responses").unwrap();
        assert!(std::ptr::eq(
            descriptor,
            plugin.attempt_descriptor("responses").unwrap()
        ));
        assert!(!descriptor.capabilities.preserves_affinity_on_failure);
        assert!(!descriptor.capabilities.changes_request_body);
        assert_eq!(
            descriptor.protocols[0].protocol,
            ConnectorProtocol::NonStream
        );
        if flags.contains(&"-DFIXTURE_RESPONSE_ADAPTER") {
            assert_eq!(descriptor.protocols.len(), 1);
            assert_eq!(descriptor.protocols[0].response, ResponseMode::Json);
        } else {
            assert!(descriptor.capabilities.successful_response_is_sse);
            assert_eq!(descriptor.protocols[0].response, ResponseMode::Passthrough);
            assert_eq!(descriptor.protocols.len(), 2);
        }
        let revision = plugin.with_revision(2);
        assert_ne!(plugin.generation_id(), revision.generation_id());
        assert!(!std::ptr::eq(
            descriptor,
            revision.attempt_descriptor("responses").unwrap()
        ));
        if let Some(settings) = plugin.settings_descriptor().unwrap() {
            let configured = plugin.configured(&settings.default_document(), 3).unwrap();
            assert!(!std::ptr::eq(
                descriptor,
                configured.attempt_descriptor("responses").unwrap()
            ));
        }
    }
}

#[test]
fn semantic_descriptors_call_native_code_once_per_operation_and_generation() {
    let (_directory, path, hash) = fixture_with_flags(
        1,
        &["-DFIXTURE_RESPONSE_ADAPTER", "-DFIXTURE_COUNT_DESCRIBE"],
    );
    let plugin = Plugin::load(&path, &hash, "fixture").unwrap();
    plugin.attempt_descriptor("responses").unwrap();
    plugin.attempt_descriptor("responses").unwrap();
    plugin.validate_attempt_contract().unwrap();
    assert_eq!(
        plugin.call("echo", &json!({}), &[]).unwrap().metadata["descriptor_calls"],
        1
    );
    let revision = plugin.with_revision(2);
    revision.validate_attempt_contract().unwrap();
    revision.attempt_descriptor("responses").unwrap();
    assert_eq!(
        revision.call("echo", &json!({}), &[]).unwrap().metadata["descriptor_calls"],
        2
    );
}

#[test]
fn malformed_semantic_descriptors_fail_closed_with_sanitized_cached_errors() {
    for flags in [
        vec!["-DFIXTURE_DESCRIPTOR_MODE=1"],
        vec!["-DFIXTURE_DESCRIPTOR_MODE=2"],
        vec!["-DFIXTURE_DESCRIPTOR_MODE=3"],
        vec!["-DFIXTURE_DESCRIPTOR_MODE=4"],
        vec!["-DFIXTURE_DESCRIPTOR_MODE=5"],
        vec!["-DFIXTURE_DESCRIPTOR_MODE=7"],
        vec!["-DFIXTURE_DESCRIPTOR_MODE=8"],
        vec!["-DFIXTURE_OMIT_DESCRIBE"],
        vec!["-DFIXTURE_OMIT_RESPONSE_JSON"],
        vec![
            "-DFIXTURE_DESCRIPTOR_MODE=6",
            "-DFIXTURE_OMIT_RESPONSE_EVENT",
        ],
        vec!["-DFIXTURE_RESPONSE_OPERATION=\"responses-ws\""],
        vec!["-DFIXTURE_RESPONSE_OPERATION=\"web_search\""],
        vec!["-DFIXTURE_RESPONSE_OPERATION=\"images_generation\""],
        vec!["-DFIXTURE_RESPONSE_OPERATION=\"images_edit\""],
        vec!["-DFIXTURE_RESPONSE_OPERATION=\"unknown\""],
    ] {
        let mut flags = flags;
        flags.push("-DFIXTURE_RESPONSE_ADAPTER");
        flags.push("-DFIXTURE_COUNT_DESCRIBE");
        let (_directory, path, hash) = fixture_with_flags(1, &flags);
        let plugin = Plugin::load(&path, &hash, "fixture").unwrap();
        let operation = &plugin.manifest().operations[0];
        for _ in 0..2 {
            let error = plugin.attempt_descriptor(operation).unwrap_err();
            assert!(
                matches!(error, PluginError::InvalidCapabilities),
                "{flags:?}"
            );
            assert!(!format!("{error:?} {error}").contains("secret"));
        }
        assert!(plugin.validate_attempt_contract().is_err());
        assert_eq!(
            plugin.call("echo", &json!({}), &[]).unwrap().metadata["descriptor_calls"],
            if flags.contains(&"-DFIXTURE_OMIT_DESCRIBE") {
                0
            } else {
                1
            }
        );
    }
}

#[test]
fn protocol_three_plugins_are_rejected_before_preflight() {
    let (_directory, path, hash) = fixture_with_flags(1, &[r#"-DFIXTURE_PROTOCOL_VERSION="3""#]);
    assert!(matches!(
        Plugin::load(&path, &hash, "fixture"),
        Err(PluginError::Manifest)
    ));
}

#[test]
fn passthrough_requires_an_observer_but_no_response_adapter_commands() {
    use ai_gateway_connector_sdk::{ObservationPlan, UsageFormat};

    let general = r#"-DFIXTURE_OBSERVATION=",\"observation\":{\"parser\":\"general\",\"format\":\"anthropic_messages\"}""#;
    let native_without_export = r#"-DFIXTURE_OBSERVATION=",\"observation\":{\"parser\":\"native\",\"interface\":\"vendor.messages/v1\"}""#;
    let missing = r#"-DFIXTURE_OBSERVATION="""#;
    for plan in [general, native_without_export, missing] {
        let flags = [
            "-DFIXTURE_RESPONSE_ADAPTER",
            "-DFIXTURE_DESCRIPTOR_MODE=10",
            "-DFIXTURE_OMIT_RESPONSE_JSON",
            "-DFIXTURE_OMIT_RESPONSE_EVENT",
            plan,
        ];
        let (_directory, path, hash) = fixture_with_flags(1, &flags);
        let plugin = Plugin::load(&path, &hash, "fixture").unwrap();
        let descriptor = plugin.attempt_descriptor("responses");
        if plan == general {
            assert_eq!(
                descriptor.unwrap().observation,
                ObservationPlan::General {
                    format: UsageFormat::AnthropicMessages
                }
            );
        } else {
            assert!(
                matches!(descriptor, Err(PluginError::InvalidCapabilities)),
                "{plan}"
            );
        }
    }
}

#[test]
fn codex_uses_descriptor_and_declared_response_commands() {
    let cases: [(&[&str], bool); 3] = [
        (
            &[
                "-DFIXTURE_DESCRIPTOR_MODE=10",
                "-DFIXTURE_OMIT_RESPONSE_JSON",
            ],
            true,
        ),
        (&["-DFIXTURE_OMIT_RESPONSE_JSON"], false),
        (&[], true),
    ];
    for (options, valid) in cases {
        let mut flags = vec![
            "-DFIXTURE_RESPONSE_ADAPTER",
            "-DFIXTURE_PLUGIN_ID=\"codex\"",
        ];
        flags.extend_from_slice(options);
        let (_directory, path, hash) = fixture_with_flags(1, &flags);
        let plugin = Plugin::load(&path, &hash, "codex").unwrap();
        assert_eq!(
            plugin.validate_attempt_contract().is_ok(),
            valid,
            "{flags:?}"
        );
    }
}
