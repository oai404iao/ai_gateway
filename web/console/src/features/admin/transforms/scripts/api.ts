import { useQuery, useQueryClient } from "@tanstack/react-query";
import { apiGet, apiGetDetail, buildQuery } from "@/api/client";
import { ApiError } from "@/api/errors";
import type { components } from "@/api/generated/console-v1";
import { routingKeys } from "@/entities/routing";
import { useChannelCapabilities, useLogicalChannels } from "@/features/admin/api";
import { apiOperationLabel, GENERATION_OPERATIONS } from "@/lib/permissions";
import { resourceLabels } from "@/lib/resource-labels";

export type Schema = components["schemas"];
export const scripts = "/transforms/scripts";
export const library = `/admin${scripts}`;
export const bindingPath = (id: string) => `/routing/capabilities/${id}/scripts`;
const key = ["console", "scripts"] as const;

export function requiresPublicationCheck(error: unknown) {
  return error instanceof ApiError && error.status === 503 && error.code !== "script_busy";
}

export function useScripts() {
  return useQuery({
    queryKey: [...key, "list"],
    queryFn: async ({ signal }) => {
      const rows: Schema["ScriptSummary"][] = [];
      let cursor: string | null = null;
      do {
        const page: Schema["ScriptPage"] = await apiGet(
          `${scripts}${buildQuery({ cursor, limit: 100 })}`,
          signal,
        );
        rows.push(...page.items);
        cursor = page.next_cursor;
      } while (cursor);
      return rows;
    },
  });
}

export function useVersion(id: string, version?: number | null) {
  return useQuery({
    queryKey: [...key, id, version],
    enabled: !!version,
    staleTime: Infinity,
    queryFn: ({ signal }) =>
      apiGet<Schema["ScriptVersion"]>(`${scripts}/${id}/versions/${version}`, signal),
  });
}

export function useBindings(id: string) {
  return useQuery({
    queryKey: [...key, "bindings", id],
    enabled: !!id,
    staleTime: 0,
    queryFn: ({ signal }) => apiGetDetail<Schema["CapabilityScripts"]>(bindingPath(id), signal),
  });
}

export function useRefreshScripts() {
  const cache = useQueryClient();
  return (draftOnly = false) => {
    if (draftOnly) return cache.invalidateQueries({ queryKey: [...key, "list"] });
    return Promise.all(
      [
        key,
        routingKeys.capabilities,
        routingKeys.logicalChannels,
        ["console", "system", "load"],
      ].map((queryKey) => cache.invalidateQueries({ queryKey })),
    );
  };
}

export function useTargets() {
  const capabilities = useChannelCapabilities();
  const channels = useLogicalChannels();
  const names = resourceLabels(channels.data ?? []);
  const targets = (capabilities.data ?? []).filter(
    (c) => !c.deleted_at && GENERATION_OPERATIONS.includes(c.settings.operation),
  );
  const labels = new Map(
    targets.map((c) => [
      c.id,
      `${names.get(c.channel_id) ?? c.channel_id} / ${apiOperationLabel(c.settings.operation)}`,
    ]),
  );
  return { targets, labels, error: capabilities.error ?? channels.error };
}
