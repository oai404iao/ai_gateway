use super::*;

#[derive(FromRow)]
pub(super) struct TrackedChannelGroupRow {
    pub(super) id: Uuid,
    pub(super) api_format: String,
    pub(super) name: String,
    pub(super) enabled: bool,
    pub(super) available_models: Vec<String>,
}

#[derive(FromRow)]
pub(super) struct StatusMetricRow {
    pub(super) channel_group_id: Option<Uuid>,
    pub(super) bucket_started_at: Option<DateTime<Utc>>,
    pub(super) api_format: String,
    pub(super) model: String,
    pub(super) request_count: i64,
    pub(super) success_rate_request_count: i64,
    pub(super) succeeded_count: i64,
    pub(super) p90_ttft_ms: Option<f64>,
    pub(super) p50_tps: Option<f64>,
}

pub(super) struct ChannelGroupStatusGroupBuilder {
    pub(super) id: Uuid,
    pub(super) api_format: String,
    pub(super) name: String,
    pub(super) enabled: bool,
    pub(super) models: BTreeMap<(String, String), ChannelGroupStatusGroupModel>,
}

impl ChannelGroupStatusGroupBuilder {
    pub(super) fn finish(self) -> ChannelGroupStatusGroup {
        ChannelGroupStatusGroup {
            id: self.id,
            api_format: self.api_format,
            name: self.name,
            enabled: self.enabled,
            models: self
                .models
                .into_values()
                .map(|mut model| {
                    model.history.sort_by_key(|bucket| bucket.started_at);
                    model
                })
                .collect(),
        }
    }
}

pub(super) fn empty_channel_group_status_metric(
    api_format: &str,
    model: &str,
) -> ChannelGroupStatusModelMetric {
    ChannelGroupStatusModelMetric {
        api_format: api_format.into(),
        model: model.into(),
        request_count: 0,
        success_rate: None,
        p90_ttft_ms: None,
        p50_tps: None,
    }
}

pub(super) fn empty_channel_group_status_group_model(
    api_format: &str,
    model: &str,
) -> ChannelGroupStatusGroupModel {
    ChannelGroupStatusGroupModel {
        api_format: api_format.into(),
        model: model.into(),
        request_count: 0,
        success_rate: None,
        p90_ttft_ms: None,
        p50_tps: None,
        history: Vec::new(),
    }
}

pub(in crate::persistence) fn success_rate(
    eligible_request_count: i64,
    succeeded_count: i64,
) -> Option<f64> {
    (eligible_request_count > 0).then_some(succeeded_count as f64 / eligible_request_count as f64)
}

#[derive(FromRow)]
pub(in crate::persistence) struct PersonalUsageDayRow {
    pub(in crate::persistence) date: NaiveDate,
    pub(in crate::persistence) request_count: i64,
}

#[derive(FromRow)]
pub(in crate::persistence) struct CostSummaryRow {
    pub(in crate::persistence) request_count: i64,
    pub(in crate::persistence) priced_request_count: i64,
    pub(in crate::persistence) total_tokens: i64,
    pub(in crate::persistence) input_tokens: i64,
    pub(in crate::persistence) cached_input_tokens: i64,
    pub(in crate::persistence) cache_write_tokens: i64,
    pub(in crate::persistence) output_tokens: i64,
    pub(in crate::persistence) cost_amount: rust_decimal::Decimal,
}

impl CostSummaryRow {
    pub(in crate::persistence) fn into_summary(
        self,
        duration: chrono::Duration,
    ) -> CostStatisticsSummary {
        let minutes = duration.num_milliseconds().max(1) as f64 / 60_000.0;
        CostStatisticsSummary {
            request_count: self.request_count,
            priced_request_count: self.priced_request_count,
            total_tokens: self.total_tokens,
            input_tokens: self.input_tokens,
            cached_input_tokens: self.cached_input_tokens,
            cache_write_tokens: self.cache_write_tokens,
            output_tokens: self.output_tokens,
            average_rpm: self.request_count as f64 / minutes,
            average_tpm: self.total_tokens as f64 / minutes,
            cost_amount: self.cost_amount,
        }
    }
}

#[derive(FromRow)]
pub(super) struct SpendLeaderboardRow {
    pub(super) rank: i64,
    pub(super) user_id: Uuid,
    pub(super) display_name: String,
    pub(super) request_count: i64,
    pub(super) priced_request_count: i64,
    pub(super) total_tokens: i64,
    pub(super) cost_amount: rust_decimal::Decimal,
}

#[derive(FromRow)]
pub(super) struct SpendLeaderboardPeriodRow {
    pub(super) period_end: NaiveDate,
    pub(super) refreshed_at: DateTime<Utc>,
    pub(super) total_cost_amount: rust_decimal::Decimal,
}

#[derive(FromRow)]
pub(in crate::persistence) struct CostBucketMetricRow {
    pub(in crate::persistence) bucket_started_at: DateTime<Utc>,
    pub(in crate::persistence) model: String,
    pub(in crate::persistence) api_format: String,
    pub(in crate::persistence) request_count: i64,
    pub(in crate::persistence) total_tokens: i64,
    pub(in crate::persistence) cost_amount: rust_decimal::Decimal,
}

#[derive(FromRow)]
pub(in crate::persistence) struct CostModelMetricRow {
    pub(in crate::persistence) model: String,
    pub(in crate::persistence) api_format: String,
    pub(in crate::persistence) request_count: i64,
    pub(in crate::persistence) success_rate_request_count: i64,
    pub(in crate::persistence) succeeded_count: i64,
    pub(in crate::persistence) total_tokens: i64,
    pub(in crate::persistence) input_tokens: i64,
    pub(in crate::persistence) cached_input_tokens: i64,
    pub(in crate::persistence) cache_write_tokens: i64,
    pub(in crate::persistence) output_tokens: i64,
    pub(in crate::persistence) cost_amount: rust_decimal::Decimal,
}

#[derive(FromRow)]
pub(super) struct CostChannelMetricRow {
    pub(super) id: Uuid,
    pub(super) name: String,
    pub(super) request_count: i64,
    pub(super) success_rate_request_count: i64,
    pub(super) succeeded_count: i64,
    pub(super) total_tokens: i64,
    pub(super) input_tokens: i64,
    pub(super) cached_input_tokens: i64,
    pub(super) cache_write_tokens: i64,
    pub(super) output_tokens: i64,
    pub(super) cost_amount: rust_decimal::Decimal,
}

impl CostChannelMetricRow {
    pub(super) fn into_metric(self) -> CostStatisticsChannel {
        CostStatisticsChannel {
            id: self.id,
            name: self.name,
            request_count: self.request_count,
            total_tokens: self.total_tokens,
            input_tokens: self.input_tokens,
            cached_input_tokens: self.cached_input_tokens,
            cache_write_tokens: self.cache_write_tokens,
            output_tokens: self.output_tokens,
            success_rate: success_rate(self.success_rate_request_count, self.succeeded_count),
            cost_amount: self.cost_amount,
        }
    }
}

#[derive(Default)]
pub(super) struct CostBucketBuilder {
    pub(super) request_count: i64,
    pub(super) total_tokens: i64,
    pub(super) cost_amount: rust_decimal::Decimal,
    pub(super) models: BTreeMap<(String, String), CostBucketModelBuilder>,
}

#[derive(Default)]
pub(super) struct CostBucketModelBuilder {
    pub(super) request_count: i64,
    pub(super) total_tokens: i64,
    pub(super) cost_amount: rust_decimal::Decimal,
}

#[derive(Default)]
pub(super) struct CostModelBuilder {
    pub(super) request_count: i64,
    pub(super) success_rate_request_count: i64,
    pub(super) succeeded_count: i64,
    pub(super) total_tokens: i64,
    pub(super) input_tokens: i64,
    pub(super) cached_input_tokens: i64,
    pub(super) cache_write_tokens: i64,
    pub(super) output_tokens: i64,
    pub(super) cost_amount: rust_decimal::Decimal,
}

pub(in crate::persistence) fn fold_personal_usage(
    rows: Vec<PersonalUsageDayRow>,
    started_on: NaiveDate,
    ended_on: NaiveDate,
) -> PersonalUsageReport {
    let counts = rows
        .into_iter()
        .map(|row| (row.date, row.request_count))
        .collect::<BTreeMap<_, _>>();
    let mut total_request_count = 0_i64;
    let mut active_day_count = 0_i64;
    let mut current_streak_days = 0_i64;
    let mut longest_streak_days = 0_i64;
    let mut days = Vec::with_capacity(365);
    let mut date = started_on;

    loop {
        let request_count = counts.get(&date).copied().unwrap_or_default();
        total_request_count = total_request_count.saturating_add(request_count);
        if request_count > 0 {
            active_day_count = active_day_count.saturating_add(1);
            current_streak_days = current_streak_days.saturating_add(1);
            longest_streak_days = longest_streak_days.max(current_streak_days);
        } else {
            current_streak_days = 0;
        }
        days.push(PersonalUsageDay {
            date,
            request_count,
        });

        if date >= ended_on {
            break;
        }
        let Some(next) = date.succ_opt() else {
            break;
        };
        date = next;
    }

    PersonalUsageReport {
        started_on,
        ended_on,
        total_request_count,
        active_day_count,
        current_streak_days,
        longest_streak_days,
        days,
    }
}

pub(in crate::persistence) fn fold_cost_buckets(
    rows: Vec<CostBucketMetricRow>,
    started_at: DateTime<Utc>,
    ended_at: DateTime<Utc>,
    granularity: StatisticsGranularity,
) -> Vec<CostStatisticsBucket> {
    let mut buckets = BTreeMap::<DateTime<Utc>, CostBucketBuilder>::new();
    let bucket_seconds = granularity.bucket_seconds();
    let aligned_started_at = DateTime::from_timestamp(
        started_at.timestamp().div_euclid(bucket_seconds) * bucket_seconds,
        0,
    )
    .unwrap_or(started_at);
    let mut bucket_started_at = aligned_started_at;
    while bucket_started_at < ended_at {
        buckets.entry(bucket_started_at).or_default();
        let Some(next) =
            bucket_started_at.checked_add_signed(chrono::Duration::seconds(bucket_seconds))
        else {
            break;
        };
        bucket_started_at = next;
    }
    for row in rows {
        let bucket = buckets.entry(row.bucket_started_at).or_default();
        bucket.request_count = bucket.request_count.saturating_add(row.request_count);
        bucket.total_tokens = bucket.total_tokens.saturating_add(row.total_tokens);
        bucket.cost_amount += row.cost_amount;
        let model = bucket
            .models
            .entry((row.api_format, row.model))
            .or_default();
        model.request_count = model.request_count.saturating_add(row.request_count);
        model.total_tokens = model.total_tokens.saturating_add(row.total_tokens);
        model.cost_amount += row.cost_amount;
    }

    buckets
        .into_iter()
        .map(|(started_at, bucket)| CostStatisticsBucket {
            started_at,
            request_count: bucket.request_count,
            total_tokens: bucket.total_tokens,
            cost_amount: bucket.cost_amount,
            models: bucket
                .models
                .into_iter()
                .map(|((api_format, model), metric)| CostStatisticsBucketModel {
                    api_format,
                    model,
                    request_count: metric.request_count,
                    total_tokens: metric.total_tokens,
                    cost_amount: metric.cost_amount,
                })
                .collect(),
        })
        .collect()
}

pub(in crate::persistence) fn fold_cost_models(
    rows: Vec<CostModelMetricRow>,
) -> Vec<CostStatisticsModel> {
    let mut models = BTreeMap::<(String, String), CostModelBuilder>::new();
    for row in rows {
        let model = models.entry((row.api_format, row.model)).or_default();
        model.request_count = model.request_count.saturating_add(row.request_count);
        model.success_rate_request_count = model
            .success_rate_request_count
            .saturating_add(row.success_rate_request_count);
        model.succeeded_count = model.succeeded_count.saturating_add(row.succeeded_count);
        model.total_tokens = model.total_tokens.saturating_add(row.total_tokens);
        model.input_tokens = model.input_tokens.saturating_add(row.input_tokens);
        model.cached_input_tokens = model
            .cached_input_tokens
            .saturating_add(row.cached_input_tokens);
        model.cache_write_tokens = model
            .cache_write_tokens
            .saturating_add(row.cache_write_tokens);
        model.output_tokens = model.output_tokens.saturating_add(row.output_tokens);
        model.cost_amount += row.cost_amount;
    }

    models
        .into_iter()
        .map(|((api_format, model), metric)| CostStatisticsModel {
            api_format,
            model,
            request_count: metric.request_count,
            total_tokens: metric.total_tokens,
            input_tokens: metric.input_tokens,
            cached_input_tokens: metric.cached_input_tokens,
            cache_write_tokens: metric.cache_write_tokens,
            output_tokens: metric.output_tokens,
            success_rate: success_rate(metric.success_rate_request_count, metric.succeeded_count),
            cost_amount: metric.cost_amount,
        })
        .collect()
}
