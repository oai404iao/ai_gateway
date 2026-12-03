//! Codex-compatible `/v1/models` metadata, model-family defaults, and
//! per-model client capability overrides.

use serde::{Deserialize, Serialize};

use super::billing::{ServiceTierConfig, valid_service_tier_id};

const MAX_DESCRIPTION_CHARS: usize = 1024;
const MAX_LABEL_CHARS: usize = 64;
const MAX_REASONING_LEVELS: usize = 16;
const MAX_INPUT_MODALITIES: usize = 16;

/// One supported reasoning effort level surfaced in Codex `ModelInfo`.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub struct ReasoningLevelCapability {
    pub effort: String,
    pub description: String,
}

/// Context truncation policy surfaced in Codex `ModelInfo`.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub struct TruncationPolicyCapability {
    pub mode: String,
    pub limit: i64,
}

/// Optional per-model overrides for client-facing capability metadata (such as
/// Codex `/v1/models` `ModelInfo`). Stored inside `models.advanced_billing`
/// JSONB so existing databases remain backwards-compatible without schema
/// migrations.
#[derive(Clone, Debug, Default, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub struct ModelClientCapabilities {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub default_service_tier: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prefer_websockets: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub context_window: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub effective_context_window_percent: Option<u8>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub default_reasoning_level: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supported_reasoning_levels: Option<Vec<ReasoningLevelCapability>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supports_reasoning_summary_parameter: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub default_reasoning_summary: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supports_reasoning_effort_updates: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub truncation_policy: Option<TruncationPolicyCapability>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub shell_type: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub apply_patch_tool_type: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub web_search_tool_type: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supports_search_tool: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supports_parallel_tool_calls: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub input_modalities: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supports_image_detail_original: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub support_verbosity: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub default_verbosity: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub use_responses_lite: Option<bool>,
}

impl ModelClientCapabilities {
    #[must_use]
    pub fn is_valid(&self) -> bool {
        if self
            .description
            .as_ref()
            .is_some_and(|value| value.chars().count() > MAX_DESCRIPTION_CHARS)
        {
            return false;
        }
        if self
            .default_service_tier
            .as_deref()
            .is_some_and(|tier| !valid_service_tier_id(tier))
        {
            return false;
        }
        if self.context_window.is_some_and(|window| window <= 0) {
            return false;
        }
        if self
            .effective_context_window_percent
            .is_some_and(|percent| percent == 0 || percent > 100)
        {
            return false;
        }
        if let Some(levels) = &self.supported_reasoning_levels {
            if levels.len() > MAX_REASONING_LEVELS {
                return false;
            }
            for level in levels {
                if !valid_non_empty_label(&level.effort)
                    || level.description.chars().count() > MAX_DESCRIPTION_CHARS
                {
                    return false;
                }
            }
        }
        if let Some(policy) = &self.truncation_policy
            && (!matches!(policy.mode.as_str(), "tokens" | "bytes") || policy.limit <= 0)
        {
            return false;
        }
        if let Some(modalities) = &self.input_modalities
            && (modalities.len() > MAX_INPUT_MODALITIES
                || modalities
                    .iter()
                    .any(|modality| !valid_non_empty_label(modality)))
        {
            return false;
        }
        for optional_label in [
            self.default_reasoning_level.as_deref(),
            self.default_reasoning_summary.as_deref(),
            self.shell_type.as_deref(),
            self.apply_patch_tool_type.as_deref(),
            self.web_search_tool_type.as_deref(),
            self.default_verbosity.as_deref(),
        ]
        .into_iter()
        .flatten()
        {
            if !valid_non_empty_label(optional_label) {
                return false;
            }
        }
        true
    }
}

fn valid_non_empty_label(value: &str) -> bool {
    let trimmed = value.trim();
    !trimmed.is_empty() && trimmed == value && value.chars().count() <= MAX_LABEL_CHARS
}

/// One service tier entry exposed in Codex `/v1/models` `ModelInfo.service_tiers`.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct CodexServiceTier {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
}

/// Codex-compatible `ModelInfo` entry returned in `/v1/models` `models` array.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct CodexModelInfo {
    pub slug: String,
    pub display_name: String,
    pub description: String,
    pub visibility: &'static str,
    pub supported_in_api: bool,
    pub priority: i32,
    pub service_tiers: Vec<CodexServiceTier>,
    pub default_service_tier: String,
    pub prefer_websockets: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub default_reasoning_level: Option<String>,
    pub supported_reasoning_levels: Vec<ReasoningLevelCapability>,
    pub supports_reasoning_summary_parameter: bool,
    pub default_reasoning_summary: String,
    pub supports_reasoning_effort_updates: bool,
    pub context_window: i64,
    pub effective_context_window_percent: u8,
    pub truncation_policy: TruncationPolicyCapability,
    pub shell_type: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub apply_patch_tool_type: Option<String>,
    pub web_search_tool_type: String,
    pub supports_search_tool: bool,
    pub supports_parallel_tool_calls: bool,
    pub input_modalities: Vec<String>,
    pub supports_image_detail_original: bool,
    pub support_verbosity: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub default_verbosity: Option<String>,
    pub use_responses_lite: bool,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum ModelFamily {
    Gpt6,
    Gpt5,
    ReasoningOSeries,
    General,
}

fn classify_model_family(slug: &str) -> ModelFamily {
    let lower = slug.to_ascii_lowercase();
    let base = lower.rsplit('/').next().unwrap_or(&lower);
    if base.starts_with("gpt-6") {
        ModelFamily::Gpt6
    } else if base.starts_with("gpt-5") || base.contains("codex") {
        ModelFamily::Gpt5
    } else if base.starts_with("o3") || base.starts_with("o4") || base.starts_with("o1") {
        ModelFamily::ReasoningOSeries
    } else {
        ModelFamily::General
    }
}

fn default_reasoning_levels() -> Vec<ReasoningLevelCapability> {
    vec![
        ReasoningLevelCapability {
            effort: "low".to_owned(),
            description: "Fast responses with lighter reasoning".to_owned(),
        },
        ReasoningLevelCapability {
            effort: "medium".to_owned(),
            description: "Balances speed and reasoning depth for everyday tasks".to_owned(),
        },
        ReasoningLevelCapability {
            effort: "high".to_owned(),
            description: "Greater reasoning depth for complex problems".to_owned(),
        },
        ReasoningLevelCapability {
            effort: "xhigh".to_owned(),
            description: "Extra high reasoning depth for long-horizon problems".to_owned(),
        },
    ]
}

/// Builds a Codex-compatible `ModelInfo` from the model's routing/billing
/// metadata, smart family defaults, and optional per-model overrides.
#[must_use]
pub fn build_codex_model_info(
    slug: &str,
    display_name: &str,
    default_priority: i32,
    prefer_websockets_derived: bool,
    service_tiers: &[ServiceTierConfig],
    overrides: Option<&ModelClientCapabilities>,
) -> CodexModelInfo {
    let family = classify_model_family(slug);
    let is_reasoning = matches!(
        family,
        ModelFamily::Gpt6 | ModelFamily::Gpt5 | ModelFamily::ReasoningOSeries
    );
    let is_gpt5_or_6 = matches!(family, ModelFamily::Gpt6 | ModelFamily::Gpt5);

    let effective_display_name = if display_name.trim().is_empty() {
        slug.to_owned()
    } else {
        display_name.to_owned()
    };

    let codex_service_tiers = service_tiers
        .iter()
        .filter(|tier| tier.enabled)
        .map(|tier| CodexServiceTier {
            id: tier.id.clone(),
            name: tier.id.clone(),
            description: tier.description.clone(),
        })
        .collect::<Vec<_>>();

    let default_context_window = match family {
        ModelFamily::Gpt6 => 400_000,
        ModelFamily::Gpt5 => 272_000,
        ModelFamily::ReasoningOSeries => 200_000,
        ModelFamily::General => 128_000,
    };

    let default_apply_patch = match family {
        ModelFamily::Gpt6 | ModelFamily::Gpt5 => Some("freeform".to_owned()),
        ModelFamily::ReasoningOSeries => Some("function".to_owned()),
        ModelFamily::General => None,
    };

    CodexModelInfo {
        slug: slug.to_owned(),
        display_name: effective_display_name.clone(),
        description: overrides
            .and_then(|o| o.description.clone())
            .unwrap_or(effective_display_name),
        visibility: "list",
        supported_in_api: true,
        priority: overrides
            .and_then(|o| o.priority)
            .unwrap_or(default_priority),
        service_tiers: codex_service_tiers,
        default_service_tier: overrides
            .and_then(|o| o.default_service_tier.clone())
            .unwrap_or_else(|| "default".to_owned()),
        prefer_websockets: overrides
            .and_then(|o| o.prefer_websockets)
            .unwrap_or(prefer_websockets_derived),
        default_reasoning_level: overrides
            .and_then(|o| o.default_reasoning_level.clone())
            .or_else(|| is_reasoning.then(|| "medium".to_owned())),
        supported_reasoning_levels: overrides
            .and_then(|o| o.supported_reasoning_levels.clone())
            .unwrap_or_else(|| {
                if is_reasoning {
                    default_reasoning_levels()
                } else {
                    Vec::new()
                }
            }),
        supports_reasoning_summary_parameter: overrides
            .and_then(|o| o.supports_reasoning_summary_parameter)
            .unwrap_or(is_reasoning),
        default_reasoning_summary: overrides
            .and_then(|o| o.default_reasoning_summary.clone())
            .unwrap_or_else(|| {
                if is_reasoning {
                    "auto".to_owned()
                } else {
                    "none".to_owned()
                }
            }),
        supports_reasoning_effort_updates: overrides
            .and_then(|o| o.supports_reasoning_effort_updates)
            .unwrap_or(is_reasoning),
        context_window: overrides
            .and_then(|o| o.context_window)
            .unwrap_or(default_context_window),
        effective_context_window_percent: overrides
            .and_then(|o| o.effective_context_window_percent)
            .unwrap_or(95),
        truncation_policy: overrides
            .and_then(|o| o.truncation_policy.clone())
            .unwrap_or_else(|| TruncationPolicyCapability {
                mode: "tokens".to_owned(),
                limit: 10_000,
            }),
        shell_type: overrides
            .and_then(|o| o.shell_type.clone())
            .unwrap_or_else(|| "shell_command".to_owned()),
        apply_patch_tool_type: overrides
            .and_then(|o| o.apply_patch_tool_type.clone())
            .or(default_apply_patch),
        web_search_tool_type: overrides
            .and_then(|o| o.web_search_tool_type.clone())
            .unwrap_or_else(|| {
                if is_gpt5_or_6 {
                    "text_and_image".to_owned()
                } else {
                    "text".to_owned()
                }
            }),
        supports_search_tool: overrides
            .and_then(|o| o.supports_search_tool)
            .unwrap_or(true),
        supports_parallel_tool_calls: overrides
            .and_then(|o| o.supports_parallel_tool_calls)
            .unwrap_or(true),
        input_modalities: overrides
            .and_then(|o| o.input_modalities.clone())
            .unwrap_or_else(|| vec!["text".to_owned(), "image".to_owned()]),
        supports_image_detail_original: overrides
            .and_then(|o| o.supports_image_detail_original)
            .unwrap_or(is_gpt5_or_6),
        support_verbosity: overrides
            .and_then(|o| o.support_verbosity)
            .unwrap_or(is_gpt5_or_6),
        default_verbosity: overrides
            .and_then(|o| o.default_verbosity.clone())
            .or_else(|| is_gpt5_or_6.then(|| "medium".to_owned())),
        use_responses_lite: overrides
            .and_then(|o| o.use_responses_lite)
            .unwrap_or(false),
    }
}
