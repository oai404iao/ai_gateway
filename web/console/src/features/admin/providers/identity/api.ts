import { apiGetDetail, consoleFetch } from "@/api/client";
import { readApiError } from "@/api/errors";
import type {
  MutationResponse,
  ProviderAuthorization,
  ProviderSettingsInput,
  ProviderSettingsView,
} from "@/api/types";

const settingsPath = (provider: string) => `/providers/${provider}/settings`;
export const getProviderSettings = (provider: string, signal?: AbortSignal) =>
  apiGetDetail<ProviderSettingsView>(settingsPath(provider), signal);

export async function authorizeProviderManagement(
  password: string,
): Promise<ProviderAuthorization> {
  const response = await consoleFetch("/providers/reauth", {
    method: "POST",
    body: { password },
    skipAuthRetry: true,
  });
  if (!response.ok) throw await readApiError(response);
  return response.json();
}

export async function updateProviderSettings(
  provider: string,
  input: ProviderSettingsInput,
  etag: string,
  token: string,
): Promise<MutationResponse> {
  const response = await consoleFetch(settingsPath(provider), {
    method: "PUT",
    body: input,
    ifMatch: etag,
    providerAuthorization: token,
    skipAuthRetry: true,
  });
  if (!response.ok) throw await readApiError(response);
  return response.json();
}
