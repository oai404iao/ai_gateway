import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiGet, apiPost, apiPut, apiSend } from "@/api/client";
import type {
  CapabilityBatchUpdateInput,
  CapabilityBatchUpdateResponse,
  ChannelCapabilityInput,
  ChannelCapabilityView,
  ChannelModelDiscoveryInput,
  ChannelModelDiscoveryResponse,
  LogicalChannelInput,
  LogicalChannelUpdateInput,
  LogicalChannelView,
  LogicalChannelWorkspaceView,
  ModelRuleCreateInput,
  MutationResponse,
  OperationRuleInput,
  OperationRuleView,
  RoutingGroupInput,
  RoutingGroupView,
  RoutingProfileView,
  TopologySummaryResponse,
  UpstreamAccessInput,
  UpstreamAccessView,
  UpstreamCredentialCreateInput,
  UpstreamCredentialDetail,
  UpstreamCredentialInput,
  UpstreamCredentialView,
} from "@/api/types";
import { makeCreate, makeDetail, makeList, makeUpdate } from "./query-helpers";

const ACCESSES_KEY = ["console", "upstream-accesses"] as const;
const ROUTING_GROUPS_KEY = ["console", "routing-groups"] as const;
const LOGICAL_CHANNELS_KEY = ["console", "logical-channels"] as const;
const CAPABILITIES_KEY = ["console", "channel-capabilities"] as const;
const OPERATION_RULES_KEY = ["console", "operation-rules"] as const;
const ROUTING_PROFILES_KEY = ["console", "routing-profiles"] as const;
const CREDENTIALS_KEY = ["console", "upstream-credentials"] as const;

export const routingKeys = {
  topologySummary: ["console", "routing-topology-summary"],
  accesses: ACCESSES_KEY,
  accessDetail: (id: string) => [...ACCESSES_KEY, id] as const,
  routingGroups: ROUTING_GROUPS_KEY,
  routingGroupDetail: (id: string) => [...ROUTING_GROUPS_KEY, id] as const,
  logicalChannels: LOGICAL_CHANNELS_KEY,
  logicalChannelDetail: (id: string) => [...LOGICAL_CHANNELS_KEY, id] as const,
  capabilities: CAPABILITIES_KEY,
  capabilityDetail: (id: string) => [...CAPABILITIES_KEY, id] as const,
  operationRules: OPERATION_RULES_KEY,
  operationRuleDetail: (id: string) => [...OPERATION_RULES_KEY, id] as const,
  routingProfiles: ROUTING_PROFILES_KEY,
  credentials: CREDENTIALS_KEY,
  credentialDetail: (id: string) => [...CREDENTIALS_KEY, id] as const,
} as const;

const ACCESSES_PATH = "/routing/accesses";

export const useUpstreamAccesses = makeList<UpstreamAccessView>(
  ACCESSES_PATH,
  routingKeys.accesses,
);
export const useUpstreamAccess = makeDetail<UpstreamAccessView>(
  ACCESSES_PATH,
  routingKeys.accessDetail,
);
export const useCreateUpstreamAccess = makeCreate<UpstreamAccessInput, MutationResponse>(
  ACCESSES_PATH,
  routingKeys.accesses,
);
export const useUpdateUpstreamAccess = makeUpdate<UpstreamAccessInput>(
  ACCESSES_PATH,
  routingKeys.accesses,
  routingKeys.accessDetail,
);

const ROUTING_GROUPS_PATH = "/routing/groups";

export const useRoutingGroups = makeList<RoutingGroupView>(
  ROUTING_GROUPS_PATH,
  routingKeys.routingGroups,
);
export const useRoutingGroup = makeDetail<RoutingGroupView>(
  ROUTING_GROUPS_PATH,
  routingKeys.routingGroupDetail,
);
export const useCreateRoutingGroup = makeCreate<RoutingGroupInput, MutationResponse>(
  ROUTING_GROUPS_PATH,
  routingKeys.routingGroups,
);

export function useUpdateRoutingGroup(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: RoutingGroupInput; ifMatch: string }) =>
      apiPut<MutationResponse>(`${ROUTING_GROUPS_PATH}/${id}`, input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.routingGroups });
      void queryClient.invalidateQueries({ queryKey: routingKeys.routingGroupDetail(id) });
      void queryClient.invalidateQueries({ queryKey: routingKeys.logicalChannels });
    },
  });
}

export function useDeleteRoutingGroup(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`${ROUTING_GROUPS_PATH}/${id}`, "DELETE", undefined, { ifMatch }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.routingGroups });
      void queryClient.invalidateQueries({ queryKey: routingKeys.logicalChannels });
      queryClient.removeQueries({ queryKey: routingKeys.routingGroupDetail(id) });
    },
  });
}

const LOGICAL_CHANNELS_PATH = "/routing/logical-channels";

export function useLogicalChannels(enabled = true) {
  return useQuery({
    queryKey: routingKeys.logicalChannels,
    queryFn: () => apiGet<LogicalChannelView[]>(LOGICAL_CHANNELS_PATH),
    placeholderData: keepPreviousData,
    enabled,
    refetchInterval: 30_000,
  });
}
export const useLogicalChannel = makeDetail<LogicalChannelView>(
  LOGICAL_CHANNELS_PATH,
  routingKeys.logicalChannelDetail,
);
export function useLogicalChannelWorkspace(id?: string) {
  return useQuery({
    queryKey: [...routingKeys.logicalChannelDetail(id ?? ""), "workspace"] as const,
    queryFn: ({ signal }) =>
      apiGet<LogicalChannelWorkspaceView>(`${LOGICAL_CHANNELS_PATH}/${id}/workspace`, signal),
    enabled: Boolean(id && id !== "new"),
    refetchOnWindowFocus: false,
  });
}
export const useCreateLogicalChannel = makeCreate<LogicalChannelInput, MutationResponse>(
  LOGICAL_CHANNELS_PATH,
  routingKeys.logicalChannels,
);

export function useUpdateLogicalChannel(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: LogicalChannelUpdateInput; ifMatch: string }) =>
      apiPut<MutationResponse>(`${LOGICAL_CHANNELS_PATH}/${id}`, input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.logicalChannels, exact: true });
      void queryClient.invalidateQueries({
        queryKey: routingKeys.logicalChannelDetail(id),
        refetchType: "none",
      });
      void queryClient.invalidateQueries({ queryKey: routingKeys.topologySummary });
      void queryClient.invalidateQueries({ queryKey: routingKeys.capabilities });
    },
  });
}

export function useDeleteLogicalChannel(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`${LOGICAL_CHANNELS_PATH}/${id}`, "DELETE", undefined, { ifMatch }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.logicalChannels });
      void queryClient.invalidateQueries({ queryKey: routingKeys.capabilities });
      queryClient.removeQueries({ queryKey: routingKeys.logicalChannelDetail(id) });
    },
  });
}

const CAPABILITIES_PATH = "/routing/capabilities";

export const useChannelCapabilities = makeList<ChannelCapabilityView>(
  CAPABILITIES_PATH,
  routingKeys.capabilities,
);
export const useChannelCapability = makeDetail<ChannelCapabilityView>(
  CAPABILITIES_PATH,
  routingKeys.capabilityDetail,
);
export const useCreateChannelCapability = makeCreate<ChannelCapabilityInput, MutationResponse>(
  CAPABILITIES_PATH,
  routingKeys.capabilities,
);

export function useBatchUpdateCapabilities() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: CapabilityBatchUpdateInput) =>
      apiPost<CapabilityBatchUpdateResponse>(`${CAPABILITIES_PATH}/batch`, input),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.capabilities });
      void queryClient.invalidateQueries({ queryKey: routingKeys.operationRules });
    },
  });
}

export function useRecoverCapability(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`${CAPABILITIES_PATH}/${id}/recover`, "POST", undefined, {
        ifMatch,
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.capabilities });
    },
  });
}

export function useUpdateChannelCapability(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: ChannelCapabilityInput; ifMatch: string }) =>
      apiPut<MutationResponse>(`${CAPABILITIES_PATH}/${id}`, input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.capabilities });
      void queryClient.invalidateQueries({ queryKey: routingKeys.capabilityDetail(id) });
      void queryClient.invalidateQueries({ queryKey: routingKeys.operationRules });
    },
  });
}

export function useDeleteChannelCapability(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`${CAPABILITIES_PATH}/${id}`, "DELETE", undefined, { ifMatch }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.capabilities });
      void queryClient.invalidateQueries({ queryKey: routingKeys.operationRules });
      queryClient.removeQueries({ queryKey: routingKeys.capabilityDetail(id) });
    },
  });
}

const OPERATION_RULES_PATH = "/routing/operation-rules";

export const useRoutingProfiles = makeList<RoutingProfileView>(
  "/routing/profiles",
  routingKeys.routingProfiles,
);
export const useCreateRoutingProfile = makeCreate<ModelRuleCreateInput, MutationResponse>(
  "/routing/profiles",
  routingKeys.routingProfiles,
);

export const useOperationRules = makeList<OperationRuleView>(
  OPERATION_RULES_PATH,
  routingKeys.operationRules,
);
export const useOperationRule = makeDetail<OperationRuleView>(
  OPERATION_RULES_PATH,
  routingKeys.operationRuleDetail,
);
export const useCreateOperationRule = makeCreate<OperationRuleInput, MutationResponse>(
  OPERATION_RULES_PATH,
  routingKeys.operationRules,
);

export function useUpdateOperationRule(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: OperationRuleInput; ifMatch: string }) =>
      apiPut<MutationResponse>(`${OPERATION_RULES_PATH}/${id}`, input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.operationRules });
      void queryClient.invalidateQueries({ queryKey: routingKeys.operationRuleDetail(id) });
    },
  });
}

const CREDENTIALS_PATH = "/routing/upstream-credentials";

export const useUpstreamCredentials = makeList<UpstreamCredentialView>(
  CREDENTIALS_PATH,
  routingKeys.credentials,
);
export const useUpstreamCredential = makeDetail<UpstreamCredentialDetail>(
  CREDENTIALS_PATH,
  routingKeys.credentialDetail,
);
export const useCreateUpstreamCredential = makeCreate<
  UpstreamCredentialCreateInput,
  MutationResponse
>(CREDENTIALS_PATH, routingKeys.credentials);
export const useUpdateUpstreamCredential = makeUpdate<UpstreamCredentialInput>(
  CREDENTIALS_PATH,
  routingKeys.credentials,
  routingKeys.credentialDetail,
);

export function useDeleteUpstreamCredential(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (ifMatch: string) =>
      apiSend<MutationResponse>(`${CREDENTIALS_PATH}/${id}`, "DELETE", undefined, { ifMatch }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: routingKeys.credentials });
      queryClient.removeQueries({ queryKey: routingKeys.credentialDetail(id) });
    },
  });
}

export function useDiscoverChannelModels() {
  return useMutation({
    mutationFn: (input: ChannelModelDiscoveryInput) =>
      apiPost<ChannelModelDiscoveryResponse>("/routing/channels/models/discover", input),
  });
}

export function useTopologySummary() {
  return useQuery({
    queryKey: routingKeys.topologySummary,
    staleTime: 0,
    queryFn: ({ signal }) => apiGet<TopologySummaryResponse>("/routing/topology-summary", signal),
    refetchInterval: 30_000,
  });
}
