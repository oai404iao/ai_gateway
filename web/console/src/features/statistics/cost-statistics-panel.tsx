import { useState } from "react";
import { useSearchParams } from "react-router";
import { AsyncResource } from "@/components/shared/async-resource";
import { Skeleton } from "@/components/ui/skeleton";
import { useCostStatistics, type CostStatisticsFilters, type CostStatisticsScope } from "./api";
import { CostBreakdown } from "./cost-breakdown";
import { CostFilters } from "./cost-filters";
import { CostSummary } from "./cost-statistics-summary-card";
import {
  filtersFromSearchParams,
  sameCostStatisticsFilters,
  searchParamsForFilters,
} from "./cost-statistics-helpers";
import { ModelCostTrend } from "./model-cost-trend";
import { UsageTrend } from "./usage-trend";

export function CostStatisticsPanel({ scope }: { scope: CostStatisticsScope }) {
  const [searchParams, setSearchParams] = useSearchParams();
  const [filters, setFilters] = useState(() => filtersFromSearchParams(searchParams, scope));
  const { data, isLoading, isFetching, isPlaceholderData, error, refetch } = useCostStatistics(
    scope,
    filters,
  );
  const isSystemView = scope === "system";

  const runQuery = (next: CostStatisticsFilters) => {
    setSearchParams(searchParamsForFilters(next, scope), { replace: true });
    if (sameCostStatisticsFilters(filters, next)) {
      void refetch();
      return;
    }
    setFilters(next);
  };

  return (
    <div className="flex min-w-0 flex-col gap-5">
      <CostFilters
        scope={scope}
        filters={filters}
        initialRange={
          isSystemView && !searchParams.has("started_after") && !searchParams.has("started_before")
            ? "today"
            : null
        }
        isFetching={isFetching}
        onApply={runQuery}
      />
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
        {data && (
          <div className="flex min-w-0 flex-col gap-5">
            <CostSummary summary={data.summary} scope={scope} />
            {!isSystemView && (
              <UsageTrend
                key={`${data.started_at}/${data.ended_at}/${data.granularity}/${filters.api_key_id ?? ""}`}
                report={data}
                initialMetric="cost_amount"
                groupByDay={data.granularity === "hour" && data.buckets.length > 48}
                apiKeyId={filters.api_key_id}
              />
            )}
            {isSystemView && <ModelCostTrend data={data} />}
            <CostBreakdown data={data} scope={scope} filters={filters} />
          </div>
        )}
      </AsyncResource>
    </div>
  );
}
