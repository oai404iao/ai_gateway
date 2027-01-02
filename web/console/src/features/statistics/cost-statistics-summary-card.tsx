import type { CostStatisticsSummary } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Coins, Gauge, Hash, Sparkles, Zap, type LucideIcon } from "lucide-react";
import {
  formatInteger,
  formatNumber,
  formatTokens,
  formatUsd,
  formatPercentRatio,
} from "@/lib/formatters";
import type { CostStatisticsScope } from "./api";
import { cacheRate } from "./cost-statistics-helpers";
import type { ReactNode } from "react";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";

export function SummaryCard({
  title,
  value,
  icon: Icon,
}: {
  title: string;
  value: ReactNode;
  icon?: LucideIcon;
}) {
  return (
    <Card size="sm" className="min-w-0">
      <CardHeader>
        <CardDescription>{title}</CardDescription>
        {Icon && (
          <CardAction>
            <Icon className="size-4 text-muted-foreground" />
          </CardAction>
        )}
      </CardHeader>
      <CardContent className="flex flex-col gap-1">
        <CardTitle className="wrap-anywhere tabular-nums">{value}</CardTitle>
      </CardContent>
    </Card>
  );
}

export function CostSummary({
  summary,
  scope,
}: {
  summary: CostStatisticsSummary;
  scope: CostStatisticsScope;
}) {
  const { t } = useI18n();
  const details = [
    ["Input tokens", formatTokens(summary.input_tokens)],
    ["Cache hit tokens", formatTokens(summary.cached_input_tokens)],
    ["Cache write tokens", formatTokens(summary.cache_write_tokens)],
    [
      "Cache rate",
      formatPercentRatio(cacheRate(summary.input_tokens, summary.cached_input_tokens)),
    ],
    ["Output tokens", formatTokens(summary.output_tokens)],
    ["Priced requests", formatInteger(summary.priced_request_count)],
  ];
  if (scope === "own")
    details.push(
      ["Average RPM", formatNumber(summary.average_rpm)],
      ["Average TPM", formatTokens(summary.average_tpm)],
    );
  return (
    <section className="@container flex min-w-0 flex-col gap-4">
      {scope === "system" && (
        <div className="grid gap-3 @xs:grid-cols-2 @4xl:grid-cols-5">
          <SummaryCard
            title={t("Requests")}
            value={formatInteger(summary.request_count)}
            icon={Hash}
          />
          <SummaryCard
            title={t("Total cost")}
            value={summary.priced_request_count > 0 ? formatUsd(summary.cost_amount) : "—"}
            icon={Coins}
          />
          <SummaryCard
            title={t("Total tokens")}
            value={formatTokens(summary.total_tokens)}
            icon={Sparkles}
          />
          <SummaryCard
            title={t("Average RPM")}
            value={formatNumber(summary.average_rpm)}
            icon={Gauge}
          />
          <SummaryCard
            title={t("Average TPM")}
            value={formatTokens(summary.average_tpm)}
            icon={Zap}
          />
        </div>
      )}
      <dl className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,7rem),1fr))] gap-3 rounded-xl bg-muted/40 p-3 text-xs tabular-nums">
        {details.map(([label, value]) => (
          <div key={label}>
            <dt className="text-muted-foreground">{t(label)}</dt>
            <dd className="mt-1 font-medium wrap-anywhere">{value}</dd>
          </div>
        ))}
      </dl>
    </section>
  );
}
