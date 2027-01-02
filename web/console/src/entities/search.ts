import { useQuery } from "@tanstack/react-query";
import { apiGet, buildQuery } from "@/api/client";
import type { ConsoleSearchResponse } from "@/api/types";

export function useConsoleSearch(query: string, enabled: boolean) {
  const q = query.trim();
  const limit = 12;
  return useQuery({
    queryKey: ["console", "search", q, limit],
    queryFn: ({ signal }) =>
      apiGet<ConsoleSearchResponse>(`/search${buildQuery({ q, limit })}`, signal),
    enabled: enabled && q.length > 0,
    staleTime: 15_000,
  });
}
