import { useQuery } from "@tanstack/react-query";
import { apiGet } from "@/api/client";
import type { SelfQuotaCredentialView } from "@/api/types";

const QUOTAS_KEY = ["console", "me", "quotas"] as const;

export function useOwnQuotas() {
  return useQuery({
    queryKey: QUOTAS_KEY,
    refetchInterval: 30_000,
    queryFn: ({ signal }) => apiGet<SelfQuotaCredentialView[]>("/me/quotas", signal),
  });
}
