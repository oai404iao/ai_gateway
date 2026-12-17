use super::*;

#[derive(Clone)]
pub(in crate::persistence) struct PostgresRequestLogRepository {
    pool: PgPool,
}

#[derive(Clone)]
pub(in crate::persistence) struct PostgresRequestLogQueries {
    pool: PgPool,
}

#[derive(Clone)]
pub(in crate::persistence) struct PostgresSettlementRepository {
    pool: PgPool,
}

#[derive(Clone)]
pub(in crate::persistence) struct PostgresMeteringQueries {
    pub(crate) pool: PgPool,
}

impl PostgresMeteringQueries {
    #[must_use]
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }
}

impl PostgresRequestLogQueries {
    #[must_use]
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    #[must_use]
    pub fn metering(&self) -> PostgresMeteringQueries {
        PostgresMeteringQueries::new(self.pool.clone())
    }
}

impl PostgresSettlementRepository {
    #[must_use]
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }
}

pub(super) struct IngressCopyConnection {
    connection: sqlx::pool::PoolConnection<Postgres>,
    completed: bool,
}

impl Drop for IngressCopyConnection {
    fn drop(&mut self) {
        // Cancellation can occur before COPY yields its abort-capable stream. Returning that
        // socket to the pool can leave PostgreSQL waiting for input and block pool shutdown.
        if !self.completed {
            self.connection.close_on_drop();
        }
    }
}

impl PostgresRequestLogRepository {
    #[must_use]
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    #[must_use]
    pub fn queries(&self) -> PostgresRequestLogQueries {
        PostgresRequestLogQueries::new(self.pool.clone())
    }

    #[must_use]
    pub fn settlements(&self) -> PostgresSettlementRepository {
        PostgresSettlementRepository::new(self.pool.clone())
    }

    #[must_use]
    pub fn metering(&self) -> PostgresMeteringRepository {
        PostgresMeteringRepository::new(self.pool.clone())
    }

    /// Appends encoded terminal events to the low-index durable ingress table.
    ///
    /// Duplicates are intentionally allowed here. A checkpoint replay can
    /// therefore use PostgreSQL COPY directly, while the final request_logs
    /// primary key remains the idempotency boundary.
    pub(crate) async fn accept_batch(
        &self,
        records: &[EncodedRequestLog],
    ) -> Result<u64, RepositoryError> {
        if records.is_empty() {
            return Ok(0);
        }
        let mut data =
            Vec::with_capacity(records.iter().map(|record| record.payload.len() + 64).sum());
        for record in records {
            data.extend_from_slice(record.request_log_id.to_string().as_bytes());
            data.push(b'\t');
            data.extend_from_slice(record.schema_version.to_string().as_bytes());
            data.push(b'\t');
            append_copy_bytea(&mut data, &record.payload);
            data.push(b'\n');
        }
        let mut connection = IngressCopyConnection {
            connection: self.pool.acquire().await?,
            completed: false,
        };
        let mut copy = connection
            .connection
            .copy_in_raw(
                "COPY request_log_ingest (request_log_id,schema_version,payload) \
                 FROM STDIN WITH (FORMAT text)",
            )
            .await?;
        if let Err(error) = copy.send(data.as_slice()).await {
            let _ = copy.abort("request-log ingress copy failed").await;
            return Err(error.into());
        }
        let rows = copy.finish().await?;
        connection.completed = true;
        Ok(rows)
    }

    pub(crate) async fn load_ingest_batch(
        &self,
        limit: i64,
    ) -> Result<Vec<RequestLogIngestRecord>, RepositoryError> {
        sqlx::query_as::<_, RequestLogIngestRecord>(
            "SELECT sequence,request_log_id,schema_version,payload,attempt_count
             FROM request_log_ingest
             WHERE metered_at IS NOT NULL AND next_attempt_at <= now()
             ORDER BY sequence
             LIMIT $1",
        )
        .bind(limit.max(1))
        .fetch_all(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }

    pub(crate) async fn acknowledge_ingest(
        &self,
        sequences: &[IngestReceipt],
    ) -> Result<u64, RepositoryError> {
        if sequences.is_empty() {
            return Ok(0);
        }
        sqlx::query(
            "DELETE FROM request_log_ingest WHERE sequence = ANY($1) AND metered_at IS NOT NULL",
        )
        .bind(sequences)
        .execute(&self.pool)
        .await
        .map(|result| result.rows_affected())
        .map_err(RepositoryError::from)
    }

    pub(crate) async fn defer_ingest(
        &self,
        sequences: &[IngestReceipt],
        error_code: &str,
        retry_after_seconds: i64,
    ) -> Result<u64, RepositoryError> {
        if sequences.is_empty() {
            return Ok(0);
        }
        sqlx::query(
            "UPDATE request_log_ingest
             SET attempt_count = attempt_count + 1,
                 next_attempt_at = now() + make_interval(secs => $2),
                 last_error_code = $3
             WHERE sequence = ANY($1)",
        )
        .bind(sequences)
        .bind(retry_after_seconds.max(1))
        .bind(error_code)
        .execute(&self.pool)
        .await
        .map(|result| result.rows_affected())
        .map_err(RepositoryError::from)
    }

    pub(crate) async fn ingest_backlog(&self) -> Result<RequestLogIngestBacklog, RepositoryError> {
        sqlx::query_as::<_, RequestLogIngestBacklog>(
            "SELECT
                 COALESCE(
                     (SELECT sequence FROM request_log_ingest ORDER BY sequence DESC LIMIT 1)
                     - (SELECT sequence FROM request_log_ingest ORDER BY sequence LIMIT 1)
                     + 1,
                     0
                 ) AS row_count,
                 (
                     SELECT staged_at
                     FROM request_log_ingest
                     ORDER BY sequence
                     LIMIT 1
                 ) AS oldest_staged_at",
        )
        .fetch_one(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }
}

impl PostgresSettlementRepository {
    pub(crate) async fn settlement_backlog(
        &self,
    ) -> Result<RequestLogSettlementBacklog, RepositoryError> {
        sqlx::query_as::<_, RequestLogSettlementBacklog>(
            "SELECT
                 count(*)::bigint AS row_count,
                 min(log.completed_at) AS oldest_completed_at
             FROM request_settlement_pending AS pending
             JOIN request_metering_facts AS log ON log.id=pending.request_id
             JOIN api_keys AS key
               ON key.id = log.api_key_id
              AND key.user_id = log.user_id
             WHERE log.amount_state IN ('priced','zero_by_policy')",
        )
        .fetch_one(&self.pool)
        .await
        .map_err(RepositoryError::from)
    }
}

impl PostgresRequestLogRepository {
    #[must_use]
    pub(crate) fn pool_status(&self) -> RequestLogPoolStatus {
        RequestLogPoolStatus {
            size: self.pool.size(),
            idle: self.pool.num_idle(),
            capacity: self.pool.options().get_max_connections(),
        }
    }
}

impl PostgresRequestLogQueries {
    pub async fn list_for_user(
        &self,
        user_id: Uuid,
        filter: RequestLogFilter,
    ) -> Result<PageResult<ConsoleRequestLog>, RepositoryError> {
        let mut logs = query_console_request_logs(&self.pool, Some(user_id), filter).await?;
        for log in &mut logs.items {
            redact_self_service_request_log(log);
        }
        Ok(logs)
    }

    pub async fn get_for_user(
        &self,
        user_id: Uuid,
        id: Uuid,
    ) -> Result<Option<ConsoleRequestLog>, RepositoryError> {
        let mut log = query_console_request_log(&self.pool, id, Some(user_id)).await?;
        if let Some(log) = &mut log {
            redact_self_service_request_log(log);
        }
        Ok(log)
    }

    pub async fn list_all(
        &self,
        filter: RequestLogFilter,
    ) -> Result<PageResult<ConsoleRequestLog>, RepositoryError> {
        query_console_request_logs(&self.pool, None, filter).await
    }

    pub async fn get(&self, id: Uuid) -> Result<Option<ConsoleRequestLog>, RepositoryError> {
        query_console_request_log(&self.pool, id, None).await
    }
}

impl PostgresMeteringQueries {
    pub(in crate::persistence) async fn own_cost_totals(
        &self,
        user_id: Uuid,
        started_at: DateTime<Utc>,
        ended_at: DateTime<Utc>,
    ) -> Result<CostSummaryRow, RepositoryError> {
        Ok(sqlx::query_as::<_, CostSummaryRow>(
            "SELECT count(*) AS request_count, count(cost_amount) AS priced_request_count,
                    COALESCE(sum(COALESCE(input_tokens,0) + COALESCE(output_tokens,0)),0)::bigint AS total_tokens,
                    COALESCE(sum(input_tokens),0)::bigint AS input_tokens,
                    COALESCE(sum(cached_input_tokens),0)::bigint AS cached_input_tokens,
                    COALESCE(sum(cache_write_tokens),0)::bigint AS cache_write_tokens,
                    COALESCE(sum(output_tokens),0)::bigint AS output_tokens,
                    COALESCE(sum(cost_amount),0) AS cost_amount
             FROM request_metering_facts WHERE user_id=$1 AND started_at >= $2 AND started_at < $3",
        ).bind(user_id).bind(started_at).bind(ended_at).fetch_one(&self.pool).await?)
    }

    pub async fn personal_usage(
        &self,
        user_id: Uuid,
        ended_on: NaiveDate,
    ) -> Result<PersonalUsageReport, RepositoryError> {
        let started_on = ended_on
            .checked_sub_signed(chrono::Duration::days(364))
            .ok_or(RepositoryError::Validation)?;
        let ended_exclusive_on = ended_on.succ_opt().ok_or(RepositoryError::Validation)?;
        let started_at: DateTime<Utc> = DateTime::from_naive_utc_and_offset(
            started_on
                .and_hms_opt(0, 0, 0)
                .ok_or(RepositoryError::Validation)?,
            Utc,
        );
        let ended_at: DateTime<Utc> = DateTime::from_naive_utc_and_offset(
            ended_exclusive_on
                .and_hms_opt(0, 0, 0)
                .ok_or(RepositoryError::Validation)?,
            Utc,
        );
        let rows = sqlx::query_as::<_, PersonalUsageDayRow>(
            "SELECT (started_at AT TIME ZONE 'UTC')::date AS date,
                    count(*)::bigint AS request_count
             FROM request_metering_facts
             WHERE user_id = $1
               AND request_source = 'client'
               AND started_at >= $2
               AND started_at < $3
             GROUP BY (started_at AT TIME ZONE 'UTC')::date
             ORDER BY (started_at AT TIME ZONE 'UTC')::date",
        )
        .bind(user_id)
        .bind(started_at)
        .bind(ended_at)
        .fetch_all(&self.pool)
        .await?;

        Ok(fold_personal_usage(rows, started_on, ended_on))
    }
}

impl PostgresRequestLogQueries {
    pub async fn channel_group_status(
        &self,
        window: ChannelGroupStatusWindow,
    ) -> Result<ChannelGroupStatusReport, RepositoryError> {
        let ended_at = Utc::now();
        let (started_at, ended_at) = window.range(ended_at);
        let tracked_groups = sqlx::query_as::<_, TrackedChannelGroupRow>(
            "SELECT channel_group.id,
                    CASE capability.operation
               WHEN 'chat_completion' THEN 'open_ai_chat_completions'
                        WHEN 'images_generation' THEN 'open_ai_images'
                        WHEN 'images_edit' THEN 'open_ai_images'
                        ELSE 'open_ai_responses' END AS api_format,
                    channel_group.name,
                    channel_group.enabled,
                    COALESCE(
                        array_agg(DISTINCT available_model.model ORDER BY available_model.model)
                            FILTER (WHERE available_model.model IS NOT NULL),
                        ARRAY[]::text[]
                    ) AS available_models
             FROM routing_groups AS channel_group
             JOIN upstream_channels AS channel
               ON channel.group_id = channel_group.id
              AND channel.deleted_at IS NULL
             JOIN channel_capabilities AS capability
               ON capability.channel_id = channel.id
              AND capability.deleted_at IS NULL
              AND capability.status_statistics_enabled
             LEFT JOIN LATERAL unnest(capability.available_models)
               AS available_model(model) ON true
             WHERE channel_group.deleted_at IS NULL
             GROUP BY channel_group.id,
                      2,
                      channel_group.name,
                      channel_group.enabled
             ORDER BY channel_group.name, channel_group.id, api_format",
        )
        .fetch_all(&self.pool)
        .await?;

        let mut overall_models = BTreeMap::<(String, String), ChannelGroupStatusModelMetric>::new();
        let mut group_indexes = BTreeMap::<(Uuid, String), usize>::new();
        let mut groups = Vec::<ChannelGroupStatusGroupBuilder>::with_capacity(tracked_groups.len());
        for group in tracked_groups {
            let mut models = BTreeMap::new();
            for model in &group.available_models {
                let key = (group.api_format.clone(), model.clone());
                overall_models
                    .entry(key.clone())
                    .or_insert_with(|| empty_channel_group_status_metric(&key.0, &key.1));
                models
                    .entry(key.clone())
                    .or_insert_with(|| empty_channel_group_status_group_model(&key.0, &key.1));
            }
            let index = groups.len();
            group_indexes.insert((group.id, group.api_format.clone()), index);
            groups.push(ChannelGroupStatusGroupBuilder {
                id: group.id,
                api_format: group.api_format,
                name: group.name,
                enabled: group.enabled,
                models,
            });
        }

        let mut rows = sqlx::query_as::<_, StatusMetricRow>(include_str!(
            "../channel_group_status_postgres.sql"
        ))
        .bind(started_at)
        .bind(ended_at)
        .bind(window.bucket_seconds())
        .fetch(&self.pool);
        while let Some(row) = rows.try_next().await? {
            let key = (row.api_format.clone(), row.model.clone());
            let rate = success_rate(row.success_rate_request_count, row.succeeded_count);
            let Some(group_id) = row.channel_group_id else {
                overall_models.insert(
                    key,
                    ChannelGroupStatusModelMetric {
                        api_format: row.api_format,
                        model: row.model,
                        request_count: row.request_count,
                        success_rate: rate,
                        p90_ttft_ms: row.p90_ttft_ms,
                        p50_tps: row.p50_tps,
                    },
                );
                continue;
            };
            let Some(&index) = group_indexes.get(&(group_id, row.api_format.clone())) else {
                continue;
            };
            let metric = groups[index].models.entry(key).or_insert_with(|| {
                empty_channel_group_status_group_model(&row.api_format, &row.model)
            });
            if let Some(started_at) = row.bucket_started_at {
                metric.history.push(ChannelGroupStatusBucket {
                    started_at,
                    request_count: row.request_count,
                    success_rate: rate,
                    p90_ttft_ms: row.p90_ttft_ms,
                    p50_tps: row.p50_tps,
                });
            } else {
                metric.request_count = row.request_count;
                metric.success_rate = rate;
                metric.p90_ttft_ms = row.p90_ttft_ms;
                metric.p50_tps = row.p50_tps;
            }
        }

        Ok(ChannelGroupStatusReport {
            window: window.as_str().into(),
            started_at,
            ended_at,
            bucket_seconds: window.bucket_seconds(),
            models: overall_models.into_values().collect(),
            groups: groups
                .into_iter()
                .map(ChannelGroupStatusGroupBuilder::finish)
                .collect(),
        })
    }
}

// Aggregate dispatch identities by logical channel, including retired capabilities.
pub(in crate::persistence) const COST_FACTS_SQL: &str = "(
    SELECT fact.*, COALESCE(dispatch.canonical_channel_id, dispatch.id) AS logical_channel_id,
           COALESCE(channel.name, dispatch.label) AS logical_channel_name
    FROM request_metering_facts AS fact
    LEFT JOIN channel_identity_registry AS dispatch ON dispatch.id = fact.channel_id
    LEFT JOIN upstream_channels AS channel ON channel.id = dispatch.canonical_channel_id
) AS log";

impl PostgresMeteringQueries {
    pub async fn cost_statistics(
        &self,
        filter: CostStatisticsFilter,
    ) -> Result<CostStatisticsReport, RepositoryError> {
        let duration = filter.ended_at.signed_duration_since(filter.started_at);
        if duration <= chrono::Duration::zero() || duration > filter.granularity.max_range() {
            return Err(RepositoryError::Validation);
        }

        let (channel_columns, channel_group, channel_having) = if filter.include_channel_details {
            (
                "logical_channel_id AS id, logical_channel_name AS name,",
                ", (logical_channel_id, logical_channel_name)",
                "HAVING GROUPING(logical_channel_id) = 1 OR logical_channel_id IS NOT NULL",
            )
        } else {
            ("NULL::uuid AS id, NULL::text AS name,", "", "")
        };
        // Bucket/model groups partition the entire filtered population, including
        // unattributed facts. Roll up those groups, not the overlapping channel totals.
        let sql = format!(
            "WITH grouped AS (
             SELECT {} AS bucket_started_at, client_model AS model,
                    api_format::text AS api_format,
                    {channel_columns}
                    count(*)::bigint AS request_count,
                    count(cost_amount)::bigint AS priced_request_count,
                    count(*) FILTER (WHERE outcome <> 'cancelled')::bigint
                        AS success_rate_request_count,
                    count(*) FILTER (WHERE outcome = 'succeeded')::bigint AS succeeded_count,
                    COALESCE(
                        sum(COALESCE(input_tokens, 0) + COALESCE(output_tokens, 0)),
                        0
                    )::bigint AS total_tokens,
                    COALESCE(sum(input_tokens), 0)::bigint AS input_tokens,
                    COALESCE(sum(cached_input_tokens), 0)::bigint AS cached_input_tokens,
                    COALESCE(sum(cache_write_tokens), 0)::bigint AS cache_write_tokens,
                    COALESCE(sum(output_tokens), 0)::bigint AS output_tokens,
                    COALESCE(sum(cost_amount), 0) AS cost_amount
             FROM {COST_FACTS_SQL}
             WHERE started_at >= $1 AND started_at < $2
               AND ($3::uuid IS NULL OR user_id = $3)
               AND ($4::uuid IS NULL OR api_key_id = $4)
               AND ($5::uuid IS NULL OR logical_channel_id = $5)
             GROUP BY GROUPING SETS ((bucket_started_at, client_model, api_format){channel_group})
             {channel_having}
             )
             SELECT * FROM grouped
             UNION ALL
             SELECT NULL, model, api_format, NULL, NULL,
                    COALESCE(sum(request_count), 0)::bigint,
                    COALESCE(sum(priced_request_count), 0)::bigint,
                    COALESCE(sum(success_rate_request_count), 0)::bigint,
                    COALESCE(sum(succeeded_count), 0)::bigint,
                    COALESCE(sum(total_tokens), 0)::bigint,
                    COALESCE(sum(input_tokens), 0)::bigint,
                    COALESCE(sum(cached_input_tokens), 0)::bigint,
                    COALESCE(sum(cache_write_tokens), 0)::bigint,
                    COALESCE(sum(output_tokens), 0)::bigint,
                    COALESCE(sum(cost_amount), 0)
             FROM grouped WHERE model IS NOT NULL
             GROUP BY GROUPING SETS ((), (model, api_format))
             ORDER BY name, id, bucket_started_at, model, api_format",
            filter.granularity.bucket_expression()
        );
        let mut summary = None;
        let mut bucket_rows = Vec::new();
        let mut model_rows = Vec::new();
        let mut channels = Vec::new();
        {
            let mut rows = sqlx::query(sqlx::AssertSqlSafe(sql))
                .bind(filter.started_at)
                .bind(filter.ended_at)
                .bind(filter.user_id)
                .bind(filter.api_key_id)
                .bind(filter.channel_id)
                .fetch(&self.pool);
            // Grouping sets null the omitted dimensions. Bucket start and client model
            // are non-null on facts; HAVING excludes the unattributed channel group only.
            while let Some(row) = rows.try_next().await? {
                if !row.try_get_raw("bucket_started_at")?.is_null() {
                    bucket_rows.push(CostBucketMetricRow::from_row(&row)?);
                } else if !row.try_get_raw("model")?.is_null() {
                    model_rows.push(CostModelMetricRow::from_row(&row)?);
                } else if !row.try_get_raw("id")?.is_null() {
                    channels.push(CostChannelMetricRow::from_row(&row)?.into_metric());
                } else {
                    summary = Some(CostSummaryRow::from_row(&row)?);
                }
            }
        }

        Ok(CostStatisticsReport {
            started_at: filter.started_at,
            ended_at: filter.ended_at,
            granularity: filter.granularity.as_str().into(),
            summary: summary
                .ok_or(sqlx::Error::RowNotFound)?
                .into_summary(duration),
            buckets: fold_cost_buckets(
                bucket_rows,
                filter.started_at,
                filter.ended_at,
                filter.granularity,
            ),
            models: fold_cost_models(model_rows),
            channels,
        })
    }

    /// Rebuilds Asia/Shanghai day, ISO-week, and calendar-month user-spend
    /// snapshots from immutable financial facts. Console reads only these
    /// snapshot tables; no request-time leaderboard aggregate touches
    /// `request_metering_facts`.
    pub async fn refresh_spend_leaderboard_snapshots(
        &self,
    ) -> Result<SpendLeaderboardRefresh, RepositoryError> {
        let mut transaction = self.pool.begin().await?;
        let acquired = sqlx::query_scalar::<_, bool>("SELECT pg_try_advisory_xact_lock($1)")
            .bind(SPEND_LEADERBOARD_REFRESH_LOCK)
            .fetch_one(&mut *transaction)
            .await?;
        if !acquired {
            transaction.rollback().await?;
            return Ok(SpendLeaderboardRefresh::AlreadyRunning);
        }

        sqlx::query(
            "WITH local_today AS (
                 SELECT (CURRENT_TIMESTAMP AT TIME ZONE 'Asia/Shanghai')::date AS value
             ),
             current_periods AS (
                 SELECT 'day'::text AS period,
                        value AS period_start,
                        value + 1 AS period_end
                 FROM local_today
                 UNION ALL
                 SELECT 'week',
                        date_trunc('week', value::timestamp)::date,
                        date_trunc('week', value::timestamp)::date + 7
                 FROM local_today
                 UNION ALL
                 SELECT 'month',
                        date_trunc('month', value::timestamp)::date,
                        (
                            date_trunc('month', value::timestamp)
                            + INTERVAL '1 month'
                        )::date
                 FROM local_today
             )
             INSERT INTO spend_leaderboard_periods (
                 period,
                 period_start,
                 period_end,
                 refreshed_at,
                 total_cost_amount
             )
             SELECT period, period_start, period_end, CURRENT_TIMESTAMP, 0
             FROM current_periods
             ON CONFLICT (period, period_start) DO UPDATE
             SET refreshed_at = EXCLUDED.refreshed_at",
        )
        .execute(&mut *transaction)
        .await?;

        sqlx::query(
            "CREATE TEMP TABLE spend_leaderboard_refresh_rows ON COMMIT DROP AS
             SELECT 'day'::text AS period,
                    (log.started_at AT TIME ZONE 'Asia/Shanghai')::date AS period_start,
                    log.user_id,
                    count(*)::bigint AS request_count,
                    count(log.cost_amount)::bigint AS priced_request_count,
                    COALESCE(
                        sum(COALESCE(log.input_tokens, 0) + COALESCE(log.output_tokens, 0)),
                        0
                    )::bigint AS total_tokens,
                    COALESCE(sum(log.cost_amount), 0) AS cost_amount
             FROM request_metering_facts AS log
             WHERE log.request_source = 'client'
             GROUP BY (log.started_at AT TIME ZONE 'Asia/Shanghai')::date, log.user_id
             HAVING count(log.cost_amount) > 0

             UNION ALL

             SELECT 'week',
                    date_trunc(
                        'week',
                        log.started_at AT TIME ZONE 'Asia/Shanghai'
                    )::date,
                    log.user_id,
                    count(*)::bigint,
                    count(log.cost_amount)::bigint,
                    COALESCE(
                        sum(COALESCE(log.input_tokens, 0) + COALESCE(log.output_tokens, 0)),
                        0
                    )::bigint,
                    COALESCE(sum(log.cost_amount), 0)
             FROM request_metering_facts AS log
             WHERE log.request_source = 'client'
             GROUP BY date_trunc(
                 'week',
                 log.started_at AT TIME ZONE 'Asia/Shanghai'
             )::date, log.user_id
             HAVING count(log.cost_amount) > 0

             UNION ALL

             SELECT 'month',
                    date_trunc(
                        'month',
                        log.started_at AT TIME ZONE 'Asia/Shanghai'
                    )::date,
                    log.user_id,
                    count(*)::bigint,
                    count(log.cost_amount)::bigint,
                    COALESCE(
                        sum(COALESCE(log.input_tokens, 0) + COALESCE(log.output_tokens, 0)),
                        0
                    )::bigint,
                    COALESCE(sum(log.cost_amount), 0)
             FROM request_metering_facts AS log
             WHERE log.request_source = 'client'
             GROUP BY date_trunc(
                 'month',
                 log.started_at AT TIME ZONE 'Asia/Shanghai'
             )::date, log.user_id
             HAVING count(log.cost_amount) > 0",
        )
        .execute(&mut *transaction)
        .await?;

        sqlx::query(
            "INSERT INTO spend_leaderboard_periods (
                 period,
                 period_start,
                 period_end,
                 refreshed_at,
                 total_cost_amount
             )
             SELECT period,
                    period_start,
                    CASE period
                        WHEN 'day' THEN period_start + 1
                        WHEN 'week' THEN period_start + 7
                        ELSE (period_start + INTERVAL '1 month')::date
                    END,
                    CURRENT_TIMESTAMP,
                    sum(cost_amount)
             FROM spend_leaderboard_refresh_rows
             GROUP BY period, period_start
             ON CONFLICT (period, period_start) DO UPDATE
             SET period_end = EXCLUDED.period_end,
                 refreshed_at = EXCLUDED.refreshed_at,
                 total_cost_amount = EXCLUDED.total_cost_amount",
        )
        .execute(&mut *transaction)
        .await?;

        sqlx::query(
            "INSERT INTO spend_leaderboard_entries (
                 period,
                 period_start,
                 user_id,
                 rank,
                 request_count,
                 priced_request_count,
                 total_tokens,
                 cost_amount
             )
             SELECT period,
                    period_start,
                    user_id,
                    row_number() OVER (
                        PARTITION BY period, period_start
                        ORDER BY cost_amount DESC, request_count DESC, user_id
                    )::bigint,
                    request_count,
                    priced_request_count,
                    total_tokens,
                    cost_amount
             FROM spend_leaderboard_refresh_rows
             ON CONFLICT (period, period_start, user_id) DO UPDATE
             SET rank = EXCLUDED.rank,
                 request_count = EXCLUDED.request_count,
                 priced_request_count = EXCLUDED.priced_request_count,
                 total_tokens = EXCLUDED.total_tokens,
                 cost_amount = EXCLUDED.cost_amount
             WHERE (
                 spend_leaderboard_entries.rank,
                 spend_leaderboard_entries.request_count,
                 spend_leaderboard_entries.priced_request_count,
                 spend_leaderboard_entries.total_tokens,
                 spend_leaderboard_entries.cost_amount
             ) IS DISTINCT FROM (
                 EXCLUDED.rank,
                 EXCLUDED.request_count,
                 EXCLUDED.priced_request_count,
                 EXCLUDED.total_tokens,
                 EXCLUDED.cost_amount
             )",
        )
        .execute(&mut *transaction)
        .await?;

        transaction.commit().await?;
        Ok(SpendLeaderboardRefresh::Updated)
    }

    pub async fn spend_leaderboard(
        &self,
        filter: SpendLeaderboardFilter,
    ) -> Result<SpendLeaderboardReport, RepositoryError> {
        if !(1..=100).contains(&filter.limit) || !filter.period.is_valid_start(filter.period_start)
        {
            return Err(RepositoryError::Validation);
        }

        let period = filter.period.as_str();
        let snapshot = sqlx::query_as::<_, SpendLeaderboardPeriodRow>(
            "SELECT period_end, refreshed_at, total_cost_amount
             FROM spend_leaderboard_periods
             WHERE period = $1
               AND period_start = $2",
        )
        .bind(period)
        .bind(filter.period_start)
        .fetch_optional(&self.pool)
        .await?;

        let rows = sqlx::query_as::<_, SpendLeaderboardRow>(
            "SELECT entry.rank,
                    entry.user_id,
                    account_user.display_name,
                    entry.request_count,
                    entry.priced_request_count,
                    entry.total_tokens,
                    entry.cost_amount
             FROM spend_leaderboard_entries AS entry
             JOIN users AS account_user ON account_user.id = entry.user_id
             WHERE entry.period = $1
               AND entry.period_start = $2
             ORDER BY entry.rank
             LIMIT $3",
        )
        .bind(period)
        .bind(filter.period_start)
        .bind(filter.limit)
        .fetch_all(&self.pool)
        .await?;

        let previous_period_start = sqlx::query_scalar::<_, Option<NaiveDate>>(
            "SELECT max(period_start)
             FROM spend_leaderboard_periods
             WHERE period = $1
               AND period_start < $2",
        )
        .bind(period)
        .bind(filter.period_start)
        .fetch_one(&self.pool)
        .await?;
        let next_period_start = sqlx::query_scalar::<_, Option<NaiveDate>>(
            "SELECT min(period_start)
             FROM spend_leaderboard_periods
             WHERE period = $1
               AND period_start > $2",
        )
        .bind(period)
        .bind(filter.period_start)
        .fetch_one(&self.pool)
        .await?;

        let period_end = snapshot.as_ref().map_or_else(
            || filter.period.end_after(filter.period_start),
            |row| row.period_end,
        );
        let entries = rows
            .into_iter()
            .map(|row| SpendLeaderboardEntry {
                rank: row.rank,
                user_id: row.user_id,
                display_name: row.display_name,
                request_count: row.request_count,
                priced_request_count: row.priced_request_count,
                total_tokens: row.total_tokens,
                cost_amount: row.cost_amount,
            })
            .collect();

        Ok(SpendLeaderboardReport {
            period: period.into(),
            period_start: filter.period_start,
            period_end,
            refreshed_at: snapshot.as_ref().map(|row| row.refreshed_at),
            total_cost_amount: snapshot
                .as_ref()
                .map_or(rust_decimal::Decimal::ZERO, |row| row.total_cost_amount),
            previous_period_start,
            next_period_start,
            entries,
        })
    }
}

impl PostgresRequestLogRepository {
    /// Inserts one terminal event without changing schema-owned defaults.
    ///
    /// A duplicate id is successful only if every field owned by this event is
    /// identical after PostgreSQL's microsecond timestamp normalization.
    pub async fn insert(
        &self,
        event: &RequestLogEvent,
    ) -> Result<RequestLogInsertOutcome, RepositoryError> {
        let result = self
            .insert_batch(std::slice::from_ref(event))
            .await?
            .into_iter()
            .next()
            .expect("one input event produces one batch result");
        match result.outcome {
            RequestLogBatchInsertOutcome::Inserted => Ok(RequestLogInsertOutcome::Inserted),
            RequestLogBatchInsertOutcome::ExactDuplicate => {
                Ok(RequestLogInsertOutcome::ExactDuplicate)
            }
            RequestLogBatchInsertOutcome::DuplicateConflict => {
                Err(RepositoryError::DuplicateConflict { id: event.id })
            }
            RequestLogBatchInsertOutcome::InvalidResponseStatus { status } => {
                Err(RepositoryError::InvalidResponseStatus { status })
            }
        }
    }

    /// Persists financial facts before attempting the independent log projection.
    /// A projection error never rolls back already accepted financial evidence.
    pub async fn insert_batch(
        &self,
        events: &[RequestLogEvent],
    ) -> Result<Vec<RequestLogBatchInsertResult>, RepositoryError> {
        let accepted = self.metering().record_batch(events).await?;
        let projectable = events
            .iter()
            .zip(&accepted)
            .filter_map(|(event, outcome)| {
                (*outcome == MeteringWriteOutcome::Accepted).then_some(event.clone())
            })
            .collect::<Vec<_>>();
        let mut projected = self.project_batch(&projectable).await?.into_iter();
        Ok(events
            .iter()
            .zip(accepted)
            .map(|(event, outcome)| match outcome {
                MeteringWriteOutcome::Accepted => projected
                    .next()
                    .expect("projection preserves input cardinality"),
                MeteringWriteOutcome::Conflict => RequestLogBatchInsertResult {
                    request_log_id: event.id,
                    outcome: RequestLogBatchInsertOutcome::DuplicateConflict,
                },
            })
            .collect())
    }

    /// Projects events whose independent financial facts are already durable.
    ///
    /// Per-event validation and duplicate classification remain isolated so one
    /// malformed status or conflicting duplicate does not hide valid peers.
    /// Database-level failures still fail the whole statement transactionally;
    /// the worker falls back to single-event insertion on that exceptional path.
    pub(crate) async fn project_batch(
        &self,
        events: &[RequestLogEvent],
    ) -> Result<Vec<RequestLogBatchInsertResult>, RepositoryError> {
        if events.is_empty() {
            return Ok(Vec::new());
        }

        let mut outcomes = vec![None; events.len()];
        let mut valid = Vec::with_capacity(events.len());
        let mut first_valid_index = HashMap::<Uuid, usize>::with_capacity(events.len());
        for (index, event) in events.iter().enumerate() {
            let status = match event
                .response_status_code
                .map(validate_response_status)
                .transpose()
            {
                Ok(status) => status,
                Err(RepositoryError::InvalidResponseStatus { status }) => {
                    outcomes[index] =
                        Some(RequestLogBatchInsertOutcome::InvalidResponseStatus { status });
                    continue;
                }
                Err(error) => return Err(error),
            };
            first_valid_index.entry(event.id).or_insert(index);
            valid.push((index, status));
        }

        if !valid.is_empty() {
            let mut batch = RequestLogInsertBatch::with_capacity(valid.len());
            for (index, status) in &valid {
                batch.push(&events[*index], *status);
            }
            let inserted_ids = sqlx::query_scalar::<_, Uuid>(
                "INSERT INTO request_logs \
                 (id,started_at,completed_at,user_id,api_key_id,request_source,api_format,\
                  api_operation,request_protocol,client_model,upstream_model,model_rule_id,\
                  channel_group_id,channel_id,outcome,response_status_code,ttft_ms,\
                  total_duration_ms,output_tokens_per_second,input_tokens,cached_input_tokens,\
                  cache_write_tokens,output_tokens,model_id,currency,price_unit_tokens,\
                  price_effective_at,input_unit_price,cached_input_unit_price,\
                  cache_write_unit_price,output_unit_price,cost_amount,error_code,error_summary,\
                  reasoning_tokens,reasoning_effort,requested_service_tier,service_tier,peak_pricing,response_model) \
                 SELECT input.id,input.started_at,input.completed_at,input.user_id,input.api_key_id,\
                        input.request_source,input.api_format::api_format,input.api_operation,\
                        input.request_protocol,input.client_model,input.upstream_model,\
                        input.model_rule_id,input.channel_group_id,input.channel_id,input.outcome,\
                        input.response_status_code,input.ttft_ms,input.total_duration_ms,\
                        input.output_tokens_per_second,input.input_tokens,input.cached_input_tokens,\
                        input.cache_write_tokens,input.output_tokens,input.model_id,\
                        input.currency::char(3),input.price_unit_tokens,input.price_effective_at,\
                        input.input_unit_price,input.cached_input_unit_price,\
                        input.cache_write_unit_price,input.output_unit_price,input.cost_amount,\
                        input.error_code,input.error_summary,input.reasoning_tokens,\
                        input.reasoning_effort,input.requested_service_tier,input.service_tier,\
                        input.peak_pricing,input.response_model \
                 FROM UNNEST(\
                    $1::uuid[],$2::timestamptz[],$3::timestamptz[],$4::uuid[],$5::uuid[],\
                    $6::text[],$7::text[],$8::text[],$9::text[],$10::text[],$11::text[],\
                    $12::uuid[],$13::uuid[],$14::uuid[],$15::text[],$16::int2[],\
                    $17::int4[],$18::int4[],$19::numeric[],$20::int8[],$21::int8[],$22::int8[],\
                    $23::int8[],$24::uuid[],$25::text[],$26::int8[],$27::timestamptz[],\
                    $28::numeric[],$29::numeric[],$30::numeric[],$31::numeric[],$32::numeric[],\
                    $33::text[],$34::text[],$35::int8[],$36::text[],$37::text[],$38::text[],\
                    $39::bool[],$40::text[]\
                 ) AS input(\
                    id,started_at,completed_at,user_id,api_key_id,request_source,api_format,\
                    api_operation,request_protocol,client_model,upstream_model,model_rule_id,\
                    channel_group_id,channel_id,outcome,response_status_code,ttft_ms,\
                    total_duration_ms,output_tokens_per_second,input_tokens,cached_input_tokens,\
                    cache_write_tokens,output_tokens,model_id,currency,price_unit_tokens,\
                    price_effective_at,input_unit_price,cached_input_unit_price,\
                    cache_write_unit_price,output_unit_price,cost_amount,error_code,error_summary,\
                    reasoning_tokens,reasoning_effort,requested_service_tier,service_tier,peak_pricing,response_model\
                 ) \
                 ON CONFLICT (id) DO NOTHING \
                 RETURNING id",
            )
                .bind(&batch.ids)
                .bind(&batch.started_at)
                .bind(&batch.completed_at)
                .bind(&batch.user_ids)
                .bind(&batch.api_key_ids)
                .bind(&batch.request_sources)
                .bind(&batch.api_formats)
                .bind(&batch.api_operations)
                .bind(&batch.request_protocols)
                .bind(&batch.client_models)
                .bind(&batch.upstream_models)
                .bind(&batch.model_rule_ids)
                .bind(&batch.channel_group_ids)
                .bind(&batch.channel_ids)
                .bind(&batch.outcomes)
                .bind(&batch.response_status_codes)
                .bind(&batch.ttft_ms)
                .bind(&batch.total_duration_ms)
                .bind(&batch.output_tokens_per_second)
                .bind(&batch.input_tokens)
                .bind(&batch.cached_input_tokens)
                .bind(&batch.cache_write_tokens)
                .bind(&batch.output_tokens)
                .bind(&batch.model_ids)
                .bind(&batch.currencies)
                .bind(&batch.price_unit_tokens)
                .bind(&batch.price_effective_at)
                .bind(&batch.input_unit_price)
                .bind(&batch.cached_input_unit_price)
                .bind(&batch.cache_write_unit_price)
                .bind(&batch.output_unit_price)
                .bind(&batch.cost_amount)
                .bind(&batch.error_codes)
                .bind(&batch.error_summaries)
                .bind(&batch.reasoning_tokens)
                .bind(&batch.reasoning_efforts)
                .bind(&batch.requested_service_tiers)
                .bind(&batch.service_tiers)
                .bind(&batch.peak_pricing)
                .bind(&batch.response_models)
                .fetch_all(&self.pool)
                .await?
                .into_iter()
                .collect::<HashSet<_>>();

            let mut needs_existing = HashSet::new();
            for (index, _) in &valid {
                let event = &events[*index];
                if inserted_ids.contains(&event.id)
                    && first_valid_index.get(&event.id) == Some(index)
                {
                    outcomes[*index] = Some(RequestLogBatchInsertOutcome::Inserted);
                } else {
                    needs_existing.insert(event.id);
                }
            }

            if !needs_existing.is_empty() {
                let ids = needs_existing.iter().copied().collect::<Vec<_>>();
                let existing = sqlx::query_as::<_, StoredRequestLog>(
                    "SELECT id,started_at,completed_at,user_id,api_key_id,request_source,\
                            api_format::text AS api_format,api_operation,request_protocol,\
                            client_model,upstream_model,model_rule_id,channel_group_id,channel_id,outcome,\
                            response_status_code,ttft_ms,total_duration_ms,\
                            output_tokens_per_second,input_tokens,cached_input_tokens,\
                            cache_write_tokens,output_tokens,reasoning_tokens,\
                            model_id,currency,price_unit_tokens,price_effective_at,input_unit_price,\
                            cached_input_unit_price,cache_write_unit_price,output_unit_price,\
                            cost_amount,error_code,error_summary,reasoning_effort,\
                            requested_service_tier,service_tier,peak_pricing,response_model \
                     FROM request_logs WHERE id = ANY($1)",
                )
                .bind(&ids)
                .fetch_all(&self.pool)
                .await?
                .into_iter()
                .map(|row| (row.id, row))
                .collect::<HashMap<_, _>>();

                for (index, status) in &valid {
                    if outcomes[*index].is_some() {
                        continue;
                    }
                    let event = &events[*index];
                    let stored = existing
                        .get(&event.id)
                        .ok_or(RepositoryError::DuplicateDisappeared { id: event.id })?;
                    outcomes[*index] = Some(
                        if stored.matches(
                            event,
                            normalize_timestamp(event.started_at),
                            normalize_timestamp(event.completed_at),
                            *status,
                        ) {
                            RequestLogBatchInsertOutcome::ExactDuplicate
                        } else {
                            RequestLogBatchInsertOutcome::DuplicateConflict
                        },
                    );
                }
            }
        }

        Ok(events
            .iter()
            .zip(outcomes)
            .map(|(event, outcome)| RequestLogBatchInsertResult {
                request_log_id: event.id,
                outcome: outcome.expect("every batch input receives an outcome"),
            })
            .collect())
    }
}

impl PostgresSettlementRepository {
    /// Claims and applies one eligible financial fact in a single transaction.
    ///
    /// The unique settlement receipt is the sole settlement claim. If a
    /// later account update fails, the transaction rolls back the claim too.
    /// This lets a durable recovery scan retry safely after worker restarts or
    /// transient database failures.
    pub async fn settle(
        &self,
        request_log_id: Uuid,
    ) -> Result<RequestLogSettlementOutcome, RepositoryError> {
        Ok(self
            .settle_batch(&[request_log_id])
            .await?
            .into_iter()
            .next()
            .expect("one request-log id produces one settlement outcome")
            .1)
    }

    /// Claims and applies a set of billable terminal logs with batched account
    /// updates in one transaction.
    ///
    /// Costs are aggregated per user and API key before those account rows are
    /// updated. The returned vector is deduplicated by request-log id while
    /// preserving first-seen input order.
    pub async fn settle_batch(
        &self,
        request_log_ids: &[Uuid],
    ) -> Result<Vec<(Uuid, RequestLogSettlementOutcome)>, RepositoryError> {
        let mut seen = HashSet::with_capacity(request_log_ids.len());
        let request_log_ids = request_log_ids
            .iter()
            .copied()
            .filter(|id| seen.insert(*id))
            .collect::<Vec<_>>();
        if request_log_ids.is_empty() {
            return Ok(Vec::new());
        }

        let mut transaction = self.pool.begin().await?;
        let claimed = sqlx::query_as::<_, ClaimedRequestLog>(
            "WITH claimed AS (
                INSERT INTO request_settlements(request_id,cost_amount,currency)
                SELECT fact.id,fact.cost_amount,fact.currency
                FROM request_metering_facts AS fact
                JOIN api_keys AS key ON key.id=fact.api_key_id AND key.user_id=fact.user_id
                WHERE fact.id=ANY($1) AND fact.amount_state IN ('priced','zero_by_policy')
                  AND NOT EXISTS (SELECT 1 FROM request_settlements WHERE request_id=fact.id)
                ORDER BY fact.id
                ON CONFLICT (request_id) DO NOTHING
                RETURNING request_id,cost_amount
             )
             SELECT fact.id,fact.user_id,fact.api_key_id,claimed.cost_amount
             FROM claimed JOIN request_metering_facts AS fact ON fact.id=claimed.request_id",
        )
        .bind(&request_log_ids)
        .fetch_all(&mut *transaction)
        .await?;

        let claimed_ids = claimed.iter().map(|row| row.id).collect::<HashSet<_>>();
        let unclaimed_ids = request_log_ids
            .iter()
            .copied()
            .filter(|id| !claimed_ids.contains(id))
            .collect::<Vec<_>>();
        let eligibility = if unclaimed_ids.is_empty() {
            HashMap::new()
        } else {
            sqlx::query_as::<_, SettlementEligibility>(
                "SELECT log.id,
                        receipt.settled_at AS billed_at,
                        log.cost_amount,
                        key.user_id AS api_key_user_id,
                        log.user_id
                 FROM request_metering_facts AS log
                 LEFT JOIN request_settlements AS receipt ON receipt.request_id=log.id
                 LEFT JOIN api_keys AS key ON key.id = log.api_key_id
                 WHERE log.id = ANY($1)",
            )
            .bind(&unclaimed_ids)
            .fetch_all(&mut *transaction)
            .await?
            .into_iter()
            .map(|row| (row.id, row))
            .collect::<HashMap<_, _>>()
        };

        let mut quota_by_api_key = HashMap::new();
        if !claimed.is_empty() {
            let mut user_costs = BTreeMap::<Uuid, rust_decimal::Decimal>::new();
            let mut api_key_costs = BTreeMap::<(Uuid, Uuid), rust_decimal::Decimal>::new();
            for row in &claimed {
                *user_costs.entry(row.user_id).or_default() += row.cost_amount;
                *api_key_costs
                    .entry((row.api_key_id, row.user_id))
                    .or_default() += row.cost_amount;
            }

            sqlx::query("SELECT id FROM users WHERE id=ANY($1) ORDER BY id FOR NO KEY UPDATE")
                .bind(user_costs.keys().copied().collect::<Vec<_>>())
                .fetch_all(&mut *transaction)
                .await?;
            sqlx::query("SELECT id FROM api_keys WHERE id=ANY($1) ORDER BY id FOR NO KEY UPDATE")
                .bind(api_key_costs.keys().map(|(id, _)| *id).collect::<Vec<_>>())
                .fetch_all(&mut *transaction)
                .await?;

            let mut users = QueryBuilder::<Postgres>::new(
                "UPDATE users AS account \
                 SET balance_amount = account.balance_amount - batch.cost_amount \
                 FROM (",
            );
            users.push_values(user_costs.iter(), |mut row, (user_id, cost_amount)| {
                row.push_bind(*user_id).push_bind(*cost_amount);
            });
            users.push(
                ") AS batch(user_id,cost_amount) \
                 WHERE account.id = batch.user_id \
                 RETURNING account.id",
            );
            let updated_users = users
                .build_query_scalar::<Uuid>()
                .fetch_all(&mut *transaction)
                .await?
                .into_iter()
                .collect::<HashSet<_>>();
            if updated_users.len() != user_costs.len() {
                return Err(RepositoryError::SettlementClaimInvalidated { id: claimed[0].id });
            }

            let mut api_keys = QueryBuilder::<Postgres>::new(
                "UPDATE api_keys AS key \
                 SET quota_used_amount = key.quota_used_amount + batch.cost_amount \
                 FROM (",
            );
            api_keys.push_values(
                api_key_costs.iter(),
                |mut row, ((api_key_id, user_id), cost_amount)| {
                    row.push_bind(*api_key_id)
                        .push_bind(*user_id)
                        .push_bind(*cost_amount);
                },
            );
            api_keys.push(
                ") AS batch(api_key_id,user_id,cost_amount) \
                 WHERE key.id = batch.api_key_id \
                   AND key.user_id = batch.user_id \
                 RETURNING key.id,key.quota_used_amount",
            );
            quota_by_api_key = api_keys
                .build_query_as::<UpdatedApiKey>()
                .fetch_all(&mut *transaction)
                .await?
                .into_iter()
                .map(|row| (row.id, row.quota_used_amount))
                .collect();
            if quota_by_api_key.len() != api_key_costs.len() {
                return Err(RepositoryError::SettlementClaimInvalidated { id: claimed[0].id });
            }
        }

        let claimed = claimed
            .into_iter()
            .map(|row| {
                let quota_used_amount = quota_by_api_key
                    .get(&row.api_key_id)
                    .copied()
                    .ok_or(RepositoryError::SettlementClaimInvalidated { id: row.id })?;
                Ok((
                    row.id,
                    RequestLogSettlementOutcome::Settled {
                        request_log_id: row.id,
                        api_key_id: row.api_key_id,
                        quota_used_amount,
                    },
                ))
            })
            .collect::<Result<HashMap<_, _>, RepositoryError>>()?;
        let outcomes = request_log_ids
            .iter()
            .map(|id| {
                let outcome = claimed.get(id).cloned().unwrap_or_else(|| {
                    eligibility.get(id).map_or(
                        RequestLogSettlementOutcome::NotFound,
                        settlement_outcome_from_eligibility,
                    )
                });
                (*id, outcome)
            })
            .collect();
        sqlx::query("DELETE FROM request_settlement_pending WHERE request_id=ANY($1)")
            .bind(claimed.keys().copied().collect::<Vec<_>>())
            .execute(&mut *transaction)
            .await?;
        transaction.commit().await?;
        Ok(outcomes)
    }

    /// Reconciles a bounded oldest-first slice of durable, eligible logs.
    ///
    /// Unknown, invalid-price and account-mismatch facts remain for
    /// reconciliation rather than blocking eligible pending work.
    pub async fn settle_pending(
        &self,
        limit: i64,
    ) -> Result<Vec<RequestLogSettlementOutcome>, RepositoryError> {
        let mut transaction = self.pool.begin().await?;
        // Recovery is best-effort and must not monopolize the settlement stage
        // behind an administrative table lock. Immediate event persistence
        // keeps its existing longer timeout and remains the durable path.
        sqlx::query("SET LOCAL lock_timeout = '100ms'")
            .execute(&mut *transaction)
            .await?;
        let request_log_ids =
            sqlx::query_scalar::<_, Uuid>(include_str!("../settlement_pending_postgres.sql"))
                .bind(limit.max(1))
                .fetch_all(&mut *transaction)
                .await?;
        transaction.commit().await?;
        Ok(self
            .settle_batch(&request_log_ids)
            .await?
            .into_iter()
            .map(|(_, outcome)| outcome)
            .collect())
    }
}

pub(in crate::persistence) fn redact_self_service_request_log(log: &mut ConsoleRequestLog) {
    log.user_name = None;
    log.channel_id = None;
    log.channel_name = None;
}

pub(super) const CONSOLE_REQUEST_LOG_COLUMNS: &str = "log.id,log.started_at,log.completed_at,log.user_id,request_user.display_name AS user_name,log.api_key_id,log.request_source,log.api_format::text AS api_format,log.api_operation,log.request_protocol,log.client_model,log.reasoning_effort,log.requested_service_tier,log.service_tier,log.upstream_model,log.response_model,log.model_rule_id,log.channel_group_id,channel_group.label AS channel_group_name,log.channel_id,channel.label AS channel_name,log.outcome,log.response_status_code,log.ttft_ms,log.total_duration_ms,log.output_tokens_per_second,log.input_tokens,log.cached_input_tokens,log.cache_write_tokens,log.output_tokens,log.reasoning_tokens,log.cost_amount,log.peak_pricing,log.error_code,log.error_summary,receipt.settled_at AS billed_at";

pub(super) async fn query_console_request_log(
    pool: &PgPool,
    id: Uuid,
    owner_user_id: Option<Uuid>,
) -> Result<Option<ConsoleRequestLog>, RepositoryError> {
    let mut query = QueryBuilder::<Postgres>::new(format!(
        "SELECT {CONSOLE_REQUEST_LOG_COLUMNS}
         FROM request_logs AS log
         LEFT JOIN request_settlements AS receipt ON receipt.request_id=log.id
         JOIN users AS request_user ON request_user.id = log.user_id
         LEFT JOIN group_identity_registry AS channel_group ON channel_group.id = log.channel_group_id
         LEFT JOIN channel_identity_registry AS channel ON channel.id = log.channel_id
         WHERE log.id = "
    ));
    query.push_bind(id);
    if let Some(user_id) = owner_user_id {
        query.push(" AND log.user_id = ").push_bind(user_id);
    }
    query
        .build_query_as::<ConsoleRequestLog>()
        .fetch_optional(pool)
        .await
        .map_err(RepositoryError::from)
}

pub(super) async fn query_console_request_logs(
    pool: &PgPool,
    owner_user_id: Option<Uuid>,
    filter: RequestLogFilter,
) -> Result<PageResult<ConsoleRequestLog>, RepositoryError> {
    let page = filter.window(owner_user_id)?;
    let mut query = QueryBuilder::<Postgres>::new(format!(
        "SELECT {CONSOLE_REQUEST_LOG_COLUMNS}
         FROM request_logs AS log
         LEFT JOIN request_settlements AS receipt ON receipt.request_id=log.id
         JOIN users AS request_user ON request_user.id = log.user_id
         LEFT JOIN group_identity_registry AS channel_group ON channel_group.id = log.channel_group_id
         LEFT JOIN channel_identity_registry AS channel ON channel.id = log.channel_id
         WHERE TRUE"
    ));
    if let Some(user_id) = owner_user_id {
        query.push(" AND log.user_id = ").push_bind(user_id);
    }
    if let Some(user_id) = filter.user_id {
        query.push(" AND log.user_id = ").push_bind(user_id);
    }
    if let Some(api_key_id) = filter.api_key_id {
        query.push(" AND log.api_key_id = ").push_bind(api_key_id);
    }
    if let Some(model) = filter.model {
        query.push(" AND log.client_model = ").push_bind(model);
    }
    if let Some(api_format) = filter.api_format {
        query
            .push(" AND log.api_format::text = ")
            .push_bind(api_format);
    }
    if let Some(api_operation) = filter.api_operation {
        query
            .push(" AND log.api_operation = ")
            .push_bind(api_operation);
    }
    if let Some(outcome) = filter.outcome {
        query.push(" AND log.outcome = ").push_bind(outcome);
    }
    if let Some(started_after) = filter.started_after {
        query
            .push(" AND log.started_at >= ")
            .push_bind(started_after);
    }
    if let Some(started_before) = filter.started_before {
        query
            .push(" AND log.started_at <= ")
            .push_bind(started_before);
    }
    if let Some(billed) = filter.billed {
        if billed {
            query.push(" AND receipt.settled_at IS NOT NULL");
        } else {
            query.push(" AND receipt.settled_at IS NULL");
        }
    }
    page.push_postgres(&mut query, "log.started_at", "log.id");
    let items = query
        .build_query_as::<ConsoleRequestLog>()
        .fetch_all(pool)
        .await?;
    Ok(page.finish(items, None, |log| (log.started_at, log.id)))
}
