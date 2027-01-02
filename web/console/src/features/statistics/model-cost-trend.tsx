import { useMemo } from "react";
import type { CostStatisticsReport } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Card, CardHeader, CardTitle, CardDescription, CardContent } from "@/components/ui/card";
import {
  ChartContainer,
  ChartLegend,
  ChartLegendContent,
  ChartTooltip,
  ChartTooltipContent,
  type ChartConfig,
} from "@/components/ui/chart";
import { EmptyState } from "@/components/shared/empty-state";
import { apiFormatLabel } from "@/lib/permissions";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";
import { formatUsd } from "@/lib/formatters";
import { modelIdentity, usageTimeLabels } from "./usage-window";
import { numericAmount } from "./cost-statistics-helpers";

const CHART_COLORS = [1, 3, 4, 5].map((i) => `var(--chart-${i})`);

export function ModelCostTrend({ data }: { data: CostStatisticsReport }) {
  const { t, locale } = useI18n();
  const labels = useMemo(() => usageTimeLabels(data, locale), [data, locale]);
  const chart = useMemo(() => {
    const ranked = data.models
      .map((model) => ({ model, amount: numericAmount(model.cost_amount) }))
      .filter((item) => item.amount > 0)
      .sort((left, right) => right.amount - left.amount);
    const topModels = ranked.slice(0, 7);
    const modelKeys = new Map(
      topModels.map(({ model }, index) => [modelIdentity(model), `model_${index}`]),
    );
    const series = topModels.map(({ model }, index) => ({
      key: `model_${index}`,
      label: `${model.model} · ${apiFormatLabel(model.api_format)}`,
    }));
    if (ranked.length > topModels.length)
      series.push({ key: "other_models", label: t("Other models") });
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
      for (const item of series) point[item.key] = 0;
      for (const model of bucket.models) {
        const key = modelKeys.get(modelIdentity(model)) ?? "other_models";
        point[key] = Number(point[key] ?? 0) + numericAmount(model.cost_amount);
      }
      return point;
    });
    return { config, data: points, series };
  }, [data, t]);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("Cost trend by model")}</CardTitle>
        <CardDescription>
          {labels.daily
            ? t("UTC days · Times in {zone}", { zone: labels.zone })
            : t("Hourly · {zone}", { zone: labels.zone })}
        </CardDescription>
      </CardHeader>
      <CardContent>
        {chart.series.length === 0 ? (
          <EmptyState title={t("No priced requests")} className="py-12" />
        ) : (
          <ChartContainer config={chart.config} className="aspect-auto h-80 w-full">
            <BarChart accessibilityLayer data={chart.data} margin={{ right: labels.tickInset }}>
              <CartesianGrid vertical={false} />
              <XAxis
                dataKey="bucket"
                interval="preserveStartEnd"
                tickLine={false}
                axisLine={false}
                tickMargin={8}
                minTickGap={24}
                tickFormatter={labels.tick}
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
                    labelFormatter={(value) =>
                      typeof value === "string" ? labels.bucket(value) : value
                    }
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
  );
}
