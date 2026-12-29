import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiGet, apiPost } from "@/api/client";
import type { CredentialQuota, QuotaResetResponse, QuotaWindowHistory } from "@/api/types";
import { routingKeys, topologySummaryQueryOptions } from "@/entities/routing";

const quotaKey = (id: string) => [...routingKeys.credentialDetail(id), "quota"] as const;
const quotaPath = (id: string) => `/routing/upstream-credentials/${id}/quota`;

export function useCredentialQuota(id: string) {
  return useQuery({
    queryKey: quotaKey(id),
    queryFn: ({ signal }) => apiGet<CredentialQuota>(quotaPath(id), signal),
    refetchInterval: 30_000,
  });
}

export function useQuotaHistory(id: string, personal: boolean) {
  return useQuery({
    queryKey: personal ? ["console", "me", "quotas", id, "history"] : [...quotaKey(id), "history"],
    queryFn: ({ signal }) =>
      apiGet<QuotaWindowHistory>(
        `${personal ? `/me/quotas/${id}` : quotaPath(id)}/history?limit=100`,
        signal,
      ),
    staleTime: 0,
  });
}

function useInvalidateQuota() {
  const client = useQueryClient();
  return () =>
    Promise.all([
      client.invalidateQueries({ queryKey: routingKeys.credentials }),
      client.invalidateQueries({ queryKey: routingKeys.logicalChannels, exact: true }),
      client.invalidateQueries({ queryKey: topologySummaryQueryOptions().queryKey }),
      client.invalidateQueries({ queryKey: ["console", "me", "quotas"] }),
    ]);
}

export function useRefreshCredentialQuota(id: string) {
  const invalidateQuota = useInvalidateQuota();
  return useMutation({
    mutationFn: () => apiPost<void>(`${quotaPath(id)}/refresh`),
    onSettled: invalidateQuota,
  });
}

export function useResetCredentialQuota(id: string) {
  const invalidateQuota = useInvalidateQuota();
  return useMutation({
    mutationFn: (benefit_id: string) =>
      apiPost<QuotaResetResponse>(`${quotaPath(id)}/reset`, { confirm: true, benefit_id }),
    onSettled: invalidateQuota,
  });
}
