import { useMutation, useQueryClient } from "@tanstack/react-query";
import { apiPost, apiSend } from "@/api/client";
import type {
  ConfigTemplateCreateInput,
  ConfigTemplateDetailView,
  ConfigTemplateInput,
  ConfigTemplateView,
  MutationResponse,
  ProxyCreateInput,
  ProxyInput,
  ProxyTestInput,
  ProxyTestResponse,
  ProxyView,
} from "@/api/types";
import { makeCreate, makeDetail, makeList, makeUpdate } from "./query-helpers";

const PROXIES_KEY = ["console", "proxies"] as const;
const TEMPLATES_KEY = ["console", "config-templates"] as const;

const networkKeys = {
  proxies: PROXIES_KEY,
  proxyDetail: (id: string) => [...PROXIES_KEY, id] as const,
  configTemplates: TEMPLATES_KEY,
  configTemplateDetail: (id: string) => [...TEMPLATES_KEY, id] as const,
} as const;

export const useProxies = makeList<ProxyView>("/network/proxies", networkKeys.proxies);
export const useProxy = makeDetail<ProxyView>("/network/proxies", networkKeys.proxyDetail);

export const useCreateProxy = makeCreate<ProxyCreateInput, MutationResponse>(
  "/network/proxies",
  networkKeys.proxies,
);
export const useUpdateProxy = makeUpdate<ProxyInput>(
  "/network/proxies",
  networkKeys.proxies,
  networkKeys.proxyDetail,
);

export function useDeleteProxy(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`/network/proxies/${id}`, "DELETE", undefined, {
        ifMatch,
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: networkKeys.proxies });
      void queryClient.removeQueries({ queryKey: networkKeys.proxyDetail(id) });
    },
  });
}

export function useTestProxy() {
  return useMutation({
    mutationFn: (input: ProxyTestInput) =>
      apiPost<ProxyTestResponse>("/network/proxies/test", input),
  });
}

export const useConfigTemplates = makeList<ConfigTemplateView>(
  "/transforms/templates",
  networkKeys.configTemplates,
);
export const useConfigTemplate = makeDetail<ConfigTemplateDetailView>(
  "/transforms/templates",
  networkKeys.configTemplateDetail,
);
export const useCreateConfigTemplate = makeCreate<ConfigTemplateCreateInput, MutationResponse>(
  "/transforms/templates",
  networkKeys.configTemplates,
);
export const useUpdateConfigTemplate = makeUpdate<ConfigTemplateInput>(
  "/transforms/templates",
  networkKeys.configTemplates,
  networkKeys.configTemplateDetail,
);
