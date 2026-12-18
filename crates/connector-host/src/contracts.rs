//! Generation-bound semantic preflight, independent of request credentials.

use ai_gateway_connector_sdk::{
    ATTEMPT_DESCRIBE, AttemptAuthMode, AttemptDescriptor, OAUTH_AUTHORIZE_URL, OAUTH_ENDPOINTS,
    OAUTH_EXCHANGE_PARSE, OAUTH_EXCHANGE_PLAN, OAUTH_PARSE_CALLBACK, OAUTH_REFRESH_PARSE,
    OAUTH_REFRESH_PLAN, ObservationPlan, RESPONSE_EVENT, RESPONSE_JSON, ResponseMode,
};
use serde_json::json;

use crate::*;

const OAUTH_COMMANDS: [&str; 7] = [
    OAUTH_ENDPOINTS,
    OAUTH_AUTHORIZE_URL,
    OAUTH_PARSE_CALLBACK,
    OAUTH_EXCHANGE_PLAN,
    OAUTH_EXCHANGE_PARSE,
    OAUTH_REFRESH_PLAN,
    OAUTH_REFRESH_PARSE,
];

pub(super) fn descriptor_cache(
    manifest: &PluginManifest,
) -> HashMap<String, OnceLock<Result<AttemptDescriptor, ()>>> {
    manifest
        .operations
        .iter()
        .map(|operation| (operation.clone(), OnceLock::new()))
        .collect()
}

impl Plugin {
    pub fn supports_host_oauth(&self) -> bool {
        self.manifest.operations.iter().any(|operation| {
            self.attempt_descriptor(operation)
                .is_ok_and(|descriptor| descriptor.auth_mode == AttemptAuthMode::HostOauth)
        })
    }

    pub fn attempt_descriptor(&self, operation: &str) -> Result<&AttemptDescriptor, PluginError> {
        let cache = self
            .attempt_descriptors
            .get(operation)
            .ok_or(PluginError::InvalidCapabilities)?;
        cache
            .get_or_init(|| self.describe_attempt(operation).map_err(|_| ()))
            .as_ref()
            .map_err(|_| PluginError::InvalidCapabilities)
    }

    pub fn validate_attempt_contract(&self) -> Result<(), PluginError> {
        for operation in &self.manifest.operations {
            self.attempt_descriptor(operation)?;
        }
        Ok(())
    }

    fn describe_attempt(&self, operation: &str) -> Result<AttemptDescriptor, PluginError> {
        let required = [
            "attempt.body",
            "attempt.target",
            "attempt.headers",
            ATTEMPT_DESCRIBE,
        ];
        if required.iter().any(|command| !self.has_command(command))
            || (operation == "images_edit"
                && ["attempt.image_edit_plan", "attempt.image_part_plan"]
                    .iter()
                    .any(|command| !self.has_command(command)))
        {
            return Err(PluginError::InvalidCapabilities);
        }
        let output = self.call(ATTEMPT_DESCRIBE, &json!({"operation": operation}), &[])?;
        if !output.body.is_empty() {
            return Err(PluginError::InvalidCapabilities);
        }
        let descriptor = serde_json::from_value::<AttemptDescriptor>(output.metadata.clone())
            .map_err(|_| PluginError::InvalidCapabilities)?;
        if !descriptor.validate_for_operation(operation)
            || matches!(&descriptor.observation, ObservationPlan::Native { .. })
                && !self.has_observer()
            || descriptor.auth_mode == AttemptAuthMode::HostOauth
                && OAUTH_COMMANDS
                    .iter()
                    .any(|command| !self.has_command(command))
            || descriptor
                .protocols
                .iter()
                .any(|entry| match entry.response {
                    ResponseMode::Passthrough => false,
                    ResponseMode::Json => !self.has_command(RESPONSE_JSON),
                    ResponseMode::Sse => !self.has_command(RESPONSE_EVENT),
                })
        {
            return Err(PluginError::InvalidCapabilities);
        }
        Ok(descriptor)
    }

    fn has_command(&self, command: &str) -> bool {
        self.manifest.commands.iter().any(|entry| entry == command)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    unsafe extern "C" fn describe(
        command: ByteSlice,
        metadata: ByteSlice,
        body: ByteSlice,
        output: *mut CallOutput,
    ) -> u32 {
        unsafe {
            ai_gateway_connector_sdk::dispatch_adapter(
                command,
                metadata,
                body,
                output,
                |_, _, _| {
                    Ok(PluginOutput {
                        metadata: json!({
                            "auth_mode": "host_oauth",
                            "observation": {"parser":"general","format":"open_ai_responses"},
                            "capabilities": {
                                "preserves_affinity_on_failure": false,
                                "successful_response_is_sse": false,
                                "changes_request_body": false
                            },
                            "protocols": [
                                {"protocol": "non_stream", "response": "json"},
                                {"protocol": "sse", "response": "sse"}
                            ]
                        }),
                        body: Vec::new(),
                    })
                },
            )
        }
    }

    #[test]
    fn preflight_requires_commands_selected_by_descriptor_for_any_plugin_id() {
        let attempt_commands = [
            "attempt.body",
            "attempt.target",
            "attempt.headers",
            ATTEMPT_DESCRIBE,
        ];
        let selected_commands = [
            RESPONSE_JSON,
            RESPONSE_EVENT,
            "oauth.endpoints/v1",
            "oauth.authorize_url/v1",
            "oauth.parse_callback/v1",
            "oauth.exchange_plan/v1",
            "oauth.exchange_parse/v1",
            "oauth.refresh_plan/v1",
            "oauth.refresh_parse/v1",
        ];
        let plugin = |id: &str, omitted: Option<&str>| {
            let manifest = PluginManifest {
                id: id.into(),
                version: "1.0.0".into(),
                protocol_version: 4,
                operations: vec!["responses".into()],
                commands: attempt_commands
                    .into_iter()
                    .chain(selected_commands)
                    .filter(|command| Some(*command) != omitted)
                    .map(String::from)
                    .collect(),
            };
            Plugin {
                attempt_descriptors: descriptor_cache(&manifest),
                manifest,
                dispatch: describe,
                free_buffer: ai_gateway_connector_sdk::free_buffer,
                artifact_digest: String::new(),
                generation_id: String::new(),
                settings: None,
                observer: None,
            }
        };

        for id in ["fixture", "codex"] {
            plugin(id, None).validate_attempt_contract().unwrap();
        }
        for missing in selected_commands {
            assert!(
                matches!(
                    plugin("fixture", Some(missing)).validate_attempt_contract(),
                    Err(PluginError::InvalidCapabilities)
                ),
                "accepted a descriptor without {missing}"
            );
        }
    }
}
