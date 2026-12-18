//! Passthrough fixture with settings-selected SDK and native observers.

use ai_gateway_connector_sdk::{
    ATTEMPT_DESCRIBE, AttemptCapabilities, AttemptDescriptor, ConnectorProtocol, GeneralObserver,
    ObservationPlan, ObserverStart, PluginCallError, PluginManifest, PluginOutput,
    PluginSettingsDescriptor, PluginSettingsDocument, ProtocolCapability, ResponseMode,
    ResponseObserver, SETTINGS_COMPILE, SETTINGS_DESCRIBE, SETTINGS_VALIDATE, UsageFormat,
    export_observer, export_plugin, zeroize_json,
};
use serde_json::{Value, json};

const INTERFACE: &str = "fixture.anthropic/v1";

fn manifest() -> PluginManifest {
    PluginManifest {
        protocol_version: 4,
        id: "example-usage-parser".into(),
        version: env!("CARGO_PKG_VERSION").into(),
        operations: vec!["chat_completion".into(), "responses".into()],
        commands: [
            ATTEMPT_DESCRIBE,
            "attempt.body",
            "attempt.target",
            "attempt.headers",
            SETTINGS_DESCRIBE,
            SETTINGS_VALIDATE,
            SETTINGS_COMPILE,
        ]
        .into_iter()
        .map(str::to_owned)
        .collect(),
    }
}

fn settings_descriptor() -> PluginSettingsDescriptor {
    serde_json::from_value(json!({
        "schema_version":1,
        "title":{"en":"Usage parser fixture"},
        "fields":[{"key":"profile","label":{"en":"Usage profile"},"required":true,"type":"enum",
            "options":[
                {"value":"openai","label":{"en":"General OpenAI"}},
                {"value":"anthropic","label":{"en":"General Anthropic"}},
                {"value":"custom","label":{"en":"Native observer"}}
            ]}],
        "defaults":{"profile":"openai"}
    }))
    .expect("static settings descriptor")
}

fn invalid() -> PluginCallError {
    PluginCallError::new("invalid_metadata", "Invalid usage fixture input")
}

fn output(metadata: impl serde::Serialize) -> Result<PluginOutput, PluginCallError> {
    Ok(PluginOutput {
        metadata: serde_json::to_value(metadata).map_err(|_| invalid())?,
        body: Vec::new(),
    })
}

fn capabilities() -> AttemptCapabilities {
    AttemptCapabilities {
        preserves_affinity_on_failure: false,
        successful_response_is_sse: false,
        changes_request_body: false,
        allows_automatic_retry: false,
    }
}

fn dispatch(
    command: &str,
    mut metadata: Value,
    body: &[u8],
) -> Result<PluginOutput, PluginCallError> {
    let result = process(command, &metadata, body);
    zeroize_json(&mut metadata);
    result
}

fn process(command: &str, metadata: &Value, body: &[u8]) -> Result<PluginOutput, PluginCallError> {
    if command == SETTINGS_DESCRIBE {
        return output(settings_descriptor());
    }
    if matches!(command, SETTINGS_VALIDATE | SETTINGS_COMPILE) {
        let document: PluginSettingsDocument =
            serde_json::from_value(metadata.clone()).map_err(|_| invalid())?;
        let descriptor = settings_descriptor();
        let valid = document.schema_version == descriptor.schema_version
            && descriptor.validate_values(&document.values);
        if command == SETTINGS_VALIDATE {
            return output(json!({"valid":valid,"errors":if valid {vec![]} else {
                vec![json!({"field":"profile","code":"invalid_value"})]
            }}));
        }
        if !valid {
            return Err(invalid());
        }
        return output(json!({"config":document.values}));
    }
    let operation = metadata["operation"].as_str().ok_or_else(invalid)?;
    if !matches!(operation, "chat_completion" | "responses") {
        return Err(invalid());
    }
    let defaults = settings_descriptor().defaults;
    let settings = metadata.get("settings").unwrap_or(&defaults);
    let profile = settings["profile"].as_str().ok_or_else(invalid)?;
    let observation = match profile {
        "openai" => ObservationPlan::General {
            format: if operation == "chat_completion" {
                UsageFormat::OpenAiChatCompletions
            } else {
                UsageFormat::OpenAiResponses
            },
        },
        "anthropic" => ObservationPlan::General {
            format: UsageFormat::AnthropicMessages,
        },
        "custom" => ObservationPlan::Native {
            interface: INTERFACE.into(),
        },
        _ => return Err(invalid()),
    };
    match command {
        ATTEMPT_DESCRIBE => output(AttemptDescriptor {
            capabilities: capabilities(),
            protocols: [ConnectorProtocol::NonStream, ConnectorProtocol::Sse]
                .into_iter()
                .map(|protocol| ProtocolCapability {
                    protocol,
                    response: ResponseMode::Passthrough,
                })
                .collect(),
            observation,
            auth_mode: Default::default(),
            websocket_limit_header: None,
            context_headers: Vec::new(),
        }),
        "attempt.body" => Ok(PluginOutput {
            metadata: json!({}),
            body: body.to_vec(),
        }),
        "attempt.headers" => output(json!({"set":{},"remove":[]})),
        "attempt.target" => {
            let base = metadata["base_url"].as_str().ok_or_else(invalid)?;
            let path = if operation == "chat_completion" {
                "/v1/chat/completions"
            } else {
                "/v1/responses"
            };
            if metadata["path"].as_str() != Some(path) {
                return Err(invalid());
            }
            let mut url = format!("{}{path}", base.trim_end_matches('/'));
            match &metadata["query"] {
                Value::Null => {}
                Value::String(query) => {
                    url.push('?');
                    url.push_str(query);
                }
                _ => return Err(invalid()),
            }
            output(json!({"url":url}))
        }
        _ => Err(PluginCallError::new(
            "unsupported_command",
            "Command is not implemented",
        )),
    }
}

fn observer(start: ObserverStart) -> Option<Box<dyn ResponseObserver>> {
    if start.interface != INTERFACE
        || !matches!(start.operation.as_str(), "chat_completion" | "responses")
    {
        return None;
    }
    Some(Box::new(GeneralObserver::new(
        UsageFormat::AnthropicMessages,
        start,
    )))
}

export_plugin!(manifest, dispatch);
export_observer!(observer);

#[cfg(test)]
mod tests {
    use super::*;
    use ai_gateway_connector_sdk::{CanonicalUsage, ObservationInput, ObservationWire};

    fn metadata(profile: &str) -> Value {
        json!({"operation":"responses","settings":{"profile":profile}})
    }

    fn canonical() -> CanonicalUsage {
        CanonicalUsage {
            input_tokens: 5,
            cached_input_tokens: 3,
            cache_write_tokens: 0,
            output_tokens: 2,
            reasoning_tokens: 0,
        }
    }

    #[test]
    fn explicit_profiles_never_enable_response_adaptation() {
        assert!(settings_descriptor().validate_descriptor());
        let manifest = manifest();
        assert!(
            !manifest
                .commands
                .iter()
                .any(|command| command.starts_with("response."))
        );
        for (profile, expected) in [
            (
                "openai",
                ObservationPlan::General {
                    format: UsageFormat::OpenAiResponses,
                },
            ),
            (
                "anthropic",
                ObservationPlan::General {
                    format: UsageFormat::AnthropicMessages,
                },
            ),
            (
                "custom",
                ObservationPlan::Native {
                    interface: INTERFACE.into(),
                },
            ),
        ] {
            let result = dispatch(ATTEMPT_DESCRIBE, metadata(profile), &[]).unwrap();
            let result: AttemptDescriptor = serde_json::from_value(result.metadata).unwrap();
            assert!(result.validate_for_operation("responses"));
            assert_eq!(result.observation, expected);
            assert!(
                result
                    .protocols
                    .iter()
                    .all(|protocol| protocol.response == ResponseMode::Passthrough)
            );
            assert!(dispatch("response.json/v1", metadata(profile), b"{}").is_err());
        }
    }

    fn start(wire: ObservationWire) -> ObserverStart {
        ObserverStart {
            operation: "responses".into(),
            interface: INTERFACE.into(),
            wire,
            status: 200,
            capture_diagnostics: false,
        }
    }

    #[test]
    fn native_observer_requires_the_declared_interface() {
        let mut input = start(ObservationWire::Json);
        input.interface = "unknown/v1".into();
        assert!(observer(input).is_none());
    }

    #[test]
    fn native_observer_handles_split_json_and_sse_and_rejects_bad_counters() {
        for (wire, body, expected) in [
            (
                ObservationWire::Json,
                r#"{"usage":{"input_tokens":2,"cache_read_input_tokens":3,"output_tokens":2}}"#,
                Some(canonical()),
            ),
            (
                ObservationWire::Sse,
                "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":2,\"cache_read_input_tokens\":3,\"output_tokens\":2}}}\n\n",
                Some(canonical()),
            ),
            (
                ObservationWire::Json,
                r#"{"usage":{"input_tokens":-1,"output_tokens":2}}"#,
                None,
            ),
        ] {
            let mut session = observer(start(wire)).unwrap();
            let mut usage = None;
            for part in body.as_bytes().chunks(3) {
                if let Some(update) = session.push(ObservationInput::Bytes(part)) {
                    usage = update.usage;
                }
            }
            if let Some(update) = session.push(ObservationInput::Eof) {
                usage = update.usage;
            }
            assert_eq!(usage, expected);
        }
    }
}
