import {
  keepPreviousData,
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { apiGet, apiGetDetail, apiPost, apiPut, apiSend, buildQuery } from "@/api/client";
import type {
  AuditLogPage,
  AuditLogQuery,
  MutationResponse,
  ReloadResponse,
  SessionAffinityCacheClearResponse,
  SessionAffinityCacheReport,
  SystemDiagnosticsSettings,
  SystemSettings,
  SystemSettingsInput,
  SystemSettingsSectionPatch,
} from "@/api/types";

const SYSTEM_SETTINGS_KEY = ["console", "system-settings"] as const;
const SESSION_AFFINITY_CACHE_KEY = ["console", "system", "session-affinity-cache"] as const;

export const systemKeys = {
  auditLogs: (params: AuditLogQuery = {}) => ["console", "audit-logs", params] as const,
  settings: SYSTEM_SETTINGS_KEY,
  sessionAffinityCache: SESSION_AFFINITY_CACHE_KEY,
} as const;

export function auditLogsQueryOptions(params: AuditLogQuery = {}) {
  return queryOptions({
    queryKey: systemKeys.auditLogs(params),
    queryFn: ({ signal }) => apiGet<AuditLogPage>(`/audit-logs${buildQuery(params)}`, signal),
    placeholderData: keepPreviousData,
  });
}

export function useAuditLogs(params: AuditLogQuery = {}) {
  return useQuery(auditLogsQueryOptions(params));
}

export function useReload() {
  return useMutation({
    mutationFn: () => apiPost<ReloadResponse>("/system/reload"),
  });
}

export function systemSettingsQueryOptions() {
  return queryOptions({
    queryKey: systemKeys.settings,
    queryFn: () => apiGetDetail<SystemSettings>("/system/settings"),
    staleTime: 0,
    refetchOnWindowFocus: true,
  });
}

export function useSystemSettings() {
  return useQuery(systemSettingsQueryOptions());
}

export function useUpdateSystemSettings() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: SystemSettingsInput; ifMatch: string }) =>
      apiPut<MutationResponse>("/system/settings", input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: systemKeys.settings });
    },
  });
}

export function patchSystemSettingsDiagnostics(input: SystemDiagnosticsSettings, ifMatch: string) {
  return apiSend<MutationResponse>("/system/settings/diagnostics", "PATCH", input, { ifMatch });
}

export function usePatchSystemSettingsSection() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({
      section,
      input,
      ifMatch,
    }: {
      section: string;
      input: SystemSettingsSectionPatch;
      ifMatch: string;
    }) => apiSend<MutationResponse>(`/system/settings/${section}`, "PATCH", input, { ifMatch }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: systemKeys.settings });
    },
  });
}

export function sessionAffinityCacheQueryOptions() {
  return queryOptions({
    queryKey: systemKeys.sessionAffinityCache,
    queryFn: ({ signal }) =>
      apiGet<SessionAffinityCacheReport>("/system/session-affinity/cache", signal),
    refetchInterval: 5_000,
  });
}

export function useSessionAffinityCache() {
  return useQuery(sessionAffinityCacheQueryOptions());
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
