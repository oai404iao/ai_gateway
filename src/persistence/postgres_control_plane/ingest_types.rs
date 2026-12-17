use super::*;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum RequestLogInsertOutcome {
    Inserted,
    ExactDuplicate,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct RequestLogBatchInsertResult {
    pub request_log_id: Uuid,
    pub outcome: RequestLogBatchInsertOutcome,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum RequestLogBatchInsertOutcome {
    Inserted,
    ExactDuplicate,
    DuplicateConflict,
    InvalidResponseStatus { status: u16 },
}

#[derive(Clone, Debug, Eq, PartialEq)]
pub enum RequestLogSettlementOutcome {
    Settled {
        request_log_id: Uuid,
        api_key_id: Uuid,
        quota_used_amount: rust_decimal::Decimal,
    },
    AlreadyBilled,
    NotBillable,
    AccountMismatch,
    NotFound,
}

#[derive(Clone, Copy, Debug, sqlx::Type)]
#[sqlx(transparent)]
pub(crate) struct IngestReceipt(i64);

#[derive(FromRow)]
pub(crate) struct RequestLogIngestRecord {
    pub sequence: IngestReceipt,
    pub request_log_id: Uuid,
    pub schema_version: i16,
    pub payload: Vec<u8>,
    pub attempt_count: i32,
}

impl RequestLogIngestRecord {
    pub(crate) fn encoded(&self) -> EncodedRequestLog {
        EncodedRequestLog {
            request_log_id: self.request_log_id,
            schema_version: self.schema_version,
            payload: self.payload.clone(),
        }
    }
}

#[derive(Clone, Copy, Debug, FromRow)]
pub(crate) struct RequestLogIngestBacklog {
    pub row_count: i64,
    pub oldest_staged_at: Option<DateTime<Utc>>,
}

#[derive(Clone, Copy, Debug, FromRow)]
pub(crate) struct RequestLogSettlementBacklog {
    pub row_count: i64,
    pub oldest_completed_at: Option<DateTime<Utc>>,
}

#[derive(Clone, Copy, Debug)]
pub(crate) struct RequestLogPoolStatus {
    pub size: u32,
    pub idle: usize,
    pub capacity: u32,
}

#[derive(FromRow)]
pub(super) struct ClaimedRequestLog {
    pub(super) id: Uuid,
    pub(super) user_id: Uuid,
    pub(super) api_key_id: Uuid,
    pub(super) cost_amount: rust_decimal::Decimal,
}

#[derive(FromRow)]
pub(super) struct UpdatedApiKey {
    pub(super) id: Uuid,
    pub(super) quota_used_amount: rust_decimal::Decimal,
}

#[derive(FromRow)]
pub(super) struct SettlementEligibility {
    pub(super) id: Uuid,
    pub(super) billed_at: Option<DateTime<Utc>>,
    pub(super) cost_amount: Option<rust_decimal::Decimal>,
    pub(super) api_key_user_id: Option<Uuid>,
    pub(super) user_id: Uuid,
}

pub(super) fn settlement_outcome_from_eligibility(
    eligibility: &SettlementEligibility,
) -> RequestLogSettlementOutcome {
    if eligibility.billed_at.is_some() {
        return RequestLogSettlementOutcome::AlreadyBilled;
    }
    if eligibility.cost_amount.is_none() {
        return RequestLogSettlementOutcome::NotBillable;
    }
    if eligibility.api_key_user_id != Some(eligibility.user_id) {
        return RequestLogSettlementOutcome::AccountMismatch;
    }
    // A known cost without complete pricing evidence is not a billable claim.
    RequestLogSettlementOutcome::NotBillable
}

pub(super) struct RequestLogInsertBatch {
    pub(super) ids: Vec<Uuid>,
    pub(super) started_at: Vec<DateTime<Utc>>,
    pub(super) completed_at: Vec<DateTime<Utc>>,
    pub(super) user_ids: Vec<Uuid>,
    pub(super) api_key_ids: Vec<Uuid>,
    pub(super) request_sources: Vec<String>,
    pub(super) api_formats: Vec<String>,
    pub(super) api_operations: Vec<String>,
    pub(super) request_protocols: Vec<String>,
    pub(super) client_models: Vec<String>,
    pub(super) upstream_models: Vec<Option<String>>,
    pub(super) response_models: Vec<Option<String>>,
    pub(super) model_rule_ids: Vec<Option<Uuid>>,
    pub(super) channel_group_ids: Vec<Option<Uuid>>,
    pub(super) channel_ids: Vec<Option<Uuid>>,
    pub(super) outcomes: Vec<String>,
    pub(super) response_status_codes: Vec<Option<i16>>,
    pub(super) ttft_ms: Vec<Option<i32>>,
    pub(super) total_duration_ms: Vec<i32>,
    pub(super) output_tokens_per_second: Vec<Option<rust_decimal::Decimal>>,
    pub(super) input_tokens: Vec<Option<i64>>,
    pub(super) cached_input_tokens: Vec<Option<i64>>,
    pub(super) cache_write_tokens: Vec<Option<i64>>,
    pub(super) output_tokens: Vec<Option<i64>>,
    pub(super) reasoning_tokens: Vec<Option<i64>>,
    pub(super) model_ids: Vec<Option<Uuid>>,
    pub(super) currencies: Vec<Option<String>>,
    pub(super) price_unit_tokens: Vec<Option<i64>>,
    pub(super) price_effective_at: Vec<Option<DateTime<Utc>>>,
    pub(super) input_unit_price: Vec<Option<rust_decimal::Decimal>>,
    pub(super) cached_input_unit_price: Vec<Option<rust_decimal::Decimal>>,
    pub(super) cache_write_unit_price: Vec<Option<rust_decimal::Decimal>>,
    pub(super) output_unit_price: Vec<Option<rust_decimal::Decimal>>,
    pub(super) cost_amount: Vec<Option<rust_decimal::Decimal>>,
    pub(super) error_codes: Vec<Option<String>>,
    pub(super) error_summaries: Vec<Option<String>>,
    pub(super) reasoning_efforts: Vec<Option<String>>,
    pub(super) requested_service_tiers: Vec<Option<String>>,
    pub(super) service_tiers: Vec<Option<String>>,
    pub(super) peak_pricing: Vec<bool>,
}

impl RequestLogInsertBatch {
    pub(super) fn with_capacity(capacity: usize) -> Self {
        Self {
            ids: Vec::with_capacity(capacity),
            started_at: Vec::with_capacity(capacity),
            completed_at: Vec::with_capacity(capacity),
            user_ids: Vec::with_capacity(capacity),
            api_key_ids: Vec::with_capacity(capacity),
            request_sources: Vec::with_capacity(capacity),
            api_formats: Vec::with_capacity(capacity),
            api_operations: Vec::with_capacity(capacity),
            request_protocols: Vec::with_capacity(capacity),
            client_models: Vec::with_capacity(capacity),
            upstream_models: Vec::with_capacity(capacity),
            response_models: Vec::with_capacity(capacity),
            model_rule_ids: Vec::with_capacity(capacity),
            channel_group_ids: Vec::with_capacity(capacity),
            channel_ids: Vec::with_capacity(capacity),
            outcomes: Vec::with_capacity(capacity),
            response_status_codes: Vec::with_capacity(capacity),
            ttft_ms: Vec::with_capacity(capacity),
            total_duration_ms: Vec::with_capacity(capacity),
            output_tokens_per_second: Vec::with_capacity(capacity),
            input_tokens: Vec::with_capacity(capacity),
            cached_input_tokens: Vec::with_capacity(capacity),
            cache_write_tokens: Vec::with_capacity(capacity),
            output_tokens: Vec::with_capacity(capacity),
            reasoning_tokens: Vec::with_capacity(capacity),
            model_ids: Vec::with_capacity(capacity),
            currencies: Vec::with_capacity(capacity),
            price_unit_tokens: Vec::with_capacity(capacity),
            price_effective_at: Vec::with_capacity(capacity),
            input_unit_price: Vec::with_capacity(capacity),
            cached_input_unit_price: Vec::with_capacity(capacity),
            cache_write_unit_price: Vec::with_capacity(capacity),
            output_unit_price: Vec::with_capacity(capacity),
            cost_amount: Vec::with_capacity(capacity),
            error_codes: Vec::with_capacity(capacity),
            error_summaries: Vec::with_capacity(capacity),
            reasoning_efforts: Vec::with_capacity(capacity),
            requested_service_tiers: Vec::with_capacity(capacity),
            service_tiers: Vec::with_capacity(capacity),
            peak_pricing: Vec::with_capacity(capacity),
        }
    }

    pub(super) fn push(&mut self, event: &RequestLogEvent, response_status_code: Option<i16>) {
        let billing = event.billing.as_ref();
        let usage = billing.and_then(|billing| billing.usage.as_ref());
        let price = billing.map(|billing| &billing.price);
        self.ids.push(event.id);
        self.started_at.push(normalize_timestamp(event.started_at));
        self.completed_at
            .push(normalize_timestamp(event.completed_at));
        self.user_ids.push(event.user_id);
        self.api_key_ids.push(event.api_key_id);
        self.request_sources
            .push(event.request_source.as_str().into());
        self.api_formats.push(event.api_format.as_str().into());
        self.api_operations
            .push(event.api_operation.as_str().into());
        self.request_protocols
            .push(event.request_protocol.as_str().into());
        self.client_models.push(event.client_model.clone());
        self.upstream_models.push(event.upstream_model.clone());
        self.response_models.push(event.response_model.clone());
        self.model_rule_ids.push(event.model_rule_id);
        self.channel_group_ids.push(event.channel_group_id);
        self.channel_ids.push(event.channel_id);
        self.outcomes.push(event.outcome.as_str().into());
        self.response_status_codes.push(response_status_code);
        self.ttft_ms.push(event.ttft_ms);
        self.total_duration_ms.push(event.total_duration_ms);
        self.output_tokens_per_second
            .push(billing.and_then(|billing| billing.output_tokens_per_second));
        self.input_tokens
            .push(usage.map(|usage| usage.input_tokens));
        self.cached_input_tokens
            .push(usage.map(|usage| usage.cached_input_tokens));
        self.cache_write_tokens
            .push(usage.map(|usage| usage.cache_write_tokens));
        self.output_tokens
            .push(usage.map(|usage| usage.output_tokens));
        self.reasoning_tokens
            .push(usage.map(|usage| usage.reasoning_tokens));
        self.model_ids.push(event.model_id);
        self.currencies
            .push(price.map(|price| price.currency.clone()));
        self.price_unit_tokens
            .push(price.map(|price| price.price_unit_tokens));
        self.price_effective_at
            .push(price.map(|price| normalize_timestamp(price.price_effective_at)));
        self.input_unit_price
            .push(price.map(|price| price.input_unit_price));
        self.cached_input_unit_price
            .push(price.map(|price| price.cached_input_unit_price));
        self.cache_write_unit_price
            .push(price.map(|price| price.cache_write_unit_price));
        self.output_unit_price
            .push(price.map(|price| price.output_unit_price));
        self.cost_amount.push(event.effective_cost_amount());
        self.error_codes.push(event.error_code.clone());
        self.error_summaries.push(event.error_summary.clone());
        self.reasoning_efforts.push(event.reasoning_effort.clone());
        self.requested_service_tiers
            .push(event.requested_service_tier.clone());
        self.service_tiers.push(event.service_tier.clone());
        self.peak_pricing
            .push(billing.is_some_and(|billing| billing.peak_pricing));
    }
}

pub(super) fn append_copy_bytea(output: &mut Vec<u8>, value: &[u8]) {
    output.extend_from_slice(b"\\\\x");
    const HEX: &[u8; 16] = b"0123456789abcdef";
    for byte in value {
        output.push(HEX[(byte >> 4) as usize]);
        output.push(HEX[(byte & 0x0f) as usize]);
    }
}

#[derive(FromRow)]
pub(super) struct StoredRequestLog {
    pub(super) id: Uuid,
    pub(super) started_at: DateTime<Utc>,
    pub(super) completed_at: DateTime<Utc>,
    pub(super) user_id: Uuid,
    pub(super) api_key_id: Uuid,
    pub(super) request_source: String,
    pub(super) api_format: String,
    pub(super) api_operation: String,
    pub(super) request_protocol: String,
    pub(super) client_model: String,
    pub(super) upstream_model: Option<String>,
    pub(super) response_model: Option<String>,
    pub(super) model_rule_id: Option<Uuid>,
    pub(super) channel_group_id: Option<Uuid>,
    pub(super) channel_id: Option<Uuid>,
    pub(super) outcome: String,
    pub(super) response_status_code: Option<i16>,
    pub(super) ttft_ms: Option<i32>,
    pub(super) total_duration_ms: Option<i32>,
    pub(super) output_tokens_per_second: Option<rust_decimal::Decimal>,
    pub(super) input_tokens: Option<i64>,
    pub(super) cached_input_tokens: Option<i64>,
    pub(super) cache_write_tokens: Option<i64>,
    pub(super) output_tokens: Option<i64>,
    pub(super) reasoning_tokens: Option<i64>,
    pub(super) model_id: Option<Uuid>,
    pub(super) currency: Option<String>,
    pub(super) price_unit_tokens: Option<i64>,
    pub(super) price_effective_at: Option<DateTime<Utc>>,
    pub(super) input_unit_price: Option<rust_decimal::Decimal>,
    pub(super) cached_input_unit_price: Option<rust_decimal::Decimal>,
    pub(super) cache_write_unit_price: Option<rust_decimal::Decimal>,
    pub(super) output_unit_price: Option<rust_decimal::Decimal>,
    pub(super) cost_amount: Option<rust_decimal::Decimal>,
    pub(super) error_code: Option<String>,
    pub(super) error_summary: Option<String>,
    pub(super) reasoning_effort: Option<String>,
    pub(super) requested_service_tier: Option<String>,
    pub(super) service_tier: Option<String>,
    pub(super) peak_pricing: bool,
}

impl StoredRequestLog {
    pub(super) fn matches(
        &self,
        event: &RequestLogEvent,
        started_at: DateTime<Utc>,
        completed_at: DateTime<Utc>,
        response_status_code: Option<i16>,
    ) -> bool {
        self.started_at == started_at
            && self.completed_at == completed_at
            && self.user_id == event.user_id
            && self.api_key_id == event.api_key_id
            && self.request_source == event.request_source.as_str()
            && self.api_format == event.api_format.as_str()
            && self.api_operation == event.api_operation.as_str()
            && self.request_protocol == event.request_protocol.as_str()
            && self.client_model == event.client_model
            && self.upstream_model == event.upstream_model
            && self.response_model == event.response_model
            && self.model_rule_id == event.model_rule_id
            && self.channel_group_id == event.channel_group_id
            && self.channel_id == event.channel_id
            && self.outcome == event.outcome.as_str()
            && self.response_status_code == response_status_code
            && self.ttft_ms == event.ttft_ms
            && self.total_duration_ms == Some(event.total_duration_ms)
            && self.output_tokens_per_second
                == event
                    .billing
                    .as_ref()
                    .and_then(|billing| billing.output_tokens_per_second)
            && self.input_tokens
                == event
                    .billing
                    .as_ref()
                    .and_then(|billing| billing.usage.as_ref().map(|usage| usage.input_tokens))
            && self.cached_input_tokens
                == event.billing.as_ref().and_then(|billing| {
                    billing
                        .usage
                        .as_ref()
                        .map(|usage| usage.cached_input_tokens)
                })
            && self.cache_write_tokens
                == event.billing.as_ref().and_then(|billing| {
                    billing.usage.as_ref().map(|usage| usage.cache_write_tokens)
                })
            && self.output_tokens
                == event
                    .billing
                    .as_ref()
                    .and_then(|billing| billing.usage.as_ref().map(|usage| usage.output_tokens))
            && self.reasoning_tokens
                == event
                    .billing
                    .as_ref()
                    .and_then(|billing| billing.usage.as_ref().map(|usage| usage.reasoning_tokens))
            && self.model_id == event.model_id
            && self.currency
                == event
                    .billing
                    .as_ref()
                    .map(|billing| billing.price.currency.clone())
            && self.price_unit_tokens
                == event
                    .billing
                    .as_ref()
                    .map(|billing| billing.price.price_unit_tokens)
            && self.price_effective_at
                == event
                    .billing
                    .as_ref()
                    .map(|billing| normalize_timestamp(billing.price.price_effective_at))
            && self.input_unit_price
                == event
                    .billing
                    .as_ref()
                    .map(|billing| billing.price.input_unit_price)
            && self.cached_input_unit_price
                == event
                    .billing
                    .as_ref()
                    .map(|billing| billing.price.cached_input_unit_price)
            && self.cache_write_unit_price
                == event
                    .billing
                    .as_ref()
                    .map(|billing| billing.price.cache_write_unit_price)
            && self.output_unit_price
                == event
                    .billing
                    .as_ref()
                    .map(|billing| billing.price.output_unit_price)
            && self.cost_amount == event.effective_cost_amount()
            && self.error_code == event.error_code
            && self.error_summary == event.error_summary
            && self.reasoning_effort == event.reasoning_effort
            && self.requested_service_tier == event.requested_service_tier
            && self.service_tier == event.service_tier
            && self.peak_pricing
                == event
                    .billing
                    .as_ref()
                    .is_some_and(|billing| billing.peak_pricing)
    }
}

pub(super) fn validate_response_status(status: u16) -> Result<i16, RepositoryError> {
    if !(100..=599).contains(&status) {
        return Err(RepositoryError::InvalidResponseStatus { status });
    }
    i16::try_from(status).map_err(|_| RepositoryError::InvalidResponseStatus { status })
}

pub(super) fn normalize_timestamp(value: DateTime<Utc>) -> DateTime<Utc> {
    value
        .with_nanosecond((value.nanosecond() / 1_000) * 1_000)
        .unwrap_or(value)
}

pub(crate) fn generate_api_key_secret() -> String {
    // Two UUIDv4 values provide 32 random bytes in a transport-safe form.
    format!("sk-{}{}", Uuid::new_v4().simple(), Uuid::new_v4().simple())
}

pub(crate) fn deleted_api_key_secret(id: Uuid) -> String {
    format!("deleted-api-key-{id}")
}
