import { useMemo, useState } from "react";
import { resourceLabels } from "@/lib/resource-labels";
import { Link } from "react-router";
import type { CostStatisticsChannel, CostStatisticsModel, CostStatisticsReport } from "@/api/types";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { EmptyState } from "@/components/shared/empty-state";
import { ResourceTable, type Column } from "@/components/shared/resource-table";
import { StatusBadge } from "@/components/shared/status-badge";
import { formatInteger, formatPercentRatio, formatTokens, formatUsd } from "@/lib/formatters";
import { apiFormatLabel } from "@/lib/permissions";
import { useI18n } from "@/app/i18n";
import { modelIdentity, ownLogsLink, type UsageMetric } from "./usage-window";
import type { CostStatisticsFilters, CostStatisticsScope } from "./api";
import { cacheRate, numericAmount } from "./cost-statistics-helpers";

export function CostBreakdown({
  data,
  filters,
  scope,
}: {
  data: CostStatisticsReport;
  filters: CostStatisticsFilters;
  scope: CostStatisticsScope;
}) {
  const { t } = useI18n();
  const isSystemView = scope === "system";
  const [modelSort, setModelSort] = useState<UsageMetric>("cost_amount");
  const modelRows = useMemo(() => {
    return [...data.models].sort((left, right) => {
      return (
        Number(right[modelSort]) - Number(left[modelSort]) ||
        right.request_count - left.request_count
      );
    });
  }, [data, modelSort]);
  const channelRows = useMemo(() => {
    return [...data.channels].sort((left, right) => {
      const costDelta = numericAmount(right.cost_amount) - numericAmount(left.cost_amount);
      return costDelta || right.request_count - left.request_count;
    });
  }, [data]);
  const channelRowLabels = resourceLabels(channelRows);

  const metricColumns: Column<CostStatisticsModel | CostStatisticsChannel>[] = [
    {
      key: "requests",
      header: t("Requests"),
      className: "text-right tabular-nums",
      render: (row) => formatInteger(row.request_count),
    },
    {
      key: "success",
      header: t("Success rate"),
      className: "text-right tabular-nums",
      render: (row) => formatPercentRatio(row.success_rate),
    },
    {
      key: "tokens",
      header: t("Total tokens"),
      className: "text-right tabular-nums",
      render: (row) => formatTokens(row.total_tokens),
    },
    {
      key: "input_tokens",
      header: t("Input tokens"),
      className: "text-right tabular-nums",
      render: (row) => formatTokens(row.input_tokens),
    },
    {
      key: "cached_input_tokens",
      header: t("Cache hit tokens"),
      className: "text-right tabular-nums",
      render: (row) => formatTokens(row.cached_input_tokens),
    },
    {
      key: "cache_rate",
      header: t("Cache rate"),
      className: "text-right tabular-nums",
      render: (row) => formatPercentRatio(cacheRate(row.input_tokens, row.cached_input_tokens)),
    },
    {
      key: "cache_write_tokens",
      header: t("Cache write tokens"),
      className: "text-right tabular-nums",
      render: (row) => formatTokens(row.cache_write_tokens),
    },
    {
      key: "output_tokens",
      header: t("Output tokens"),
      className: "text-right tabular-nums",
      render: (row) => formatTokens(row.output_tokens),
    },
    {
      key: "cost",
      header: t("Cost"),
      className: "text-right tabular-nums",
      render: (row) => formatUsd(row.cost_amount),
    },
  ];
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
    ...metricColumns,
  ];
  const channelColumns: Column<CostStatisticsChannel>[] = [
    {
      key: "channel",
      header: t("Channel"),
      render: (channel) => <span className="font-medium">{channelRowLabels.get(channel.id)}</span>,
    },
    ...metricColumns,
  ];
  return (
    <>
      <Card>
        <CardHeader className="flex flex-wrap items-center justify-between gap-2">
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
            <ResourceTable columns={columns} rows={modelRows} rowKey={modelIdentity} />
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
              <EmptyState title={t("No routed requests match these filters")} className="py-12" />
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
  );
}
