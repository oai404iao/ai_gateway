import { useQuery } from "@tanstack/react-query";
import { apiGet } from "@/api/client";
import type { ProviderView } from "@/api/types";

export const PROVIDERS_KEY = ["admin", "providers"] as const;

export function useProviders(enabled = true) {
  return useQuery({
    enabled,
    queryKey: PROVIDERS_KEY,
    queryFn: ({ signal }) => apiGet<ProviderView[]>("/system/providers", signal),
    staleTime: 60_000,
  });
}

export function supportsStaticCredential(provider: ProviderView) {
  return provider.credential_kinds.some((kind) => kind !== "oauth");
}

export function allowsCredential(
  provider: ProviderView | undefined,
  kind: ProviderView["credential_kinds"][number] | null | undefined,
  operation?: ProviderView["operations"][number],
) {
  if (!provider || kind === undefined) return false;
  const spec = operation ? provider.operation_specs[operation] : provider;
  return !!spec && (kind === null ? spec.allow_anonymous : spec.credential_kinds.includes(kind));
}
