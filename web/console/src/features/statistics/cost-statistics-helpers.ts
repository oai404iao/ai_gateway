import type { StatisticsGranularity } from "@/api/types";
import type { CostStatisticsFilters, CostStatisticsScope } from "@/features/statistics/api";
import { dateTimeLocalToIso, formatDateTimeLocalInput } from "@/lib/dates";
import { overviewEndTimestamp, overviewWindow } from "./usage-window";

export interface CostFilterDraft {
  started_after: string;
  started_before: string;
  granularity: StatisticsGranularity;
  user_id: string;
  api_key_id: string;
  channel_id: string;
}

export type QuickRange = "today" | "this_week" | "this_month";

export function filtersFromSearchParams(
  search: URLSearchParams,
  scope: CostStatisticsScope,
): CostStatisticsFilters {
  const defaults =
    scope === "own" && !search.has("started_after") && !search.has("started_before")
      ? overviewWindow(Math.floor(Date.now() / 1000) * 1000, "7d")
      : quickRangeFilters("today");
  return {
    started_after: dateTimeLocalToIso(search.get("started_after")) ?? defaults.started_after,
    started_before: dateTimeLocalToIso(search.get("started_before")) ?? defaults.started_before,
    granularity: search.get("granularity") === "day" ? "day" : "hour",
    api_key_id: search.get("api_key_id") || undefined,
    user_id: scope === "system" ? search.get("user_id") || undefined : undefined,
    channel_id: scope === "system" ? search.get("channel_id") || undefined : undefined,
  };
}

export function filterDraft(filters: CostStatisticsFilters): CostFilterDraft {
  return {
    started_after: formatDateTimeLocalInput(filters.started_after, true),
    started_before: formatDateTimeLocalInput(filters.started_before, true),
    granularity: filters.granularity,
    api_key_id: filters.api_key_id ?? "",
    user_id: filters.user_id ?? "",
    channel_id: filters.channel_id ?? "",
  };
}

export function quickRangeFilters(range: QuickRange, now = new Date()): CostStatisticsFilters {
  const endedAt = new Date(overviewEndTimestamp(now.getTime()));
  const startedAt = new Date(endedAt);
  if (range === "this_week") {
    const daysSinceMonday = (startedAt.getDay() + 6) % 7;
    startedAt.setDate(startedAt.getDate() - daysSinceMonday);
  } else if (range === "this_month") {
    startedAt.setDate(1);
  }
  startedAt.setHours(0, 0, 0, 0);
  return {
    started_after: startedAt.toISOString(),
    started_before: endedAt.toISOString(),
    granularity: range === "today" ? "hour" : "day",
  };
}

export function entityFilters(draft: CostFilterDraft) {
  return {
    user_id: draft.user_id || undefined,
    api_key_id: draft.api_key_id || undefined,
    channel_id: draft.channel_id || undefined,
  };
}

export function toFilters(
  draft: CostFilterDraft,
  applied: CostStatisticsFilters,
): CostStatisticsFilters | null {
  // A repeated local hour cannot identify the original instant on its own.
  const instant = (key: "started_after" | "started_before") =>
    draft[key] === formatDateTimeLocalInput(applied[key], true)
      ? applied[key]
      : dateTimeLocalToIso(draft[key]);
  const startedAfter = instant("started_after");
  const startedBefore = instant("started_before");
  if (!startedAfter || !startedBefore) return null;
  return {
    started_after: startedAfter,
    started_before: startedBefore,
    granularity: draft.granularity,
    ...entityFilters(draft),
  };
}

export function sameCostStatisticsFilters(
  left: CostStatisticsFilters,
  right: CostStatisticsFilters,
): boolean {
  return (
    left.started_after === right.started_after &&
    left.started_before === right.started_before &&
    left.granularity === right.granularity &&
    left.user_id === right.user_id &&
    left.api_key_id === right.api_key_id &&
    left.channel_id === right.channel_id
  );
}

export function searchParamsForFilters(
  filters: CostStatisticsFilters,
  scope: CostStatisticsScope,
): URLSearchParams {
  const search = new URLSearchParams({
    started_after: filters.started_after,
    started_before: filters.started_before,
    granularity: filters.granularity,
  });
  if (filters.api_key_id) search.set("api_key_id", filters.api_key_id);
  if (scope === "system") {
    if (filters.user_id) search.set("user_id", filters.user_id);
    if (filters.channel_id) search.set("channel_id", filters.channel_id);
  }
  return search;
}

export function numericAmount(value: string): number {
  const amount = Number(value);
  return Number.isFinite(amount) ? amount : 0;
}

export function cacheRate(inputTokens: number, cachedInputTokens: number): number | null {
  return inputTokens > 0 ? cachedInputTokens / inputTokens : null;
}
