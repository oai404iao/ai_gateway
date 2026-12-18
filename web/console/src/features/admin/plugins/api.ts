import { apiGet, consoleFetch } from "@/api/client";
import { readApiError } from "@/api/errors";
import type {
  MutationResponse,
  PluginAuthorization,
  PluginSettingsInput,
  PluginView,
  PluginWorkspaceView,
} from "@/api/types";

const pluginPath = (id: string) => `/plugins/${encodeURIComponent(id)}`;
export const pluginKeys = {
  all: ["plugins"] as const,
  workspace: (id: string) => ["plugins", id, "workspace"] as const,
};

export const listPlugins = (signal?: AbortSignal) => apiGet<PluginView[]>("/plugins", signal);
export const getPluginWorkspace = (id: string, signal?: AbortSignal) =>
  apiGet<PluginWorkspaceView>(`${pluginPath(id)}/workspace`, signal);

export async function authorizePluginManagement(password: string): Promise<PluginAuthorization> {
  const response = await consoleFetch("/plugins/reauth", {
    method: "POST",
    body: { password },
    skipAuthRetry: true,
  });
  if (!response.ok) throw await readApiError(response);
  return response.json();
}

export async function updatePluginSettings(
  id: string,
  input: PluginSettingsInput,
  etag: string,
  token: string,
): Promise<MutationResponse> {
  const response = await consoleFetch(`${pluginPath(id)}/settings`, {
    method: "PUT",
    body: input,
    ifMatch: etag,
    pluginAuthorization: token,
    skipAuthRetry: true,
  });
  if (!response.ok) throw await readApiError(response);
  return response.json();
}
