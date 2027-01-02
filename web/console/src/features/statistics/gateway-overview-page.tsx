import { useMemo, useState } from "react";
import { ArrowUpRight } from "lucide-react";
import { Link } from "react-router";
import type { CostStatisticsReport } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { EmptyState } from "@/components/shared/empty-state";
import { NavigationLink } from "@/components/shared/navigation-link";
import { PageHeader } from "@/components/shared/page-header";
import { StatusBadge } from "@/components/shared/status-badge";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { useOwnRequestLogs } from "@/features/request-logs/api";
import {
  formatDurationMs,
  formatInteger,
  formatPercentRatio,
  formatTokens,
  formatUsd,
} from "@/lib/formatters";
import { formatDateTime } from "@/lib/dates";
import { apiFormatLabel } from "@/lib/permissions";
import { useCostStatistics, useOwnCostSummary } from "./api";
import { UsageTrend } from "./usage-trend";
import {
  byRequestVolume,
  modelIdentity,
  overviewEndTimestamp,
  overviewWindow,
  ownLogsLink,
  requestLogBounds,
  type UsageBounds,
  type UsagePeriod,
} from "./usage-window";

function ModelLedger({ report, bounds }: { report: CostStatisticsReport; bounds: UsageBounds }) {
  const { t, locale } = useI18n();
  const rows = useMemo(() => [...report.models].sort(byRequestVolume), [report.models]);
  if (!rows.length)
    return <EmptyState title={t("No requests matched the selected filter.")} className="py-6" />;
  return (
    <Table className="tabular-nums @max-2xl:block">
      <TableHeader className="@max-2xl:hidden">
        <TableRow>
          {[
            "Requested model",
            "Request share",
            "Requests",
            "Success rate",
            "Total tokens",
            "Total cost",
          ].map((h) => (
            <TableHead key={h} className={h === "Requested model" ? undefined : "text-right"}>
              {t(h)}
            </TableHead>
          ))}
        </TableRow>
      </TableHeader>
      <TableBody className="@max-2xl:block">
        {rows.slice(0, 10).map((row, i) => {
          const share = report.summary.request_count
            ? row.request_count / report.summary.request_count
            : 0;
          const color = `var(--chart-${Math.min(i + 1, 4)})`;
          return (
            <TableRow
              key={modelIdentity(row)}
              className="@max-2xl:grid @max-2xl:grid-cols-[minmax(0,1fr)_auto] @max-2xl:px-1 @max-2xl:py-2"
            >
              <TableCell className="min-w-0 @max-2xl:whitespace-normal">
                <Link
                  className="inline-flex max-w-full items-center @2xl:max-w-64 gap-2 font-medium underline-offset-4 hover:underline"
                  title={t("Related requests for {model}", { model: row.model })}
                  aria-label={t("Related requests for {model}", {
                    model: `${row.model} · ${apiFormatLabel(row.api_format)}`,
                  })}
                  to={ownLogsLink(bounds, { model: row.model, api_format: row.api_format })}
                >
                  <i className="size-2 shrink-0 rounded-full" style={{ background: color }} />
                  <span className="@2xl:truncate @max-2xl:wrap-anywhere">{row.model}</span>
                  <ArrowUpRight aria-hidden className="size-3 shrink-0 text-muted-foreground" />
                </Link>
                <span className="block pl-4 text-xs text-muted-foreground">
                  {apiFormatLabel(row.api_format)}
                </span>
              </TableCell>
              <TableCell className="text-right">
                <span className="block text-xs text-muted-foreground @2xl:hidden">
                  {t("Request share")}
                </span>
                <span className="inline-flex items-center gap-2">
                  <i
                    aria-hidden
                    className="hidden h-1 w-16 overflow-hidden rounded-full bg-muted @2xl:block"
                  >
                    <span
                      className="block h-full"
                      style={{ width: `${share * 100}%`, background: color }}
                    />
                  </i>
                  {formatPercentRatio(share, { locale })}
                </span>
              </TableCell>
              {[
                ["Requests", formatInteger(row.request_count, locale)],
                ["Success rate", formatPercentRatio(row.success_rate, { locale })],
                ["Total tokens", formatTokens(row.total_tokens)],
                ["Total cost", formatUsd(row.cost_amount)],
              ].map(([label, value]) => (
                <TableCell
                  key={label}
                  className="text-right @max-2xl:col-span-2 @max-2xl:flex @max-2xl:flex-wrap @max-2xl:justify-between @max-2xl:gap-x-2 @max-2xl:py-1 @max-2xl:whitespace-normal @max-2xl:wrap-anywhere"
                >
                  <span className="text-muted-foreground @2xl:hidden">{t(label)}</span>
                  {value}
                </TableCell>
              ))}
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

function RequestLedger({ bounds, failed }: { bounds: UsageBounds; failed: boolean }) {
  const { t } = useI18n();
  const query = useOwnRequestLogs({
    ...requestLogBounds(bounds),
    limit: 6,
    ...(failed ? { outcome: "failed" } : {}),
  });
  const rows = query.data?.items ?? [];
  return (
    <AsyncResource
      isLoading={query.isLoading}
      isPlaceholderData={query.isPlaceholderData}
      error={query.error}
      isEmpty={rows.length === 0}
      emptyTitle="No requests in this period"
      fallback={
        <div className="flex flex-col gap-2 p-4">
          {[0, 1, 2, 3].map((row) => (
            <Skeleton key={row} className="h-9 w-full" />
          ))}
        </div>
      }
    >
      <Table className="tabular-nums">
        <TableHeader>
          <TableRow>
            {["Time", "Requested model", "Outcome", "Duration", "Total tokens", "Total cost"].map(
              (h) => (
                <TableHead
                  key={h}
                  className={
                    ["Duration", "Total tokens", "Total cost"].includes(h)
                      ? "text-right"
                      : undefined
                  }
                >
                  {t(h)}
                </TableHead>
              ),
            )}
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row) => (
            <TableRow key={row.id}>
              <TableCell>
                <Link
                  className="inline-flex items-center gap-1 font-medium underline-offset-4 hover:underline"
                  to={ownLogsLink(bounds, { id: row.id, ...(failed ? { outcome: "failed" } : {}) })}
                >
                  {formatDateTime(row.started_at, true)}
                  <ArrowUpRight className="size-3" aria-hidden />
                </Link>
              </TableCell>
              <TableCell>{row.client_model}</TableCell>
              <TableCell>
                <StatusBadge value={row.outcome} />
              </TableCell>
              <TableCell className="text-right">
                {formatDurationMs(row.total_duration_ms)}
              </TableCell>
              <TableCell className="text-right">
                {row.input_tokens === null || row.output_tokens === null
                  ? "—"
                  : formatTokens(row.input_tokens + row.output_tokens)}
              </TableCell>
              <TableCell className="text-right">{formatUsd(row.cost_amount)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </AsyncResource>
  );
}

export function GatewayOverviewPage() {
  const { t, locale } = useI18n();
  const [period, setPeriod] = useState<UsagePeriod>("7d");
  const [tab, setTab] = useState("models");
  const [visitedTabs, setVisitedTabs] = useState<Set<string>>(() => new Set(["models"]));
  const [end] = useState(() => overviewEndTimestamp());
  const bounds = overviewWindow(end, period);
  const report = useCostStatistics("own", { ...bounds, granularity: "hour" });
  const prior = useOwnCostSummary(overviewWindow(end, period, true));
  const rangeFormatter = useMemo(
    () =>
      new Intl.DateTimeFormat(locale, {
        month: "short",
        day: "numeric",
        hour: "2-digit",
        minute: "2-digit",
        hourCycle: "h23",
      }),
    [locale],
  );
  const range = rangeFormatter.formatRange(new Date(bounds.started_after), new Date(end));
  const reportUrl = `/statistics?${new URLSearchParams({ ...bounds, granularity: "hour" })}`;
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        title="Gateway overview"
        actions={
          <>
            <span className="self-center text-xs text-muted-foreground">
              {t("Personal usage")} · {range} · {rangeFormatter.resolvedOptions().timeZone}
            </span>
            <ToggleGroup
              variant="outline"
              size="sm"
              spacing={0}
              value={[period]}
              onValueChange={(v) => {
                if (v[0] === "7d" || v[0] === "24h") setPeriod(v[0]);
              }}
              aria-label={t("Quick range")}
            >
              <ToggleGroupItem value="24h">{t("Last 24 hours")}</ToggleGroupItem>
              <ToggleGroupItem value="7d">{t("Last 7 days")}</ToggleGroupItem>
            </ToggleGroup>
            <NavigationLink to={reportUrl}>
              {t("Usage report")}
              <ArrowUpRight data-icon="inline-end" />
            </NavigationLink>
          </>
        }
      />
      <AsyncResource
        isLoading={report.isLoading}
        isPlaceholderData={report.isPlaceholderData}
        error={report.error}
        fallback={<Skeleton className="h-85 w-full rounded-xl" />}
      >
        {report.data && (
          <UsageTrend
            report={report.data}
            comparison={prior.data}
            comparisonLabel={t(period === "7d" ? "vs. last week" : "vs. previous day")}
            groupByDay={period === "7d"}
          />
        )}
      </AsyncResource>
      <Tabs
        render={<Card size="sm" />}
        className="min-w-0 gap-0 py-0"
        value={tab}
        onValueChange={(v) => {
          const next = String(v);
          setTab(next);
          setVisitedTabs((prev) => {
            if (prev.has(next)) return prev;
            const copy = new Set(prev);
            copy.add(next);
            return copy;
          });
        }}
      >
        <CardHeader className="flex min-w-0 flex-row flex-wrap items-center justify-between gap-2 border-b py-2.5">
          <TabsList
            className="max-w-full flex-wrap justify-start group-data-horizontal/tabs:h-auto"
            aria-label={t("Usage details")}
          >
            <TabsTrigger value="models">{t("Model distribution")}</TabsTrigger>
            <TabsTrigger value="recent">{t("Recent requests")}</TabsTrigger>
            <TabsTrigger value="failed">{t("Failed requests")}</TabsTrigger>
          </TabsList>
          <NavigationLink
            variant="ghost"
            size="xs"
            to={ownLogsLink(bounds, tab === "failed" ? { outcome: "failed" } : {})}
          >
            {t("Request Logs")}
            <ArrowUpRight data-icon="inline-end" />
          </NavigationLink>
        </CardHeader>
        <CardContent className="@container min-w-0 px-0">
          <TabsContent className="min-w-0" value="models">
            <AsyncResource
              isLoading={report.isLoading && !report.data}
              error={report.error}
              fallback={
                <div className="flex flex-col gap-2 p-4">
                  {[0, 1, 2, 3].map((row) => (
                    <Skeleton key={row} className="h-9 w-full" />
                  ))}
                </div>
              }
            >
              {report.data && (
                <>
                  <ModelLedger report={report.data} bounds={bounds} />
                  {report.data.models.length > 10 && (
                    <NavigationLink variant="link" to={reportUrl}>
                      {t("View all models")}
                      <ArrowUpRight data-icon="inline-end" />
                    </NavigationLink>
                  )}
                </>
              )}
            </AsyncResource>
          </TabsContent>
          <TabsContent className="min-w-0" value="recent" keepMounted={visitedTabs.has("recent")}>
            {visitedTabs.has("recent") && <RequestLedger bounds={bounds} failed={false} />}
          </TabsContent>
          <TabsContent className="min-w-0" value="failed" keepMounted={visitedTabs.has("failed")}>
            {visitedTabs.has("failed") && <RequestLedger bounds={bounds} failed />}
          </TabsContent>
        </CardContent>
      </Tabs>
    </div>
  );
}
