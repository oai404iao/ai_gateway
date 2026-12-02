import { queryOptions, useQuery } from "@tanstack/react-query";
import { apiGet, buildQuery } from "@/api/client";
import type { ConsoleSearchResponse } from "@/api/types";

export const searchKeys = {
  query: (q: string, limit = 12) => ["console", "search", q, limit] as const,
} as const;

export function consoleSearchQueryOptions(q: string, limit = 12) {
  const trimmed = q.trim();
  return queryOptions({
    queryKey: searchKeys.query(trimmed, limit),
    queryFn: ({ signal }) =>
      apiGet<ConsoleSearchResponse>(`/search${buildQuery({ q: trimmed, limit })}`, signal),
    enabled: trimmed.length > 0,
    staleTime: 15_000,
  });
}

export function useConsoleSearch(q: string, options?: { enabled?: boolean; limit?: number }) {
  const limit = options?.limit ?? 12;
  const trimmed = q.trim();
  return useQuery({
    ...consoleSearchQueryOptions(trimmed, limit),
    enabled: (options?.enabled ?? true) && trimmed.length > 0,
  });
}
