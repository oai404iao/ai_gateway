import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiGet, apiGetDetail, apiPost, apiSend, buildQuery } from "@/api/client";
import type {
  AuditLogPage,
  AuditLogQuery,
  MutationResponse,
  ReloadResponse,
  SessionAffinityCacheClearResponse,
  SessionAffinityCacheReport,
  SystemModelsSyncSettings,
  SystemSettings,
} from "@/api/types";

const systemKeys = {
  settings: ["console", "system-settings"],
  sessionAffinityCache: ["console", "system", "session-affinity-cache"],
} as const;

export function useAuditLogs(params: AuditLogQuery = {}) {
  return useQuery({
    queryKey: ["console", "audit-logs", params],
    queryFn: ({ signal }) => apiGet<AuditLogPage>(`/audit-logs${buildQuery(params)}`, signal),
    placeholderData: keepPreviousData,
  });
}

export function useReload() {
  return useMutation({
    mutationFn: () => apiPost<ReloadResponse>("/system/reload"),
  });
}

export function useSystemSettings() {
  return useQuery({
    queryKey: systemKeys.settings,
    queryFn: () => apiGetDetail<SystemSettings>("/system/settings"),
    staleTime: 0,
    refetchOnWindowFocus: true,
  });
}

export type SystemSettingsPatch =
  | { section: "general"; input: Pick<SystemSettings, "api_hosts"> }
  | { section: "upstream"; input: SystemSettings["upstream"] }
  | { section: "websocket"; input: SystemSettings["websocket"] }
  | { section: "request-limits"; input: SystemSettings["request_limits"] }
  | {
      section: "reliability";
      input: Pick<SystemSettings, "request_retry" | "passive_health" | "automatic_disable">;
    }
  | { section: "testing"; input: SystemSettings["scheduled_testing"] }
  | { section: "affinity"; input: SystemSettings["session_affinity"] }
  | { section: "diagnostics"; input: SystemSettings["diagnostics"] }
  | { section: "models-sync"; input: SystemModelsSyncSettings };

export function usePatchSystemSettingsSection() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ section, input, ifMatch }: SystemSettingsPatch & { ifMatch: string }) =>
      apiSend<MutationResponse>(`/system/settings/${section}`, "PATCH", input, { ifMatch }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: systemKeys.settings });
    },
  });
}

export function useResetSystemSettingsSection() {
  return useMutation({
    mutationFn: ({
      section,
      ifMatch,
    }: {
      section: SystemSettingsPatch["section"];
      ifMatch: string;
    }) =>
      apiSend<MutationResponse>(`/system/settings/${section}/reset`, "POST", undefined, {
        ifMatch,
      }),
  });
}

export function useSessionAffinityCache() {
  return useQuery({
    queryKey: systemKeys.sessionAffinityCache,
    queryFn: ({ signal }) =>
      apiGet<SessionAffinityCacheReport>("/system/session-affinity/cache", signal),
    refetchInterval: 5_000,
  });
}

export function useClearSessionAffinityCache() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (ruleName?: string) => {
      const query = ruleName ? `?${new URLSearchParams({ rule_name: ruleName }).toString()}` : "";
      return apiSend<SessionAffinityCacheClearResponse>(
        `/system/session-affinity/cache${query}`,
        "DELETE",
      );
    },
    onSuccess: (response) => {
      queryClient.setQueryData(systemKeys.sessionAffinityCache, response.cache);
    },
  });
}
