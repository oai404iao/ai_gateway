//! Bounded client and parser for the externally maintained models.dev catalog.

use std::{
    collections::{BTreeMap, HashSet},
    fmt::Write,
};

use chrono::{DateTime, Utc};
use futures_util::StreamExt;
use reqwest::{Url, redirect::Policy};
use rust_decimal::Decimal;
use serde::Serialize;
use serde_json::{Map, Value, json};
use sha2::{Digest, Sha256};
use thiserror::Error;
use uuid::Uuid;

use crate::domain::{
    AdvancedBilling, LongContextTier, ModelsSyncSettings, ServiceTierConfig, normalize_service_tier,
};

#[derive(Clone)]
pub struct ModelsDevClient {
    client: reqwest::Client,
    api_url_override: Option<Url>,
}

impl ModelsDevClient {
    pub fn new() -> Result<Self, ModelsDevError> {
        let client = reqwest::Client::builder()
            .redirect(Policy::none())
            .build()
            .map_err(|_| ModelsDevError::InvalidConfiguration)?;
        Ok(Self {
            client,
            api_url_override: None,
        })
    }

    /// Direct integration tests to a local catalog without changing persisted HTTPS policy.
    #[doc(hidden)]
    pub fn with_api_url_override(url: Url) -> Result<Self, ModelsDevError> {
        Ok(Self {
            api_url_override: Some(url),
            ..Self::new()?
        })
    }

    pub async fn fetch_catalog(
        &self,
        settings: &ModelsSyncSettings,
        provider_ids: &[String],
    ) -> Result<ModelsDevCatalog, ModelsDevError> {
        let selected_providers = provider_ids.iter().collect::<HashSet<_>>();
        let response = self
            .client
            .get(
                self.api_url_override
                    .as_ref()
                    .unwrap_or(settings.api_url())
                    .clone(),
            )
            .timeout(settings.request_timeout())
            .header("accept", "application/json")
            .send()
            .await
            .map_err(|_| ModelsDevError::Unavailable)?;
        if !response.status().is_success() {
            return Err(ModelsDevError::Unavailable);
        }
        let mut body = Vec::new();
        let mut stream = response.bytes_stream();
        while let Some(chunk) = stream.next().await {
            let chunk = chunk.map_err(|_| ModelsDevError::Unavailable)?;
            if body
                .len()
                .checked_add(chunk.len())
                .is_none_or(|length| length > settings.max_response_bytes())
            {
                return Err(ModelsDevError::ResponseTooLarge);
            }
            body.extend_from_slice(&chunk);
        }
        let document: Value =
            serde_json::from_slice(&body).map_err(|_| ModelsDevError::InvalidCatalog)?;
        parse_catalog(
            document,
            &selected_providers,
            settings.max_model_metadata_bytes(),
        )
    }
}

#[derive(Clone, Serialize)]
pub struct ModelsDevCatalog {
    pub fetched_at: DateTime<Utc>,
    pub models: Vec<ModelsDevModel>,
    pub excluded_missing_prices: usize,
    pub excluded_invalid_models: usize,
    pub excluded_oversized_metadata: usize,
}

impl ModelsDevCatalog {
    pub fn find(&self, provider_id: &str, model_id: &str) -> Option<&ModelsDevModel> {
        self.models
            .iter()
            .find(|model| model.provider_id == provider_id && model.model_id == model_id)
    }
}

#[derive(Clone, Serialize)]
pub struct ModelsDevModel {
    pub provider_id: String,
    pub provider_name: String,
    pub model_id: String,
    pub display_name: String,
    pub input_unit_price: Decimal,
    pub cached_input_unit_price: Decimal,
    pub cache_write_unit_price: Decimal,
    pub output_unit_price: Decimal,
    pub advanced_billing: AdvancedBilling,
    #[serde(skip_serializing)]
    pub source_payload: Value,
}

impl ModelsDevModel {
    /// Binds the published preview fields to one active local model revision or its absence.
    pub fn preview_token(&self, local: Option<(Uuid, DateTime<Utc>)>) -> String {
        let bytes = serde_json::to_vec(&("model-sync-v1", self, local))
            .expect("catalog preview fields serialize");
        let mut token = String::with_capacity(64);
        for byte in Sha256::digest(bytes) {
            write!(token, "{byte:02x}").expect("writing to a String cannot fail");
        }
        token
    }
}

fn parse_catalog(
    document: Value,
    selected_providers: &HashSet<&String>,
    max_model_metadata_bytes: usize,
) -> Result<ModelsDevCatalog, ModelsDevError> {
    let providers = document.as_object().ok_or(ModelsDevError::InvalidCatalog)?;
    let mut models = Vec::new();
    let mut identities = HashSet::new();
    let mut excluded_missing_prices = 0;
    let mut excluded_invalid_models = 0;
    let mut excluded_oversized_metadata = 0;

    for (provider_key, provider) in providers {
        let Some(provider_object) = provider.as_object() else {
            continue;
        };
        let provider_id = provider_object
            .get("id")
            .and_then(Value::as_str)
            .unwrap_or(provider_key)
            .to_owned();
        if !selected_providers.is_empty() && !selected_providers.contains(&provider_id) {
            continue;
        }
        let provider_name = provider_object
            .get("name")
            .and_then(Value::as_str)
            .unwrap_or(&provider_id)
            .to_owned();
        let Some(provider_models) = provider_object.get("models").and_then(Value::as_object) else {
            continue;
        };
        for (model_key, model) in provider_models {
            let Some(model_object) = model.as_object() else {
                excluded_invalid_models += 1;
                continue;
            };
            let model_id = model_object
                .get("id")
                .and_then(Value::as_str)
                .unwrap_or(model_key)
                .to_owned();
            let display_name = model_object
                .get("name")
                .and_then(Value::as_str)
                .unwrap_or(&model_id)
                .to_owned();
            if provider_id.is_empty()
                || provider_id.len() > 200
                || provider_name.is_empty()
                || provider_name.len() > 200
                || model_id.is_empty()
                || model_id.len() > 300
                || display_name.is_empty()
                || display_name.len() > 300
                || !identities.insert((provider_id.clone(), model_id.clone()))
            {
                excluded_invalid_models += 1;
                continue;
            }
            let Some(cost) = model_object.get("cost").and_then(Value::as_object) else {
                excluded_missing_prices += 1;
                continue;
            };
            let (Some(input_unit_price), Some(output_unit_price)) =
                (decimal(cost.get("input")), decimal(cost.get("output")))
            else {
                excluded_missing_prices += 1;
                continue;
            };
            let cached_input_unit_price = decimal(cost.get("cache_read")).unwrap_or(Decimal::ZERO);
            let cache_write_unit_price = decimal(cost.get("cache_write")).unwrap_or(Decimal::ZERO);
            if [
                &input_unit_price,
                &cached_input_unit_price,
                &cache_write_unit_price,
                &output_unit_price,
            ]
            .into_iter()
            .any(Decimal::is_sign_negative)
            {
                excluded_invalid_models += 1;
                continue;
            }
            let advanced_billing = match parse_advanced_billing(model_object, cost) {
                Ok(value) => value,
                Err(()) => {
                    excluded_invalid_models += 1;
                    continue;
                }
            };
            let source_payload = json!({
                "source": "models.dev",
                "provider_id": provider_id,
                "provider_name": provider_name,
                "model": model,
            });
            if serde_json::to_vec(&source_payload)
                .is_ok_and(|encoded| encoded.len() <= max_model_metadata_bytes)
            {
                models.push(ModelsDevModel {
                    provider_id: provider_id.clone(),
                    provider_name: provider_name.clone(),
                    model_id,
                    display_name,
                    input_unit_price,
                    cached_input_unit_price,
                    cache_write_unit_price,
                    output_unit_price,
                    advanced_billing,
                    source_payload,
                });
            } else {
                excluded_oversized_metadata += 1;
            }
        }
    }
    models.sort_by(|left, right| {
        (&left.provider_id, &left.model_id).cmp(&(&right.provider_id, &right.model_id))
    });
    Ok(ModelsDevCatalog {
        fetched_at: Utc::now(),
        models,
        excluded_missing_prices,
        excluded_invalid_models,
        excluded_oversized_metadata,
    })
}

fn parse_advanced_billing(
    model: &Map<String, Value>,
    cost: &Map<String, Value>,
) -> Result<AdvancedBilling, ()> {
    let long_context_tiers = match cost.get("tiers") {
        Some(Value::Array(tiers)) if !tiers.is_empty() => {
            let mut parsed = tiers
                .iter()
                .map(parse_context_tier)
                .collect::<Result<Vec<_>, _>>()?;
            parsed.sort_unstable_by_key(|tier| tier.input_tokens_threshold);
            if parsed
                .windows(2)
                .any(|pair| pair[0].input_tokens_threshold == pair[1].input_tokens_threshold)
            {
                return Err(());
            }
            parsed
        }
        Some(Value::Array(_)) | None => match cost.get("context_over_200k") {
            Some(value) if cost.get("tiers").is_none() => {
                vec![parse_legacy_context_tier(value)?]
            }
            Some(_) | None => Vec::new(),
        },
        Some(_) => return Err(()),
    };
    Ok(AdvancedBilling {
        long_context_tiers,
        service_tiers: parse_service_tiers(model, cost),
        ..AdvancedBilling::default()
    })
}

/// Converts models.dev modes such as OpenAI's `fast` mode into per-model
/// `service_tiers` entries when the tier ID is valid (`^[a-z][a-z0-9_-]{0,31}$`)
/// and every token price supported by the gateway changes by one uniform
/// positive ratio. Optional, malformed, invalid-ID, or non-uniform mode
/// pricing is ignored without excluding the base model, and no implicit
/// `default = 1` entry is synthesized when models.dev does not declare one.
fn parse_service_tiers(
    model: &Map<String, Value>,
    base_cost: &Map<String, Value>,
) -> Vec<ServiceTierConfig> {
    let Some(modes) = model
        .get("experimental")
        .and_then(Value::as_object)
        .and_then(|experimental| experimental.get("modes"))
        .and_then(Value::as_object)
    else {
        return Vec::new();
    };

    let mut service_tiers = BTreeMap::<String, Option<Decimal>>::new();
    for mode in modes.values() {
        let Some(mode) = mode.as_object() else {
            continue;
        };
        let Some(service_tier) = mode
            .get("provider")
            .and_then(Value::as_object)
            .and_then(|provider| provider.get("body"))
            .and_then(Value::as_object)
            .and_then(|body| body.get("service_tier"))
            .and_then(Value::as_str)
            .and_then(normalize_service_tier)
        else {
            continue;
        };
        let Some(mode_cost) = mode.get("cost").and_then(Value::as_object) else {
            continue;
        };
        let Some(multiplier) =
            uniform_billing_multiplier(base_cost, mode_cost).filter(|ratio| *ratio > Decimal::ZERO)
        else {
            continue;
        };

        service_tiers
            .entry(service_tier)
            .and_modify(|existing| {
                if existing.is_some_and(|value| value != multiplier) {
                    *existing = None;
                }
            })
            .or_insert(Some(multiplier));
    }

    service_tiers
        .into_iter()
        .filter_map(|(id, multiplier)| {
            multiplier.map(|multiplier| ServiceTierConfig {
                id,
                enabled: true,
                multiplier,
                description: None,
            })
        })
        .collect()
}

fn uniform_billing_multiplier(
    base_cost: &Map<String, Value>,
    mode_cost: &Map<String, Value>,
) -> Option<Decimal> {
    let mut multiplier = None;
    for key in ["input", "output", "cache_read", "cache_write"] {
        let required = matches!(key, "input" | "output");
        let base_price = if required {
            decimal(base_cost.get(key))?
        } else {
            decimal(base_cost.get(key)).unwrap_or(Decimal::ZERO)
        };
        let mode_price = if required {
            decimal(mode_cost.get(key))?
        } else {
            decimal(mode_cost.get(key)).unwrap_or(Decimal::ZERO)
        };
        if base_price.is_sign_negative() || mode_price.is_sign_negative() {
            return None;
        }
        if base_price == Decimal::ZERO {
            if mode_price != Decimal::ZERO {
                return None;
            }
            continue;
        }
        let ratio = mode_price.checked_div(base_price)?;
        if multiplier.is_some_and(|value| value != ratio) {
            return None;
        }
        multiplier = Some(ratio);
    }
    multiplier
}

fn parse_context_tier(value: &Value) -> Result<LongContextTier, ()> {
    let object = value.as_object().ok_or(())?;
    let tier = object.get("tier").and_then(Value::as_object).ok_or(())?;
    if tier
        .get("type")
        .and_then(Value::as_str)
        .is_some_and(|kind| kind != "context")
    {
        return Err(());
    }
    let threshold = tier
        .get("size")
        .and_then(Value::as_i64)
        .filter(|size| *size > 0)
        .ok_or(())?;
    parse_long_context_prices(object, threshold)
}

fn parse_legacy_context_tier(value: &Value) -> Result<LongContextTier, ()> {
    parse_long_context_prices(value.as_object().ok_or(())?, 200_000)
}

fn parse_long_context_prices(
    object: &Map<String, Value>,
    threshold: i64,
) -> Result<LongContextTier, ()> {
    let input_unit_price = decimal(object.get("input")).ok_or(())?;
    let output_unit_price = decimal(object.get("output")).ok_or(())?;
    let cached_input_unit_price = decimal(object.get("cache_read")).unwrap_or(Decimal::ZERO);
    let cache_write_unit_price = decimal(object.get("cache_write")).unwrap_or(Decimal::ZERO);
    if [
        input_unit_price,
        cached_input_unit_price,
        cache_write_unit_price,
        output_unit_price,
    ]
    .into_iter()
    .any(|price| price.is_sign_negative())
    {
        return Err(());
    }
    Ok(LongContextTier {
        input_tokens_threshold: threshold,
        input_unit_price,
        cached_input_unit_price,
        cache_write_unit_price,
        output_unit_price: Some(output_unit_price),
    })
}

fn decimal(value: Option<&Value>) -> Option<Decimal> {
    let value = value?;
    match value {
        Value::Number(number) => number.to_string().parse().ok(),
        Value::String(string) => string.parse().ok(),
        _ => None,
    }
}

#[derive(Debug, Error)]
pub enum ModelsDevError {
    #[error("models.dev client configuration is invalid")]
    InvalidConfiguration,
    #[error("models.dev is unavailable")]
    Unavailable,
    #[error("models.dev response exceeds the configured limit")]
    ResponseTooLarge,
    #[error("models.dev returned an invalid catalog")]
    InvalidCatalog,
}

#[cfg(test)]
mod tests {
    use std::{collections::HashSet, time::Duration};

    use axum::{Router, routing::get};
    use serde_json::json;

    use super::{ModelsDevClient, ModelsDevError, ModelsSyncSettings, parse_catalog};

    #[tokio::test]
    async fn shared_client_uses_each_requests_url_timeout_and_size_limits() {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let address = listener.local_addr().unwrap();
        let router = Router::new()
            .route("/empty", get(|| async { "{}" }))
            .route(
                "/catalog",
                get(|| async {
                    r#"{"provider":{"models":{"model":{"cost":{"input":1,"output":2}}}}}"#
                }),
            )
            .route(
                "/slow",
                get(|| async {
                    tokio::time::sleep(Duration::from_secs(2)).await;
                    "{}"
                }),
            );
        let server = tokio::spawn(async move { axum::serve(listener, router).await.unwrap() });
        let client = ModelsDevClient::new().unwrap();
        let settings = |path, timeout, response, metadata| {
            ModelsSyncSettings::new(
                format!("http://{address}/{path}").parse().unwrap(),
                timeout,
                response,
                metadata,
                1,
            )
        };
        let timeout = Duration::from_secs(5);
        let empty = settings("empty", timeout, 1024, 1024);
        assert!(
            client
                .fetch_catalog(&empty, &[])
                .await
                .unwrap()
                .models
                .is_empty()
        );
        let catalog = settings("catalog", timeout, 1024, 1024);
        assert!(
            client
                .fetch_catalog(&catalog, &[])
                .await
                .unwrap()
                .find("provider", "model")
                .is_some()
        );
        let small_response = settings("catalog", timeout, 1, 1024);
        assert!(matches!(
            client.fetch_catalog(&small_response, &[]).await,
            Err(ModelsDevError::ResponseTooLarge)
        ));
        let small_metadata = settings("catalog", timeout, 1024, 1);
        assert_eq!(
            client
                .fetch_catalog(&small_metadata, &[])
                .await
                .unwrap()
                .excluded_oversized_metadata,
            1
        );
        let short_timeout = settings("slow", Duration::from_secs(1), 1024, 1024);
        assert!(matches!(
            client.fetch_catalog(&short_timeout, &[]).await,
            Err(ModelsDevError::Unavailable)
        ));
        server.abort();
    }

    #[test]
    fn parser_keeps_only_complete_nonnegative_priced_models() {
        let catalog = parse_catalog(
            json!({
                "provider": {
                    "id": "provider",
                    "name": "Provider",
                    "models": {
                        "complete": {
                            "id": "complete",
                            "name": "Complete",
                            "cost": {
                                "input": 1,
                                "output": 2,
                                "tiers": [
                                    {
                                        "input": 3,
                                        "output": 4,
                                        "cache_read": 0.3,
                                        "cache_write": 0.6,
                                        "tier": {"type": "context", "size": 32000}
                                    },
                                    {
                                        "input": 5,
                                        "output": 6,
                                        "cache_read": 0.5,
                                        "tier": {"type": "context", "size": 128000}
                                    }
                                ],
                                "context_over_200k": {
                                    "input": 99,
                                    "output": 99
                                }
                            },
                            "experimental": {
                                "modes": {
                                    "fast": {
                                        "cost": {
                                            "input": 2,
                                            "output": 4
                                        },
                                        "provider": {
                                            "body": {
                                                "service_tier": "priority"
                                            }
                                        }
                                    }
                                }
                            }
                        },
                        "missing": {
                            "id": "missing",
                            "cost": {"input": 1}
                        },
                        "negative": {
                            "id": "negative",
                            "cost": {"input": -1, "output": 2}
                        }
                    }
                }
            }),
            &HashSet::new(),
            4_096,
        )
        .unwrap();

        assert_eq!(catalog.models.len(), 1);
        assert_eq!(catalog.models[0].model_id, "complete");
        assert_eq!(
            catalog.models[0]
                .advanced_billing
                .long_context_tiers
                .iter()
                .map(|tier| (
                    tier.input_tokens_threshold,
                    tier.input_unit_price,
                    tier.output_unit_price,
                ))
                .collect::<Vec<_>>(),
            vec![
                (
                    32_000,
                    rust_decimal::Decimal::from(3),
                    Some(rust_decimal::Decimal::from(4)),
                ),
                (
                    128_000,
                    rust_decimal::Decimal::from(5),
                    Some(rust_decimal::Decimal::from(6)),
                ),
            ]
        );
        assert_eq!(
            catalog.models[0].advanced_billing.long_context_tiers[1].cache_write_unit_price,
            rust_decimal::Decimal::ZERO
        );
        assert!(
            catalog.models[0]
                .advanced_billing
                .request_multipliers
                .is_empty()
        );
        assert_eq!(
            catalog.models[0].advanced_billing.service_tiers,
            vec![crate::domain::ServiceTierConfig {
                id: "priority".into(),
                enabled: true,
                multiplier: rust_decimal::Decimal::from(2),
                description: None,
            }]
        );
        let compiled = crate::domain::CompiledAdvancedBilling::compile(
            catalog.models[0].advanced_billing.clone(),
        )
        .unwrap();
        assert_eq!(
            compiled.service_tier_multiplier(Some("priority")),
            rust_decimal::Decimal::from(2)
        );
        assert_eq!(
            compiled.service_tier_multiplier(None),
            rust_decimal::Decimal::ONE
        );
        assert_eq!(
            compiled.service_tier_multiplier(Some("default")),
            rust_decimal::Decimal::ONE
        );
        assert_eq!(catalog.excluded_missing_prices, 1);
        assert_eq!(catalog.excluded_invalid_models, 1);
    }

    #[test]
    fn parser_ignores_nonuniform_or_ambiguous_service_tier_modes() {
        let catalog = parse_catalog(
            json!({
                "provider": {
                    "models": {
                        "nonuniform": {
                            "id": "nonuniform",
                            "cost": {
                                "input": 1,
                                "output": 2,
                                "cache_read": 0.1
                            },
                            "experimental": {
                                "modes": {
                                    "fast": {
                                        "cost": {
                                            "input": 2,
                                            "output": 5,
                                            "cache_read": 0.2
                                        },
                                        "provider": {
                                            "body": {
                                                "service_tier": "priority"
                                            }
                                        }
                                    }
                                }
                            }
                        },
                        "ambiguous": {
                            "id": "ambiguous",
                            "cost": {
                                "input": 1,
                                "output": 2,
                                "cache_read": 0.1
                            },
                            "experimental": {
                                "modes": {
                                    "fast": {
                                        "cost": {
                                            "input": 2,
                                            "output": 4,
                                            "cache_read": 0.2
                                        },
                                        "provider": {
                                            "body": {
                                                "service_tier": "priority"
                                            }
                                        }
                                    },
                                    "other-fast": {
                                        "cost": {
                                            "input": 3,
                                            "output": 6,
                                            "cache_read": 0.3
                                        },
                                        "provider": {
                                            "body": {
                                                "service_tier": "priority"
                                            }
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }),
            &HashSet::new(),
            4_096,
        )
        .unwrap();

        assert_eq!(catalog.models.len(), 2);
        assert!(catalog.models.iter().all(|model| {
            model.advanced_billing.service_tiers.is_empty()
                && model.advanced_billing.request_multipliers.is_empty()
        }));
    }

    #[test]
    fn parser_derives_gpt5_priority_multiplier_from_fast_mode_cost() {
        let catalog = parse_catalog(
            json!({
                "openai": {
                    "id": "openai",
                    "models": {
                        "gpt-5.5": {
                            "id": "gpt-5.5",
                            "cost": {
                                "input": 5,
                                "output": 30,
                                "cache_read": 0.5
                            },
                            "experimental": {
                                "modes": {
                                    "fast": {
                                        "cost": {
                                            "input": 12.5,
                                            "output": 75,
                                            "cache_read": 1.25
                                        },
                                        "provider": {
                                            "body": {
                                                "service_tier": "priority"
                                            }
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }),
            &HashSet::new(),
            4_096,
        )
        .unwrap();

        assert!(
            catalog.models[0]
                .advanced_billing
                .request_multipliers
                .is_empty()
        );
        assert_eq!(
            catalog.models[0].advanced_billing.service_tiers,
            vec![crate::domain::ServiceTierConfig {
                id: "priority".into(),
                enabled: true,
                multiplier: rust_decimal::Decimal::new(25, 1),
                description: None,
            }]
        );
    }

    #[test]
    fn parser_normalizes_service_tier_ids_and_filters_invalid_or_nonpositive_modes() {
        let too_long = "a".repeat(33);
        let catalog = parse_catalog(
            json!({
                "openai": {
                    "id": "openai",
                    "models": {
                        "gpt-5.6": {
                            "id": "gpt-5.6",
                            "cost": {
                                "input": 2,
                                "output": 10
                            },
                            "experimental": {
                                "modes": {
                                    "fast": {
                                        "cost": {"input": 4, "output": 20},
                                        "provider": {"body": {"service_tier": "  Priority  "}}
                                    },
                                    "zero-cost": {
                                        "cost": {"input": 0, "output": 0},
                                        "provider": {"body": {"service_tier": "free"}}
                                    },
                                    "bad-digit": {
                                        "cost": {"input": 4, "output": 20},
                                        "provider": {"body": {"service_tier": "1fast"}}
                                    },
                                    "bad-space": {
                                        "cost": {"input": 4, "output": 20},
                                        "provider": {"body": {"service_tier": "bad tier"}}
                                    },
                                    "too-long": {
                                        "cost": {"input": 4, "output": 20},
                                        "provider": {"body": {"service_tier": too_long}}
                                    },
                                    "flex-lower": {
                                        "cost": {"input": 1, "output": 5},
                                        "provider": {"body": {"service_tier": "flex"}}
                                    },
                                    "flex-upper-conflict": {
                                        "cost": {"input": 1.5, "output": 7.5},
                                        "provider": {"body": {"service_tier": "FLEX"}}
                                    }
                                }
                            }
                        }
                    }
                }
            }),
            &HashSet::new(),
            4_096,
        )
        .unwrap();

        assert_eq!(catalog.models.len(), 1);
        assert!(
            catalog.models[0]
                .advanced_billing
                .request_multipliers
                .is_empty()
        );
        assert_eq!(
            catalog.models[0].advanced_billing.service_tiers,
            vec![crate::domain::ServiceTierConfig {
                id: "priority".into(),
                enabled: true,
                multiplier: rust_decimal::Decimal::from(2),
                description: None,
            }]
        );
    }

    #[test]
    fn parser_supports_legacy_context_over_200k_when_tiers_are_absent() {
        let catalog = parse_catalog(
            json!({
                "provider": {
                    "models": {
                        "legacy": {
                            "id": "legacy",
                            "cost": {
                                "input": 1,
                                "output": 2,
                                "context_over_200k": {
                                    "input": 3,
                                    "output": 4,
                                    "cache_read": 0.3
                                }
                            }
                        }
                    }
                }
            }),
            &HashSet::new(),
            4_096,
        )
        .unwrap();

        let tier = &catalog.models[0].advanced_billing.long_context_tiers[0];
        assert_eq!(tier.input_tokens_threshold, 200_000);
        assert_eq!(tier.input_unit_price, rust_decimal::Decimal::from(3));
        assert_eq!(tier.output_unit_price, Some(rust_decimal::Decimal::from(4)));
    }

    #[test]
    fn parser_rejects_duplicate_or_malformed_context_tiers() {
        let catalog = parse_catalog(
            json!({
                "provider": {
                    "models": {
                        "duplicate": {
                            "id": "duplicate",
                            "cost": {
                                "input": 1,
                                "output": 2,
                                "tiers": [
                                    {"input": 3, "output": 4, "tier": {"type": "context", "size": 32000}},
                                    {"input": 5, "output": 6, "tier": {"type": "context", "size": 32000}}
                                ]
                            }
                        },
                        "malformed": {
                            "id": "malformed",
                            "cost": {
                                "input": 1,
                                "output": 2,
                                "tiers": {}
                            }
                        }
                    }
                }
            }),
            &HashSet::new(),
            4_096,
        )
        .unwrap();

        assert!(catalog.models.is_empty());
        assert_eq!(catalog.excluded_invalid_models, 2);
    }

    #[test]
    fn parser_excludes_oversized_raw_model_metadata() {
        let catalog = parse_catalog(
            json!({
                "provider": {
                    "models": {
                        "complete": {
                            "id": "complete",
                            "cost": {"input": 1, "output": 2},
                            "description": "metadata larger than one byte"
                        }
                    }
                }
            }),
            &HashSet::new(),
            1,
        )
        .unwrap();

        assert!(catalog.models.is_empty());
        assert_eq!(catalog.excluded_oversized_metadata, 1);
    }
}
