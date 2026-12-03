import { keepPreviousData, queryOptions, useQuery } from "@tanstack/react-query";
import { apiGet, buildQuery } from "@/api/client";
import { ApiError } from "@/api/errors";
import type { paths } from "@/api/generated/console-v1";
import type {
  AdminRequestLogQuery,
  OwnRequestLogQuery,
  RequestLogDiagnostics,
  RequestLogPage,
  RequestLogView,
} from "@/api/types";

function ownListKey(filters: OwnRequestLogQuery) {
  return ["console", "me", "request-logs", filters] as const;
}

function allListKey(filters: AdminRequestLogQuery) {
  return ["console", "request-logs", filters] as const;
}

export function ownRequestLogsQueryOptions(filters: OwnRequestLogQuery) {
  return queryOptions({
    queryKey: ownListKey(filters),
    queryFn: ({ signal }) =>
      apiGet<RequestLogPage>(`/me/request-logs${buildQuery(filters)}`, signal),
    placeholderData: keepPreviousData,
  });
}

export function useOwnRequestLogs(filters: OwnRequestLogQuery) {
  return useQuery(ownRequestLogsQueryOptions(filters));
}

export function useAllRequestLogs(filters: AdminRequestLogQuery) {
  return useQuery({
    queryKey: allListKey(filters),
    queryFn: ({ signal }) => apiGet<RequestLogPage>(`/request-logs${buildQuery(filters)}`, signal),
    placeholderData: keepPreviousData,
  });
}

type ModelOptions = paths["/model-options"]["get"]["responses"][200]["content"]["application/json"];

export function useModelOptions(enabled: boolean) {
  return useQuery({
    queryKey: ["console", "model-options"],
    queryFn: ({ signal }) => apiGet<ModelOptions>("/model-options", signal),
    enabled,
  });
}

export function useRequestLog(basePath: string, id: string | null) {
  return useQuery({
    queryKey: ["console", basePath, id] as const,
    queryFn: ({ signal }) => apiGet<RequestLogView>(`${basePath}/${id}`, signal),
    enabled: Boolean(id),
  });
}

export async function getRequestLogDiagnostics(
  id: string,
  signal?: AbortSignal,
): Promise<RequestLogDiagnostics | null> {
  try {
    return await apiGet<RequestLogDiagnostics>(`/request-logs/${id}/diagnostics`, signal);
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) {
      return null;
    }
    throw error;
  }
}

export function useRequestLogDiagnostics(id: string | null, enabled: boolean) {
  return useQuery({
    queryKey: ["console", "request-logs", id, "diagnostics"] as const,
    queryFn: ({ signal }) => getRequestLogDiagnostics(id!, signal),
    enabled: Boolean(id) && enabled,
    retry: false,
  });
}
