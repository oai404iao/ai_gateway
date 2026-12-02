import { useMutation, useQueryClient } from "@tanstack/react-query";
import { apiPost, apiPut, apiSend } from "@/api/client";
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
import {
  makeCreate,
  makeDetail,
  makeDetailQueryOptions,
  makeList,
  makeListQueryOptions,
  makeUpdate,
} from "./query-helpers";

const PROXIES_KEY = ["console", "proxies"] as const;
const TEMPLATES_KEY = ["console", "config-templates"] as const;

export const networkKeys = {
  proxies: PROXIES_KEY,
  proxyDetail: (id: string) => ["console", "proxies", id] as const,
  configTemplates: TEMPLATES_KEY,
  configTemplateDetail: (id: string) => ["console", "config-templates", id] as const,
} as const;

// ---- Proxies ----
export const proxiesQueryOptions = makeListQueryOptions<ProxyView, typeof networkKeys.proxies>(
  "/network/proxies",
  networkKeys.proxies,
);

export const proxyQueryOptions = makeDetailQueryOptions<
  ProxyView,
  ReturnType<typeof networkKeys.proxyDetail>
>("/network/proxies", networkKeys.proxyDetail);

export const useProxies = makeList(proxiesQueryOptions);
export const useProxy = makeDetail(proxyQueryOptions);

export function useCreateProxy() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: ProxyCreateInput) => apiPost<MutationResponse>("/network/proxies", input),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: networkKeys.proxies });
    },
  });
}

export function useUpdateProxy(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: ProxyInput; ifMatch: string }) =>
      apiPut<MutationResponse>(`/network/proxies/${id}`, input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: networkKeys.proxies });
      void queryClient.invalidateQueries({ queryKey: networkKeys.proxyDetail(id) });
    },
  });
}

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

// ---- Config Templates ----
export const configTemplatesQueryOptions = makeListQueryOptions<
  ConfigTemplateView,
  typeof networkKeys.configTemplates
>("/transforms/templates", networkKeys.configTemplates);

export const configTemplateQueryOptions = makeDetailQueryOptions<
  ConfigTemplateDetailView,
  ReturnType<typeof networkKeys.configTemplateDetail>
>("/transforms/templates", networkKeys.configTemplateDetail);

export const useConfigTemplates = makeList(configTemplatesQueryOptions);
export const useConfigTemplate = makeDetail(configTemplateQueryOptions);
export const useCreateConfigTemplate = makeCreate<ConfigTemplateCreateInput, MutationResponse>(
  "/transforms/templates",
  networkKeys.configTemplates,
);
export const useUpdateConfigTemplate = makeUpdate<ConfigTemplateInput>(
  "/transforms/templates",
  networkKeys.configTemplates,
  networkKeys.configTemplateDetail,
);
