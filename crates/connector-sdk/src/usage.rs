//! Pure upstream-interface usage normalization into host-owned token counters.

use serde::{Deserialize, Serialize};
use serde_json::Value;

pub const MAX_USAGE_BYTES: usize = 2 * 1024 * 1024;
pub const MAX_OBSERVER_INTERFACE_BYTES: usize = 64;

#[derive(Clone, Copy, Debug, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum UsageFormat {
    OpenAiChatCompletions,
    OpenAiResponses,
    OpenAiImages,
    AnthropicMessages,
}

#[derive(Clone, Debug, Serialize, Deserialize, PartialEq, Eq)]
#[serde(tag = "parser", rename_all = "snake_case", deny_unknown_fields)]
pub enum ObservationPlan {
    General { format: UsageFormat },
    Native { interface: String },
}

impl ObservationPlan {
    pub fn validate_bounds(&self) -> bool {
        match self {
            Self::General { .. } => true,
            Self::Native { interface } => valid_interface(interface),
        }
    }
}

/// Input totals include cache reads and writes; output totals include reasoning.
/// Cache and reasoning counters are subsets, not additional total tokens.
/// The host retains its existing additional cache-write pricing policy; this
/// contract supplies counts, never prices or settlement instructions.
#[derive(Clone, Copy, Debug, Serialize, Deserialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct CanonicalUsage {
    pub input_tokens: i64,
    pub cached_input_tokens: i64,
    pub cache_write_tokens: i64,
    pub output_tokens: i64,
    pub reasoning_tokens: i64,
}

impl CanonicalUsage {
    pub fn validate(&self) -> bool {
        self.input_tokens >= 0
            && self.cached_input_tokens >= 0
            && self.cache_write_tokens >= 0
            && self.output_tokens >= 0
            && self.reasoning_tokens >= 0
            && self.cached_input_tokens <= self.input_tokens
            && self.cache_write_tokens <= self.input_tokens
            && self.reasoning_tokens <= self.output_tokens
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ParsedGeneralUsage {
    pub usage: CanonicalUsage,
    pub was_clamped: bool,
}

/// Takes ownership without copying attribution or other large nested fields.
/// A null counter clears earlier usage only if no other envelope supplies it.
pub fn take_general_usage(mut event: Value) -> Option<Value> {
    let mut fallback = None;
    for envelope in [None, Some("response"), Some("message")] {
        let parent = match envelope {
            Some(key) => event.get_mut(key),
            None => Some(&mut event),
        };
        if let Some(usage) = parent.and_then(|v| v.get_mut("usage")) {
            if !usage.is_null() {
                return Some(usage.take());
            }
            fallback = Some(Value::Null);
        }
    }
    fallback
}

pub fn is_terminal_usage_event(format: UsageFormat, value: &Value) -> bool {
    match format {
        UsageFormat::OpenAiChatCompletions => value
            .get("choices")
            .and_then(Value::as_array)
            .is_some_and(|choices| {
                // OpenAI emits a final usage-only chunk with `choices: []`,
                // while DeepSeek-compatible streams may attach usage to the
                // chunk carrying `finish_reason`. Treat both as terminal
                // usage summaries so a later OpenAI summary supersedes an
                // earlier finish-chunk value.
                choices.is_empty()
                    || choices.iter().any(|choice| {
                        choice
                            .get("finish_reason")
                            .is_some_and(|reason| !reason.is_null())
                    })
            }),
        UsageFormat::OpenAiResponses => {
            matches!(
                value.get("type").and_then(Value::as_str),
                Some(
                    "response.completed"
                        | "response.failed"
                        | "response.incomplete"
                        | "response.cancelled"
                )
            )
        }
        UsageFormat::OpenAiImages | UsageFormat::AnthropicMessages => false,
    }
}

/// Cumulative counters belong to one upstream attempt, never to the connector.
#[derive(Clone)]
pub struct GeneralUsageObserver {
    format: UsageFormat,
    counters: AnthropicUsageSnapshot,
}

impl GeneralUsageObserver {
    #[must_use]
    pub fn new(format: UsageFormat) -> Self {
        Self {
            format,
            counters: AnthropicUsageSnapshot::default(),
        }
    }

    pub fn reset(&mut self) {
        self.counters = AnthropicUsageSnapshot::default();
    }

    pub fn observe(&mut self, usage: &Value) -> Option<ParsedGeneralUsage> {
        if self.format == UsageFormat::AnthropicMessages {
            return self
                .counters
                .observe(usage)
                .map(|usage| ParsedGeneralUsage {
                    usage,
                    was_clamped: false,
                });
        }
        parse_general_usage_with_diagnostics(self.format, usage)
    }
}

#[derive(Clone)]
struct AnthropicUsageSnapshot {
    input: Option<i64>,
    cached: Option<i64>,
    written: Option<i64>,
    output: Option<i64>,
}

impl Default for AnthropicUsageSnapshot {
    fn default() -> Self {
        Self {
            input: None,
            cached: Some(0),
            written: Some(0),
            output: None,
        }
    }
}

impl AnthropicUsageSnapshot {
    fn observe(&mut self, value: &Value) -> Option<CanonicalUsage> {
        if !value.is_object() {
            self.input = None;
            self.cached = None;
            self.written = None;
            self.output = None;
            return None;
        }
        // Anthropic stream counters are cumulative snapshots, not increments.
        for (key, required, counter) in [
            ("input_tokens", true, &mut self.input),
            ("cache_read_input_tokens", false, &mut self.cached),
            ("cache_creation_input_tokens", false, &mut self.written),
            ("output_tokens", true, &mut self.output),
        ] {
            if let Some(value) = value.get(key) {
                if !required && value.is_null() {
                    continue;
                }
                *counter = token(Some(value));
            }
        }
        Some(CanonicalUsage {
            input_tokens: self
                .input?
                .checked_add(self.cached?)?
                .checked_add(self.written?)?,
            cached_input_tokens: self.cached?,
            cache_write_tokens: self.written?,
            output_tokens: self.output?,
            reasoning_tokens: 0,
        })
    }
}

pub fn parse_general_usage(format: UsageFormat, usage: &Value) -> Option<CanonicalUsage> {
    parse_general_usage_with_diagnostics(format, usage).map(|parsed| parsed.usage)
}

pub fn parse_general_usage_with_diagnostics(
    format: UsageFormat,
    usage: &Value,
) -> Option<ParsedGeneralUsage> {
    if !usage.is_object() {
        return None;
    }
    let mut parsed = match format {
        UsageFormat::AnthropicMessages => AnthropicUsageSnapshot::default().observe(usage)?,
        UsageFormat::OpenAiChatCompletions
        | UsageFormat::OpenAiResponses
        | UsageFormat::OpenAiImages => {
            let (input, output, input_details, output_details) = match format {
                UsageFormat::OpenAiChatCompletions => (
                    "prompt_tokens",
                    "completion_tokens",
                    "prompt_tokens_details",
                    "completion_tokens_details",
                ),
                _ => (
                    "input_tokens",
                    "output_tokens",
                    "input_tokens_details",
                    "output_tokens_details",
                ),
            };
            let input_details = details(usage, input_details).ok()?;
            let output_details = details(usage, output_details).ok()?;
            let nested_cached = detail_token(input_details, "cached_tokens").ok()?;
            let cached = if format == UsageFormat::OpenAiChatCompletions {
                let hit = optional_token(usage, "prompt_cache_hit_tokens").ok()?;
                optional_token(usage, "prompt_cache_miss_tokens").ok()?;
                hit.or(nested_cached)
            } else {
                nested_cached
            };
            let written = detail_token(input_details, "cache_write_tokens").ok()?;
            let creation = detail_token(input_details, "cache_creation_tokens").ok()?;
            CanonicalUsage {
                input_tokens: token(usage.get(input))?,
                cached_input_tokens: cached.unwrap_or(0),
                cache_write_tokens: written.or(creation).unwrap_or(0),
                output_tokens: token(usage.get(output))?,
                reasoning_tokens: detail_token(output_details, "reasoning_tokens")
                    .ok()?
                    .unwrap_or(0),
            }
        }
    };
    if parsed.input_tokens < 0
        || parsed.cached_input_tokens < 0
        || parsed.cache_write_tokens < 0
        || parsed.output_tokens < 0
        || parsed.reasoning_tokens < 0
    {
        return None;
    }
    let mut was_clamped = false;
    if parsed.cached_input_tokens > parsed.input_tokens {
        parsed.cached_input_tokens = parsed.input_tokens;
        was_clamped = true;
    }
    if parsed.cache_write_tokens > parsed.input_tokens {
        parsed.cache_write_tokens = parsed.input_tokens;
        was_clamped = true;
    }
    if parsed.reasoning_tokens > parsed.output_tokens {
        parsed.reasoning_tokens = parsed.output_tokens;
        was_clamped = true;
    }
    parsed.validate().then_some(ParsedGeneralUsage {
        usage: parsed,
        was_clamped,
    })
}

fn valid_interface(interface: &str) -> bool {
    !interface.is_empty()
        && interface.len() <= MAX_OBSERVER_INTERFACE_BYTES
        && interface.bytes().all(|byte| {
            byte.is_ascii_lowercase() || byte.is_ascii_digit() || b"_-./".contains(&byte)
        })
        && interface.as_bytes()[0].is_ascii_lowercase()
}

fn token(value: Option<&Value>) -> Option<i64> {
    value?.as_i64().filter(|value| *value >= 0)
}

fn optional_token(usage: &Value, key: &str) -> Result<Option<i64>, ()> {
    match usage.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(value) => token(Some(value)).map(Some).ok_or(()),
    }
}

fn details<'a>(usage: &'a Value, key: &str) -> Result<Option<&'a Value>, ()> {
    match usage.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(value) if value.is_object() => Ok(Some(value)),
        Some(_) => Err(()),
    }
}

fn detail_token(details: Option<&Value>, key: &str) -> Result<Option<i64>, ()> {
    details.map_or(Ok(None), |details| optional_token(details, key))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn inclusive_openai_totals_and_legacy_alias_precedence_are_preserved() {
        let usage = json!({
            "prompt_tokens":100,"completion_tokens":30,
            "prompt_cache_hit_tokens":40,"prompt_cache_miss_tokens":60,
            "prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":20,"cache_creation_tokens":10},
            "completion_tokens_details":{"reasoning_tokens":8}
        });
        assert_eq!(
            parse_general_usage(UsageFormat::OpenAiChatCompletions, &usage),
            Some(CanonicalUsage {
                input_tokens: 100,
                cached_input_tokens: 40,
                cache_write_tokens: 20,
                output_tokens: 30,
                reasoning_tokens: 8
            })
        );
        for format in [UsageFormat::OpenAiResponses, UsageFormat::OpenAiImages] {
            let usage = json!({"input_tokens":100,"output_tokens":30,
                "input_tokens_details":{"cached_tokens":40,"cache_creation_tokens":20},
                "output_tokens_details":{"reasoning_tokens":8}});
            assert_eq!(
                parse_general_usage(format, &usage),
                Some(CanonicalUsage {
                    input_tokens: 100,
                    cached_input_tokens: 40,
                    cache_write_tokens: 20,
                    output_tokens: 30,
                    reasoning_tokens: 8
                })
            );
        }
    }

    #[test]
    fn cache_details_never_guess_the_upstream_interface() {
        let usage = json!({"input_tokens":2,"output_tokens":4,
            "cache_read_input_tokens":90,"cache_creation_input_tokens":10});
        assert_eq!(
            parse_general_usage(UsageFormat::AnthropicMessages, &usage),
            Some(CanonicalUsage {
                input_tokens: 102,
                cached_input_tokens: 90,
                cache_write_tokens: 10,
                output_tokens: 4,
                reasoning_tokens: 0
            })
        );
        assert_eq!(
            parse_general_usage(UsageFormat::OpenAiResponses, &usage),
            Some(CanonicalUsage {
                input_tokens: 2,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 4,
                reasoning_tokens: 0
            })
        );
        assert!(parse_general_usage(UsageFormat::OpenAiChatCompletions, &usage).is_none());
    }

    #[test]
    fn malformed_or_overflowing_counters_are_unknown() {
        for malformed in [json!(-1), json!(1.5), json!("2"), json!(u64::MAX)] {
            for key in [
                "input_tokens",
                "output_tokens",
                "cache_read_input_tokens",
                "cache_creation_input_tokens",
            ] {
                let mut usage = json!({"input_tokens":2,"output_tokens":4});
                usage[key] = malformed.clone();
                assert!(parse_general_usage(UsageFormat::AnthropicMessages, &usage).is_none());
            }
            let mut usage = json!({"prompt_tokens":100,"completion_tokens":30,
                "prompt_tokens_details":{"cached_tokens":40}});
            usage["prompt_cache_hit_tokens"] = malformed.clone();
            assert!(parse_general_usage(UsageFormat::OpenAiChatCompletions, &usage).is_none());
        }
        // Required totals still reject null.
        for key in ["input_tokens", "output_tokens"] {
            let mut usage = json!({"input_tokens":2,"output_tokens":4});
            usage[key] = json!(null);
            assert!(parse_general_usage(UsageFormat::AnthropicMessages, &usage).is_none());
        }
        let usage = json!({"input_tokens":i64::MAX,"output_tokens":1,"cache_read_input_tokens":1});
        assert!(parse_general_usage(UsageFormat::AnthropicMessages, &usage).is_none());
        assert!(
            parse_general_usage(UsageFormat::OpenAiResponses, &json!({"input_tokens":1})).is_none()
        );
    }

    #[test]
    fn null_optional_and_detail_fields_default_to_zero() {
        let anthropic = json!({
            "input_tokens": 10,
            "output_tokens": 5,
            "cache_read_input_tokens": null,
            "cache_creation_input_tokens": null
        });
        assert_eq!(
            parse_general_usage_with_diagnostics(UsageFormat::AnthropicMessages, &anthropic),
            Some(ParsedGeneralUsage {
                usage: CanonicalUsage {
                    input_tokens: 10,
                    cached_input_tokens: 0,
                    cache_write_tokens: 0,
                    output_tokens: 5,
                    reasoning_tokens: 0,
                },
                was_clamped: false,
            })
        );

        let chat = json!({
            "prompt_tokens": 100,
            "completion_tokens": 30,
            "prompt_cache_hit_tokens": null,
            "prompt_cache_miss_tokens": null,
            "prompt_tokens_details": {
                "cached_tokens": null,
                "cache_write_tokens": null,
                "cache_creation_tokens": null
            },
            "completion_tokens_details": {
                "reasoning_tokens": null
            }
        });
        assert_eq!(
            parse_general_usage_with_diagnostics(UsageFormat::OpenAiChatCompletions, &chat),
            Some(ParsedGeneralUsage {
                usage: CanonicalUsage {
                    input_tokens: 100,
                    cached_input_tokens: 0,
                    cache_write_tokens: 0,
                    output_tokens: 30,
                    reasoning_tokens: 0,
                },
                was_clamped: false,
            })
        );
    }

    #[test]
    fn subset_counters_exceeding_totals_are_clamped_with_diagnostic_flag() {
        let cached_over = json!({
            "input_tokens": 10,
            "output_tokens": 5,
            "input_tokens_details": {"cached_tokens": 15}
        });
        assert_eq!(
            parse_general_usage_with_diagnostics(UsageFormat::OpenAiResponses, &cached_over),
            Some(ParsedGeneralUsage {
                usage: CanonicalUsage {
                    input_tokens: 10,
                    cached_input_tokens: 10,
                    cache_write_tokens: 0,
                    output_tokens: 5,
                    reasoning_tokens: 0,
                },
                was_clamped: true,
            })
        );

        let write_over = json!({
            "input_tokens": 10,
            "output_tokens": 5,
            "input_tokens_details": {"cache_write_tokens": 12}
        });
        assert_eq!(
            parse_general_usage_with_diagnostics(UsageFormat::OpenAiResponses, &write_over),
            Some(ParsedGeneralUsage {
                usage: CanonicalUsage {
                    input_tokens: 10,
                    cached_input_tokens: 0,
                    cache_write_tokens: 10,
                    output_tokens: 5,
                    reasoning_tokens: 0,
                },
                was_clamped: true,
            })
        );

        let reasoning_over = json!({
            "input_tokens": 10,
            "output_tokens": 5,
            "output_tokens_details": {"reasoning_tokens": 9}
        });
        assert_eq!(
            parse_general_usage_with_diagnostics(UsageFormat::OpenAiResponses, &reasoning_over),
            Some(ParsedGeneralUsage {
                usage: CanonicalUsage {
                    input_tokens: 10,
                    cached_input_tokens: 0,
                    cache_write_tokens: 0,
                    output_tokens: 5,
                    reasoning_tokens: 5,
                },
                was_clamped: true,
            })
        );
    }

    #[test]
    fn canonical_contract_preserves_existing_individual_subset_invariants() {
        let usage = CanonicalUsage {
            input_tokens: 5,
            cached_input_tokens: 4,
            cache_write_tokens: 4,
            output_tokens: 3,
            reasoning_tokens: 2,
        };
        assert!(usage.validate());
        assert!(
            !CanonicalUsage {
                reasoning_tokens: 4,
                ..usage
            }
            .validate()
        );
    }

    #[test]
    fn observation_interface_is_bounded_and_counter_only() {
        for interface in ["", "../provider", "Provider", "provider path"] {
            assert!(
                !ObservationPlan::Native {
                    interface: interface.into()
                }
                .validate_bounds()
            );
        }
        assert!(
            !ObservationPlan::Native {
                interface: "a".repeat(MAX_OBSERVER_INTERFACE_BYTES + 1)
            }
            .validate_bounds()
        );
        assert!(
            serde_json::from_value::<ObservationPlan>(
                json!({"parser":"general","format":"anthropic_messages","cost":1})
            )
            .is_err()
        );
        assert!(
            serde_json::from_value::<crate::Observation>(json!({"usage":null,"cost_amount":1}))
                .is_err()
        );
        assert_eq!(
            parse_general_usage(
                UsageFormat::OpenAiResponses,
                &json!({
                    "input_tokens":1,"output_tokens":2,"irrelevant":"x".repeat(MAX_USAGE_BYTES)
                })
            ),
            Some(CanonicalUsage {
                input_tokens: 1,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 2,
                reasoning_tokens: 0,
            })
        );
    }

    #[test]
    fn large_usage_with_attribution_items_parses_cleanly() {
        let mut items = serde_json::Map::new();
        for i in 0..1200 {
            items.insert(
                format!("item_{i:04}"),
                json!({
                    "input_tokens": 100,
                    "output_tokens": 50,
                    "metadata": "a".repeat(80),
                }),
            );
        }
        let usage = json!({
            "input_tokens": 120_000,
            "input_tokens_details": {"cached_tokens": 90_000},
            "output_tokens": 4_500,
            "output_tokens_details": {"reasoning_tokens": 1_200},
            "total_tokens": 124_500,
            "attribution": {"items": items},
        });
        assert!(serde_json::to_vec(&usage).unwrap().len() > 100 * 1024);
        assert_eq!(
            parse_general_usage(UsageFormat::OpenAiResponses, &usage),
            Some(CanonicalUsage {
                input_tokens: 120_000,
                cached_input_tokens: 90_000,
                cache_write_tokens: 0,
                output_tokens: 4_500,
                reasoning_tokens: 1_200,
            })
        );
    }
}
