import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { routingKeys } from "@/entities/routing";
import { apiGet, apiGetDetail, apiPost, apiPut, apiSend } from "@/api/client";
import type {
  OAuthCredentialBatchInput,
  OAuthCredentialBatchResponse,
  OAuthCredentialExportBundle,
  OAuthCredentialExportInput,
  OAuthCredentialImportInput,
  OAuthCredentialUpdateInput,
  OAuthCredentialView,
  OAuthCompleteInput,
  OAuthStartInput,
  OAuthStartResponse,
  MutationResponse,
} from "@/api/types";

const credentialsKey = [...routingKeys.credentials, "oauth"] as const;
const credentialKey = (id: string) => [...credentialsKey, id] as const;

export function useOAuthCredentials(provider: string) {
  return useQuery({
    queryKey: credentialsKey,
    queryFn: ({ signal }) =>
      apiGet<OAuthCredentialView[]>("/routing/upstream-credentials/oauth", signal),
    select: (rows) => rows.filter((row) => row.provider_kind === provider),
    refetchInterval: 30_000,
  });
}

export function useOAuthCredential(id: string) {
  return useQuery({
    queryKey: credentialKey(id),
    queryFn: ({ signal }) =>
      apiGetDetail<OAuthCredentialView>(`/routing/upstream-credentials/oauth/${id}`, signal),
    enabled: Boolean(id),
    staleTime: 0,
    refetchOnWindowFocus: true,
  });
}

export function useStartOAuth(provider: string) {
  return useMutation({
    mutationFn: (input: OAuthStartInput) =>
      apiPost<OAuthStartResponse>(`/routing/upstream-credentials/${provider}/oauth/flows`, input),
  });
}

export function useCompleteOAuth(provider: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ flowId, input }: { flowId: string; input: OAuthCompleteInput }) =>
      apiPost<MutationResponse>(
        `/routing/upstream-credentials/${provider}/oauth/flows/${flowId}/complete`,
        input,
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.credentials });
    },
  });
}

export function useImportOAuthCredential() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: OAuthCredentialImportInput) =>
      apiPost<MutationResponse>("/routing/upstream-credentials/oauth", input),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.credentials });
    },
  });
}

export function useExportOAuthCredentials() {
  return useMutation({
    mutationFn: (input: OAuthCredentialExportInput) =>
      apiPost<OAuthCredentialExportBundle>("/routing/upstream-credentials/oauth/export", input),
  });
}

export function useUpdateOAuthCredential(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: OAuthCredentialUpdateInput; ifMatch: string }) =>
      apiPut<MutationResponse>(`/routing/upstream-credentials/oauth/${id}`, input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.credentials });
    },
  });
}

export function useDeleteOAuthCredential() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ id, ifMatch }: { id: string; ifMatch: string }) =>
      apiSend<MutationResponse>(`/routing/upstream-credentials/oauth/${id}`, "DELETE", undefined, {
        ifMatch,
      }),
    onSuccess: (_data, { id }) => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.credentials });
      void queryClient.removeQueries({ queryKey: credentialKey(id) });
    },
  });
}

export function useBatchUpdateOAuthCredentials() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: OAuthCredentialBatchInput) =>
      apiPost<OAuthCredentialBatchResponse>("/routing/upstream-credentials/oauth/batch", input),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.credentials });
    },
  });
}

export function useRefreshOAuthCredential(provider: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      apiPost<void>(`/routing/upstream-credentials/${provider}/${id}/refresh`),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.credentials });
    },
  });
}
