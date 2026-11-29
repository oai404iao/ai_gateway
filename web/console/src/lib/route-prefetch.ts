import { useCallback, useContext, useEffect, useRef } from "react";
import { QueryClientContext, type QueryClient } from "@tanstack/react-query";
import { resolvePath, type To } from "react-router";
import type { ConsoleUser } from "@/api/types";
import { ROUTE_CHUNK_LOADERS } from "@/app/route-loaders";
import { API_KEY_PAGE_SIZES, apiHostsQueryOptions, ownApiKeysQueryOptions } from "@/features/api-keys/api";
import { ownRequestLogsQueryOptions } from "@/features/request-logs/api";
import { readFilters } from "@/features/request-logs/request-logs-filters";
import { costStatisticsQueryOptions, ownCostSummaryQueryOptions } from "@/features/statistics/api";
import { overviewEndTimestamp, overviewWindow } from "@/features/statistics/usage-window";
import { API_KEY_STATUSES } from "@/lib/permissions";
import { useSession } from "@/lib/use-session";

/** Short pointer dwell (ms) before triggering hover prefetch to ignore casual sweeps. */
export const HOVER_PREFETCH_DELAY_MS = 65;

export interface PrefetchContext {
  queryClient: QueryClient | undefined;
  user: ConsoleUser | null;
  isAuthenticated: boolean;
}

export function isSaveDataEnabled(): boolean {
  if (typeof navigator === "undefined") return false;
  const connection = (navigator as Navigator & { connection?: { saveData?: boolean } }).connection;
  return connection?.saveData === true;
}

export function canPrefetchPath(
  pathname: string,
  { user, isAuthenticated }: Pick<PrefetchContext, "user" | "isAuthenticated">,
): boolean {
  if (isSaveDataEnabled()) return false;
  if (!isAuthenticated || user?.password_change_required) return false;
  if (pathname.startsWith("/admin") && user?.role !== "admin") return false;
  return true;
}

function prefetchPilotQueries(
  pathname: string,
  search: string,
  queryClient: QueryClient,
): void {
  if (pathname === "/") {
    const end = overviewEndTimestamp();
    const bounds = overviewWindow(end, "7d");
    const priorBounds = overviewWindow(end, "7d", true);
    void queryClient
      .prefetchQuery(costStatisticsQueryOptions("own", { ...bounds, granularity: "hour" }))
      .catch(() => {});
    void queryClient.prefetchQuery(ownCostSummaryQueryOptions(priorBounds)).catch(() => {});
    return;
  }

  if (pathname === "/usage/request-logs") {
    const filterParams = new URLSearchParams(search);
    filterParams.delete("id");
    const filters = readFilters(filterParams.toString(), false);
    void queryClient
      .prefetchQuery(ownRequestLogsQueryOptions({ ...filters, cursor: undefined }))
      .catch(() => {});
    return;
  }

  if (pathname === "/api-keys") {
    const params = new URLSearchParams(search);
    const activeStatus = API_KEY_STATUSES.find((value) => value === params.get("status")) ?? "";
    const sizeParam = Number(params.get("pageSize") ?? 20);
    const pageSize = API_KEY_PAGE_SIZES.includes(sizeParam as (typeof API_KEY_PAGE_SIZES)[number])
      ? sizeParam
      : 20;
    void queryClient
      .prefetchQuery(
        ownApiKeysQueryOptions({
          limit: pageSize,
          cursor: undefined,
          q: undefined,
          status: activeStatus || undefined,
        }),
      )
      .catch(() => {});
    void queryClient.prefetchQuery(apiHostsQueryOptions()).catch(() => {});
  }
}

/**
 * Speculatively warms the route chunk and initial pilot query cache for `to`.
 * Enforces session, role, and `saveData` guards and swallows speculative errors.
 */
export function prefetchRoute(to: To, context: PrefetchContext): void {
  const { pathname, search } = resolvePath(to);
  if (!canPrefetchPath(pathname, context)) return;

  const loader = ROUTE_CHUNK_LOADERS[pathname];
  if (loader) {
    void loader().catch(() => {});
  }
  if (context.queryClient) {
    prefetchPilotQueries(pathname, search, context.queryClient);
  }
}

export function useIntentPrefetch(to: To, enabled = true) {
  const queryClient = useContext(QueryClientContext);
  const { user, isAuthenticated } = useSession();
  const hoverTimer = useRef<number | null>(null);

  const cancelHover = useCallback(() => {
    if (hoverTimer.current !== null) {
      window.clearTimeout(hoverTimer.current);
      hoverTimer.current = null;
    }
  }, []);

  useEffect(() => cancelHover, [cancelHover]);

  const trigger = useCallback(() => {
    if (!enabled) return;
    prefetchRoute(to, { queryClient, user, isAuthenticated });
  }, [enabled, isAuthenticated, queryClient, to, user]);

  const onMouseEnter = useCallback(() => {
    if (!enabled) return;
    cancelHover();
    hoverTimer.current = window.setTimeout(() => {
      hoverTimer.current = null;
      trigger();
    }, HOVER_PREFETCH_DELAY_MS);
  }, [cancelHover, enabled, trigger]);

  const onMouseLeave = useCallback(() => {
    cancelHover();
  }, [cancelHover]);

  const onFocus = useCallback(() => {
    trigger();
  }, [trigger]);

  return { onMouseEnter, onMouseLeave, onFocus };
}
