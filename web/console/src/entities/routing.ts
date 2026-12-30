import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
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
import {
  makeCreate,
  makeDetail,
  makeDetailQueryOptions,
  makeList,
  makeListQueryOptions,
  makeUpdate,
} from "./query-helpers";

const ACCESSES_KEY = ["console", "upstream-accesses"] as const;
const ROUTING_GROUPS_KEY = ["console", "routing-groups"] as const;
const LOGICAL_CHANNELS_KEY = ["console", "logical-channels"] as const;
const CAPABILITIES_KEY = ["console", "channel-capabilities"] as const;
const OPERATION_RULES_KEY = ["console", "operation-rules"] as const;
const ROUTING_PROFILES_KEY = ["console", "routing-profiles"] as const;
const CREDENTIALS_KEY = ["console", "upstream-credentials"] as const;

export const routingKeys = {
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

// ---- Upstream accesses ----
const ACCESSES_PATH = "/routing/accesses";

export const upstreamAccessesQueryOptions = makeListQueryOptions<
  UpstreamAccessView,
  typeof routingKeys.accesses
>(ACCESSES_PATH, routingKeys.accesses);

export const upstreamAccessQueryOptions = makeDetailQueryOptions<
  UpstreamAccessView,
  ReturnType<typeof routingKeys.accessDetail>
>(ACCESSES_PATH, routingKeys.accessDetail);

export const useUpstreamAccesses = makeList(upstreamAccessesQueryOptions);
export const useUpstreamAccess = makeDetail(upstreamAccessQueryOptions);
export const useCreateUpstreamAccess = makeCreate<UpstreamAccessInput, MutationResponse>(
  ACCESSES_PATH,
  routingKeys.accesses,
);
export const useUpdateUpstreamAccess = makeUpdate<UpstreamAccessInput>(
  ACCESSES_PATH,
  routingKeys.accesses,
  routingKeys.accessDetail,
);

// ---- Routing groups ----
const ROUTING_GROUPS_PATH = "/routing/groups";

export const routingGroupsQueryOptions = makeListQueryOptions<
  RoutingGroupView,
  typeof routingKeys.routingGroups
>(ROUTING_GROUPS_PATH, routingKeys.routingGroups);

export const routingGroupQueryOptions = makeDetailQueryOptions<
  RoutingGroupView,
  ReturnType<typeof routingKeys.routingGroupDetail>
>(ROUTING_GROUPS_PATH, routingKeys.routingGroupDetail);

export const useRoutingGroups = makeList(routingGroupsQueryOptions);
export const useRoutingGroup = makeDetail(routingGroupQueryOptions);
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

// ---- Logical channels ----
const LOGICAL_CHANNELS_PATH = "/routing/logical-channels";

export const logicalChannelsQueryOptions = makeListQueryOptions<
  LogicalChannelView,
  typeof routingKeys.logicalChannels
>(LOGICAL_CHANNELS_PATH, routingKeys.logicalChannels);

export const logicalChannelQueryOptions = makeDetailQueryOptions<
  LogicalChannelView,
  ReturnType<typeof routingKeys.logicalChannelDetail>
>(LOGICAL_CHANNELS_PATH, routingKeys.logicalChannelDetail);

export function useLogicalChannels(enabled = true) {
  return useQuery({ ...logicalChannelsQueryOptions(enabled), refetchInterval: 30_000 });
}
export const useLogicalChannel = makeDetail(logicalChannelQueryOptions);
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
      void queryClient.invalidateQueries({ queryKey: TOPOLOGY_SUMMARY_KEY });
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

// ---- Channel capabilities ----
const CAPABILITIES_PATH = "/routing/capabilities";

export const channelCapabilitiesQueryOptions = makeListQueryOptions<
  ChannelCapabilityView,
  typeof routingKeys.capabilities
>(CAPABILITIES_PATH, routingKeys.capabilities);

export const channelCapabilityQueryOptions = makeDetailQueryOptions<
  ChannelCapabilityView,
  ReturnType<typeof routingKeys.capabilityDetail>
>(CAPABILITIES_PATH, routingKeys.capabilityDetail);

export const useChannelCapabilities = makeList(channelCapabilitiesQueryOptions);
export const useChannelCapability = makeDetail(channelCapabilityQueryOptions);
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

// ---- Routing profiles & operation rules ----
const OPERATION_RULES_PATH = "/routing/operation-rules";

export const routingProfilesQueryOptions = makeListQueryOptions<
  RoutingProfileView,
  typeof routingKeys.routingProfiles
>("/routing/profiles", routingKeys.routingProfiles);

export const useRoutingProfiles = makeList(routingProfilesQueryOptions);
export const useCreateRoutingProfile = makeCreate<ModelRuleCreateInput, MutationResponse>(
  "/routing/profiles",
  routingKeys.routingProfiles,
);

export const operationRulesQueryOptions = makeListQueryOptions<
  OperationRuleView,
  typeof routingKeys.operationRules
>(OPERATION_RULES_PATH, routingKeys.operationRules);

export const operationRuleQueryOptions = makeDetailQueryOptions<
  OperationRuleView,
  ReturnType<typeof routingKeys.operationRuleDetail>
>(OPERATION_RULES_PATH, routingKeys.operationRuleDetail);

export const useOperationRules = makeList(operationRulesQueryOptions);
export const useOperationRule = makeDetail(operationRuleQueryOptions);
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

// ---- Upstream credentials ----
const CREDENTIALS_PATH = "/routing/upstream-credentials";

export const upstreamCredentialsQueryOptions = makeListQueryOptions<
  UpstreamCredentialView,
  typeof routingKeys.credentials
>(CREDENTIALS_PATH, routingKeys.credentials);

export const upstreamCredentialQueryOptions = makeDetailQueryOptions<
  UpstreamCredentialDetail,
  ReturnType<typeof routingKeys.credentialDetail>
>(CREDENTIALS_PATH, routingKeys.credentialDetail);

export const useUpstreamCredentials = makeList(upstreamCredentialsQueryOptions);
export const useUpstreamCredential = makeDetail(upstreamCredentialQueryOptions);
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

// ---- Model discovery ----
export function useDiscoverChannelModels() {
  return useMutation({
    mutationFn: (input: ChannelModelDiscoveryInput) =>
      apiPost<ChannelModelDiscoveryResponse>("/routing/channels/models/discover", input),
  });
}

// ---- Topology summary BFF ----
const TOPOLOGY_SUMMARY_KEY = ["console", "routing-topology-summary"] as const;

export function topologySummaryQueryOptions() {
  return queryOptions({
    queryKey: TOPOLOGY_SUMMARY_KEY,
    staleTime: 0,
    queryFn: ({ signal }) => apiGet<TopologySummaryResponse>("/routing/topology-summary", signal),
  });
}

export function useTopologySummary(enabled = true) {
  return useQuery({ ...topologySummaryQueryOptions(), enabled, refetchInterval: 30_000 });
}
