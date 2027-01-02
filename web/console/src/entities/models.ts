import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiGet, apiPost, apiPut, apiSend } from "@/api/client";
import { parseModelJson } from "@/api/model-json";
import type {
  ControlPlaneModel,
  ModelImportRequest,
  ModelImportResponse,
  ModelInput,
  ModelOnboardingInput,
  ModelOnboardingResponse,
  ModelSyncPreview,
  ModelSyncPreviewRequest,
  ModelWorkspaceView,
  MutationResponse,
  OperationRuleView,
  RoutingProfileView,
} from "@/api/types";
import { PROVIDERS_KEY } from "@/features/admin/providers/api";
import { makeCreate, makeDetail, makeList } from "./query-helpers";
import { routingKeys } from "./routing";

const MODELS_KEY = ["console", "models"] as const;

const modelKeys = {
  all: MODELS_KEY,
  detail: (id: string) => [...MODELS_KEY, id] as const,
  workspace: (id: string) => [...MODELS_KEY, id, "workspace"] as const,
} as const;

export const useModels = makeList<ControlPlaneModel>("/models", modelKeys.all, parseModelJson);
export const useModel = makeDetail<ControlPlaneModel>("/models", modelKeys.detail, parseModelJson);
export function useModelWorkspace(id: string) {
  return useQuery({
    queryKey: modelKeys.workspace(id),
    queryFn: ({ signal }) => apiGet<ModelWorkspaceView>(`/models/${id}/workspace`, signal),
    refetchOnWindowFocus: false,
  });
}
export const useCreateModel = makeCreate<ModelInput, MutationResponse>("/models", modelKeys.all);

const onboardingKeys = [
  modelKeys.all,
  routingKeys.capabilities,
  routingKeys.routingProfiles,
  routingKeys.operationRules,
] as const;

export function useReloadOnboarding() {
  const client = useQueryClient();
  return async () => {
    await Promise.all(
      [
        ...onboardingKeys,
        routingKeys.logicalChannels,
        routingKeys.accesses,
        routingKeys.routingGroups,
        routingKeys.credentials,
        PROVIDERS_KEY,
      ].map((queryKey) =>
        client.refetchQueries({ queryKey, exact: true, type: "all" }, { throwOnError: true }),
      ),
    );
    return {
      models: client.getQueryData<ControlPlaneModel[]>(modelKeys.all)!,
      profiles: client.getQueryData<RoutingProfileView[]>(routingKeys.routingProfiles)!,
      rules: client.getQueryData<OperationRuleView[]>(routingKeys.operationRules)!,
    };
  };
}

export function useOnboardModel() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (input: ModelOnboardingInput) =>
      apiPost<ModelOnboardingResponse>("/models/onboarding", input),
    onSuccess: () =>
      Promise.all(onboardingKeys.map((queryKey) => client.invalidateQueries({ queryKey }))),
  });
}

export function useUpdateModel(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: ModelInput; ifMatch: string }) =>
      apiPut<MutationResponse>(`/models/${id}`, input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: modelKeys.all });
      void queryClient.invalidateQueries({ queryKey: modelKeys.detail(id) });
      void queryClient.invalidateQueries({ queryKey: modelKeys.workspace(id) });
      void queryClient.invalidateQueries({ queryKey: routingKeys.routingProfiles });
      void queryClient.invalidateQueries({ queryKey: routingKeys.operationRules });
    },
  });
}

export function useDeleteModel(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`/models/${id}`, "DELETE", undefined, {
        ifMatch,
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: modelKeys.all });
      void queryClient.invalidateQueries({ queryKey: routingKeys.routingProfiles });
      void queryClient.invalidateQueries({ queryKey: routingKeys.operationRules });
      void queryClient.invalidateQueries({ queryKey: routingKeys.capabilities });
      queryClient.removeQueries({ queryKey: modelKeys.detail(id) });
    },
  });
}

export function useModelSyncPreview() {
  return useMutation({
    mutationFn: (input: ModelSyncPreviewRequest) =>
      apiPost<ModelSyncPreview>("/catalog/models/sync/preview", input),
  });
}

export function useApplyCatalogModels() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: ModelImportRequest) =>
      apiPost<ModelImportResponse>("/catalog/models/import", input),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: modelKeys.all });
    },
  });
}
