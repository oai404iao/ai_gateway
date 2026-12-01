import { useMemo, useState } from "react";
import { resourceLabels } from "@/lib/resource-labels";
import { Coins, Gauge, Hash, Sparkles, Zap } from "lucide-react";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";
import { Link, useSearchParams } from "react-router";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/ui/spinner";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import {
  ChartContainer,
  ChartLegend,
  ChartLegendContent,
  ChartTooltip,
  ChartTooltipContent,
  type ChartConfig,
} from "@/components/ui/chart";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { AsyncResource } from "@/components/shared/async-resource";
import { EmptyState } from "@/components/shared/empty-state";
import {
  ApiKeyFilterCombobox,
  UserFilterCombobox,
} from "@/components/shared/entity-filter-comboboxes";
import { ResourceTable, type Column } from "@/components/shared/resource-table";
import { StatusBadge } from "@/components/shared/status-badge";
import { useAdminApiKey, useRoutingGroups, useLogicalChannels } from "@/features/admin/api";
import {
  useCostStatistics,
  type CostStatisticsFilters,
  type CostStatisticsScope,
} from "@/features/statistics/api";
import type {
  CostStatisticsChannel,
  CostStatisticsModel,
  StatisticsGranularity,
} from "@/api/types";
import { formatDateTime } from "@/lib/dates";
import { formatInteger, formatNumber, formatTokens, formatUsd } from "@/lib/formatters";
import { apiFormatLabel } from "@/lib/permissions";
import { useI18n } from "@/app/i18n";
import { UsageTrend } from "./usage-trend";
import { modelIdentity, ownLogsLink, type UsageMetric } from "./usage-window";

import {
  cacheRate,
  CHART_COLORS,
  defaultDraft,
  draftFromSearchParams,
  formatRate,
  numericAmount,
  quickRangeDraft,
  sameCostStatisticsFilters,
  searchParamsForFilters,
  toFilters,
  type CostFilterDraft,
  type QuickRange,
} from "./cost-statistics-helpers";
import { SummaryCard } from "./cost-statistics-summary-card";

export function CostStatisticsPanel({ scope }: { scope: CostStatisticsScope }) {
  const [searchParams, setSearchParams] = useSearchParams();
  const [modelSort, setModelSort] = useState<UsageMetric>("cost_amount");
  const [initialDraft] = useState(() => draftFromSearchParams(searchParams, scope));
  const [draft, setDraft] = useState<CostFilterDraft>(initialDraft);
  const [filters, setFilters] = useState<CostStatisticsFilters>(
    () => toFilters(initialDraft) as CostStatisticsFilters,
  );
  const [quickRange, setQuickRange] = useState<QuickRange | null>(() =>
    scope === "own" || searchParams.has("started_after") || searchParams.has("started_before")
      ? null
      : "today",
  );
  const { data, isLoading, isFetching, isPlaceholderData, error, refetch } = useCostStatistics(
    scope,
    filters,
  );
  const isSystemView = scope === "system";
  const channels = useLogicalChannels(isSystemView);
  const channelGroups = useRoutingGroups(isSystemView);
  const selectedAdminKey = useAdminApiKey(isSystemView && draft.api_key_id ? draft.api_key_id : "");
  const { t } = useI18n();

  const runQuery = (next: CostStatisticsFilters) => {
    setSearchParams(searchParamsForFilters(next, scope), { replace: true });
    if (sameCostStatisticsFilters(filters, next)) {
      void refetch();
      return;
    }
    setFilters(next);
  };

  const channelGroupNames = new Map(
    (channelGroups.data ?? []).map((group) => [group.id, group.name]),
  );
  const channelOptions = (channels.data ?? [])
    .map((channel) => ({
      id: channel.id,
      name: `${channelGroupNames.get(channel.group_id) ?? t("Unavailable channel group")} · ${channel.name}`,
    }))
    .sort((left, right) => left.name.localeCompare(right.name));
  const channelLabels = resourceLabels(channelOptions);

  const apply = () => {
    const next = toFilters(draft);
    if (!next) {
      toast.error(t("Enter a valid statistics time range."));
      return;
    }
    const startedAt = new Date(next.started_after).getTime();
    const endedAt = new Date(next.started_before).getTime();
    if (startedAt >= endedAt) {
      toast.error(t("The start time must be before the end time."));
      return;
    }
    const maxDays = next.granularity === "hour" ? 31 : 366;
    if (endedAt - startedAt > maxDays * 24 * 60 * 60 * 1000) {
      toast.error(
        t("The selected {granularity} range cannot exceed {days} days.", {
          granularity: t(next.granularity === "hour" ? "hourly" : "daily"),
          days: maxDays,
        }),
      );
      return;
    }
    runQuery(next);
  };

  const clear = () => {
    const next = defaultDraft();
    setDraft(next);
    runQuery(toFilters(next) as CostStatisticsFilters);
    setQuickRange("today");
  };

  const applyQuickRange = (range: QuickRange) => {
    const next = quickRangeDraft(range, draft);
    setDraft(next);
    runQuery(toFilters(next) as CostStatisticsFilters);
    setQuickRange(range);
  };

  const chart = useMemo(() => {
    if (!data || !isSystemView) {
      return { config: {} satisfies ChartConfig, data: [], series: [] };
    }
    const ranked = data.models
      .map((model) => ({ model, amount: numericAmount(model.cost_amount) }))
      .filter((item) => item.amount > 0)
      .sort((left, right) => right.amount - left.amount);
    const topModels = ranked.slice(0, 7);
    const topIdentities = new Set(topModels.map((item) => modelIdentity(item.model)));
    const series: Array<{
      key: string;
      label: string;
      identity: string | null;
    }> = topModels.map((item, index) => ({
      key: `model_${index}`,
      label: `${item.model.model} · ${apiFormatLabel(item.model.api_format)}`,
      identity: modelIdentity(item.model),
    }));
    if (ranked.length > topModels.length) {
      series.push({
        key: "other_models",
        label: t("Other models"),
        identity: null,
      });
    }
    const config = Object.fromEntries(
      series.map((item, index) => [
        item.key,
        {
          label: item.label,
          color: CHART_COLORS[index % CHART_COLORS.length],
        },
      ]),
    ) satisfies ChartConfig;
    const points = data.buckets.map((bucket) => {
      const point: Record<string, number | string> = { bucket: bucket.started_at };
      for (const item of series) {
        point[item.key] =
          item.identity === null
            ? bucket.models
                .filter((model) => !topIdentities.has(modelIdentity(model)))
                .reduce((sum, model) => sum + numericAmount(model.cost_amount), 0)
            : numericAmount(
                bucket.models.find((model) => modelIdentity(model) === item.identity)
                  ?.cost_amount ?? "0",
              );
      }
      return point;
    });
    return { config, data: points, series };
  }, [data, isSystemView, t]);

  const modelRows = useMemo(() => {
    if (!data) return [];
    return [...data.models].sort((left, right) => {
      return (
        Number(right[modelSort]) - Number(left[modelSort]) ||
        right.request_count - left.request_count
      );
    });
  }, [data, modelSort]);
  const channelRows = useMemo(() => {
    if (!data) return [];
    return [...data.channels].sort((left, right) => {
      const costDelta = numericAmount(right.cost_amount) - numericAmount(left.cost_amount);
      return costDelta || right.request_count - left.request_count;
    });
  }, [data]);
  const channelRowLabels = resourceLabels(channelRows);

  const columns: Column<CostStatisticsModel>[] = [
    {
      key: "model",
      header: t("Requested model"),
      render: (model) =>
        isSystemView ? (
          <span className="font-medium">{model.model}</span>
        ) : (
          <Link
            className="font-medium underline-offset-4 hover:underline"
            to={ownLogsLink(filters, {
              model: model.model,
              api_format: model.api_format,
              ...(filters.api_key_id ? { api_key_id: filters.api_key_id } : {}),
            })}
            title={t("Related requests for {model}", { model: model.model })}
            aria-label={t("Related requests for {model}", {
              model: `${model.model} · ${apiFormatLabel(model.api_format)}`,
            })}
          >
            {model.model}
          </Link>
        ),
    },
    {
      key: "format",
      header: t("Format"),
      render: (model) => (
        <StatusBadge
          value={model.api_format}
          label={apiFormatLabel(model.api_format)}
          variant="info"
        />
      ),
    },
    {
      key: "requests",
      header: t("Requests"),
      className: "text-right tabular-nums",
      render: (model) => formatInteger(model.request_count),
    },
    {
      key: "success",
      header: t("Success rate"),
      className: "text-right tabular-nums",
      render: (model) => formatRate(model.success_rate),
    },
    {
      key: "tokens",
      header: t("Total tokens"),
      className: "text-right tabular-nums",
      render: (model) => formatTokens(model.total_tokens),
    },
    {
      key: "input_tokens",
      header: t("Input tokens"),
      className: "text-right tabular-nums",
      render: (model) => formatTokens(model.input_tokens),
    },
    {
      key: "cached_input_tokens",
      header: t("Cache hit tokens"),
      className: "text-right tabular-nums",
      render: (model) => formatTokens(model.cached_input_tokens),
    },
    {
      key: "cache_rate",
      header: t("Cache rate"),
      className: "text-right tabular-nums",
      render: (model) => formatRate(cacheRate(model.input_tokens, model.cached_input_tokens)),
    },
    {
      key: "cache_write_tokens",
      header: t("Cache write tokens"),
      className: "text-right tabular-nums",
      render: (model) => formatTokens(model.cache_write_tokens),
    },
    {
      key: "output_tokens",
      header: t("Output tokens"),
      className: "text-right tabular-nums",
      render: (model) => formatTokens(model.output_tokens),
    },
    {
      key: "cost",
      header: t("Cost"),
      className: "text-right tabular-nums",
      render: (model) => formatUsd(model.cost_amount),
    },
  ];
  const channelColumns: Column<CostStatisticsChannel>[] = [
    {
      key: "channel",
      header: t("Channel"),
      render: (channel) => <span className="font-medium">{channelRowLabels.get(channel.id)}</span>,
    },
    {
      key: "requests",
      header: t("Requests"),
      className: "text-right tabular-nums",
      render: (channel) => formatInteger(channel.request_count),
    },
    {
      key: "success",
      header: t("Success rate"),
      className: "text-right tabular-nums",
      render: (channel) => formatRate(channel.success_rate),
    },
    {
      key: "tokens",
      header: t("Total tokens"),
      className: "text-right tabular-nums",
      render: (channel) => formatTokens(channel.total_tokens),
    },
    {
      key: "input_tokens",
      header: t("Input tokens"),
      className: "text-right tabular-nums",
      render: (channel) => formatTokens(channel.input_tokens),
    },
    {
      key: "cached_input_tokens",
      header: t("Cache hit tokens"),
      className: "text-right tabular-nums",
      render: (channel) => formatTokens(channel.cached_input_tokens),
    },
    {
      key: "cache_rate",
      header: t("Cache rate"),
      className: "text-right tabular-nums",
      render: (channel) => formatRate(cacheRate(channel.input_tokens, channel.cached_input_tokens)),
    },
    {
      key: "cache_write_tokens",
      header: t("Cache write tokens"),
      className: "text-right tabular-nums",
      render: (channel) => formatTokens(channel.cache_write_tokens),
    },
    {
      key: "output_tokens",
      header: t("Output tokens"),
      className: "text-right tabular-nums",
      render: (channel) => formatTokens(channel.output_tokens),
    },
    {
      key: "cost",
      header: t("Cost"),
      className: "text-right tabular-nums",
      render: (channel) => formatUsd(channel.cost_amount),
    },
  ];

  const filterFields = (
    <FieldGroup className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
      <Field className="md:col-span-2 xl:col-span-3">
        <FieldLabel id="statistics-quick-range-label">{t("Quick range")}</FieldLabel>
        <ToggleGroup
          value={quickRange ? [quickRange] : []}
          onValueChange={(values) => {
            const value = values[0];
            if (value) applyQuickRange(value as QuickRange);
          }}
          variant="outline"
          spacing={0}
          aria-labelledby="statistics-quick-range-label"
        >
          {(
            [
              ["today", "Today"],
              ["this_week", "This week"],
              ["this_month", "This month"],
            ] as const
          ).map(([value, label]) => (
            <ToggleGroupItem key={value} value={value} aria-label={t(label)}>
              {t(label)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </Field>
      <Field>
        <FieldLabel htmlFor="statistics_started_after">{t("From")}</FieldLabel>
        <Input
          id="statistics_started_after"
          type="datetime-local"
          step={1}
          value={draft.started_after}
          onChange={(event) => {
            setQuickRange(null);
            setDraft((current) => ({
              ...current,
              started_after: event.target.value,
            }));
          }}
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="statistics_started_before">{t("To")}</FieldLabel>
        <Input
          id="statistics_started_before"
          type="datetime-local"
          step={1}
          value={draft.started_before}
          onChange={(event) => {
            setQuickRange(null);
            setDraft((current) => ({
              ...current,
              started_before: event.target.value,
            }));
          }}
        />
      </Field>
      <Field>
        <FieldLabel>{t("Granularity")}</FieldLabel>
        <ToggleGroup
          value={[draft.granularity]}
          onValueChange={(values) => {
            const value = values[0];
            if (value) {
              setQuickRange(null);
              setDraft((current) => ({
                ...current,
                granularity: value as StatisticsGranularity,
              }));
            }
          }}
          variant="outline"
          spacing={0}
          aria-label={t("Granularity")}
        >
          <ToggleGroupItem value="hour" aria-label={t("Hourly")}>
            {t("Hourly")}
          </ToggleGroupItem>
          <ToggleGroupItem value="day" aria-label={t("Daily")}>
            {t("Daily")}
          </ToggleGroupItem>
        </ToggleGroup>
      </Field>
      {isSystemView ? (
        <Field>
          <FieldLabel htmlFor="statistics_user">{t("User")}</FieldLabel>
          <UserFilterCombobox
            id="statistics_user"
            ariaLabel={t("User")}
            value={draft.user_id}
            onValueChange={(userId) => {
              setDraft((current) => ({
                ...current,
                user_id: userId,
                api_key_id:
                  current.api_key_id && (!userId || selectedAdminKey.data?.data.user_id === userId)
                    ? current.api_key_id
                    : "",
              }));
            }}
          />
        </Field>
      ) : null}
      <Field>
        <FieldLabel htmlFor="statistics_api_key">{t("API key")}</FieldLabel>
        <ApiKeyFilterCombobox
          id="statistics_api_key"
          ariaLabel={t("API key")}
          scope={scope}
          userId={isSystemView ? draft.user_id : undefined}
          value={draft.api_key_id}
          onValueChange={(apiKeyId) =>
            setDraft((current) => ({
              ...current,
              api_key_id: apiKeyId,
            }))
          }
        />
      </Field>
      {isSystemView ? (
        <Field>
          <FieldLabel htmlFor="statistics_channel">{t("Channel")}</FieldLabel>
          <Select
            value={draft.channel_id || "__all__"}
            onValueChange={(value) =>
              setDraft((current) => ({
                ...current,
                channel_id: value === "__all__" ? "" : value,
              }))
            }
          >
            <SelectTrigger id="statistics_channel">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                <SelectItem value="__all__">{t("All channels")}</SelectItem>
                {draft.channel_id &&
                  !channelOptions.some((channel) => channel.id === draft.channel_id) && (
                    <SelectItem value={draft.channel_id} disabled>
                      {t("Unavailable")}
                    </SelectItem>
                  )}
                {channelOptions.map((channel) => (
                  <SelectItem key={channel.id} value={channel.id}>
                    {channelLabels.get(channel.id)}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
      ) : null}
      <Field className="justify-end">
        <FieldLabel className="sr-only">{t("Filter actions")}</FieldLabel>
        <div className="flex gap-2">
          <Button onClick={apply} disabled={isFetching}>
            {isFetching ? <Spinner data-icon="inline-start" /> : null}
            {t("Apply")}
          </Button>
          <Button variant="outline" onClick={clear}>
            {t("Clear")}
          </Button>
        </div>
      </Field>
    </FieldGroup>
  );

  return (
    <div className="flex min-w-0 flex-col gap-6">
      {isSystemView ? (
        <Card>
          <CardHeader>
            <CardTitle>{t("Filters")}</CardTitle>
          </CardHeader>
          <CardContent>{filterFields}</CardContent>
        </Card>
      ) : (
        <details className="rounded-md border">
          <summary className="cursor-pointer px-4 py-3 text-sm font-medium focus-visible:outline-ring">
            {t("Filters")}
            <span className="ml-3 text-xs font-normal text-muted-foreground">
              {formatDateTime(filters.started_after)} – {formatDateTime(filters.started_before)} ·{" "}
              {t(filters.granularity === "hour" ? "Hourly" : "Daily")}
            </span>
          </summary>
          <div className="px-4 pb-4">{filterFields}</div>
        </details>
      )}

      <AsyncResource
        isLoading={isLoading}
        isPlaceholderData={isPlaceholderData}
        error={error}
        fallback={
          <div className="flex flex-col gap-6">
            <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-5">
              {[0, 1, 2, 3, 4].map((item) => (
                <Skeleton key={item} className="h-24 w-full rounded-xl" />
              ))}
            </div>
            <Skeleton className="h-80 w-full rounded-xl" />
          </div>
        }
      >
        {data ? (
          <>
            {isSystemView ? (
              <>
                <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-5">
                  <SummaryCard
                    title={t("Requests")}
                    value={formatInteger(data.summary.request_count)}
                    description={t("{count} priced requests", {
                      count: formatInteger(data.summary.priced_request_count),
                    })}
                    icon={Hash}
                  />
                  <SummaryCard
                    title={t("Total cost")}
                    value={
                      data.summary.priced_request_count > 0
                        ? formatUsd(data.summary.cost_amount)
                        : "—"
                    }
                    icon={Coins}
                  />
                  <SummaryCard
                    title={t("Total tokens")}
                    value={formatTokens(data.summary.total_tokens)}
                    description={
                      <div className="grid grid-cols-2 gap-x-3 gap-y-1">
                        <span>
                          {t("Input tokens")}: {formatTokens(data.summary.input_tokens)}
                        </span>
                        <span>
                          {t("Cache hit tokens")}: {formatTokens(data.summary.cached_input_tokens)}
                        </span>
                        <span>
                          {t("Cache write tokens")}: {formatTokens(data.summary.cache_write_tokens)}
                        </span>
                        <span>
                          {t("Output tokens")}: {formatTokens(data.summary.output_tokens)}
                        </span>
                        <span className="col-span-2">
                          {t("Cache rate")}:{" "}
                          {formatRate(
                            cacheRate(data.summary.input_tokens, data.summary.cached_input_tokens),
                          )}
                        </span>
                      </div>
                    }
                    icon={Sparkles}
                  />
                  <SummaryCard
                    title={t("Average RPM")}
                    value={formatNumber(data.summary.average_rpm)}
                    icon={Gauge}
                  />
                  <SummaryCard
                    title={t("Average TPM")}
                    value={formatTokens(data.summary.average_tpm)}
                    icon={Zap}
                  />
                </div>

                <Card>
                  <CardHeader>
                    <CardTitle>{t("Cost trend by model")}</CardTitle>
                    <CardDescription>
                      {t("UTC buckets displayed in your browser's local time.")}
                    </CardDescription>
                  </CardHeader>
                  <CardContent>
                    {chart.series.length === 0 ? (
                      <EmptyState title={t("No priced requests")} className="py-12" />
                    ) : (
                      <ChartContainer config={chart.config} className="h-80 w-full">
                        <BarChart accessibilityLayer data={chart.data}>
                          <CartesianGrid vertical={false} />
                          <XAxis
                            dataKey="bucket"
                            tickLine={false}
                            axisLine={false}
                            tickMargin={8}
                            minTickGap={24}
                            tickFormatter={(value) => formatDateTime(String(value))}
                          />
                          <YAxis
                            tickLine={false}
                            axisLine={false}
                            width="auto"
                            tickFormatter={(value) => formatUsd(value)}
                          />
                          <ChartTooltip
                            cursor={false}
                            content={
                              <ChartTooltipContent
                                indicator="line"
                                valueFormatter={formatUsd}
                                labelFormatter={(value) => formatDateTime(String(value))}
                              />
                            }
                          />
                          <ChartLegend content={<ChartLegendContent className="flex-wrap" />} />
                          {chart.series.map((item) => (
                            <Bar
                              key={item.key}
                              dataKey={item.key}
                              stackId="cost"
                              fill={`var(--color-${item.key})`}
                              maxBarSize={48}
                            />
                          ))}
                        </BarChart>
                      </ChartContainer>
                    )}
                  </CardContent>
                </Card>
              </>
            ) : (
              <>
                <UsageTrend
                  key={`${data.started_at}/${data.ended_at}/${data.granularity}/${filters.api_key_id ?? ""}`}
                  report={data}
                  groupByDay={data.granularity === "hour" && data.buckets.length > 48}
                  apiKeyId={filters.api_key_id}
                />
                <dl className="flex flex-wrap gap-x-6 gap-y-3 text-xs tabular-nums">
                  {[
                    ["Input tokens", formatTokens(data.summary.input_tokens)],
                    ["Cache hit tokens", formatTokens(data.summary.cached_input_tokens)],
                    ["Cache write tokens", formatTokens(data.summary.cache_write_tokens)],
                    [
                      "Cache rate",
                      formatRate(
                        cacheRate(data.summary.input_tokens, data.summary.cached_input_tokens),
                      ),
                    ],
                    ["Output tokens", formatTokens(data.summary.output_tokens)],
                    ["Priced requests", formatInteger(data.summary.priced_request_count)],
                    ["Average RPM", formatNumber(data.summary.average_rpm)],
                    ["Average TPM", formatTokens(data.summary.average_tpm)],
                  ].map(([label, value]) => (
                    <div key={label}>
                      <dt className="text-muted-foreground">{t(label)}</dt>
                      <dd className="mt-1 font-medium">{value}</dd>
                    </div>
                  ))}
                </dl>
              </>
            )}

            <Card>
              <CardHeader>
                <CardTitle>{t("Model cost breakdown")}</CardTitle>
                {!isSystemView && (
                  <CardAction>
                    <Select
                      value={modelSort}
                      onValueChange={(value) => {
                        if (
                          value === "cost_amount" ||
                          value === "request_count" ||
                          value === "total_tokens"
                        )
                          setModelSort(value);
                      }}
                      items={{
                        cost_amount: t("Total cost"),
                        request_count: t("Requests"),
                        total_tokens: t("Total tokens"),
                      }}
                    >
                      <SelectTrigger aria-label={t("Sort models by")}>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          <SelectItem value="cost_amount">{t("Total cost")}</SelectItem>
                          <SelectItem value="request_count">{t("Requests")}</SelectItem>
                          <SelectItem value="total_tokens">{t("Total tokens")}</SelectItem>
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  </CardAction>
                )}
              </CardHeader>
              <CardContent>
                {modelRows.length === 0 ? (
                  <EmptyState title={t("No requests match these filters")} className="py-12" />
                ) : (
                  <ResourceTable
                    columns={columns}
                    rows={modelRows}
                    rowKey={(model) => `${model.api_format}:${model.model}`}
                  />
                )}
              </CardContent>
            </Card>

            {isSystemView ? (
              <Card>
                <CardHeader>
                  <CardTitle>{t("Channel details")}</CardTitle>
                </CardHeader>
                <CardContent>
                  {channelRows.length === 0 ? (
                    <EmptyState
                      title={t("No routed requests match these filters")}
                      className="py-12"
                    />
                  ) : (
                    <ResourceTable
                      columns={channelColumns}
                      rows={channelRows}
                      rowKey={(channel) => channel.id}
                    />
                  )}
                </CardContent>
              </Card>
            ) : null}
          </>
        ) : null}
      </AsyncResource>
    </div>
  );
}
