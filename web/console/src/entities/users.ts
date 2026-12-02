import {
  keepPreviousData,
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { apiGet, apiPost, apiPut, apiSend, buildQuery } from "@/api/client";
import type {
  AdminApiKeyListQuery,
  AdminApiKeyPage,
  AdminApiKeyView,
  ApiKeyCreateInput,
  ApiKeyPolicyInput,
  ApiKeyPolicyView,
  ApiKeyUpdateInput,
  ControlPlaneUser,
  InvitationResponse,
  InviteUserInput,
  MutationResponse,
  RegistrationInvitationCodeCreateInput,
  RegistrationInvitationCodeCreateResponse,
  RegistrationInvitationCodeUpdateInput,
  RegistrationInvitationCodeView,
  TemporaryPasswordInput,
  TemporaryPasswordResponse,
  UserBatchUpdateInput,
  UserBatchUpdateResponse,
  UserGroupInput,
  UserGroupView,
  UserListQuery,
  UserPage,
  UserUpdateInput,
} from "@/api/types";
import {
  makeCreate,
  makeDetail,
  makeDetailQueryOptions,
  makeList,
  makeListQueryOptions,
  makeUpdate,
} from "./query-helpers";

const USERS_KEY = ["console", "users"] as const;
const USER_GROUPS_KEY = ["console", "user-groups"] as const;
const REGISTRATION_CODES_KEY = ["console", "registration-invitation-codes"] as const;
const POLICIES_KEY = ["console", "api-key-policies"] as const;
const ADMIN_KEYS_KEY = ["console", "admin-api-keys"] as const;

export const userKeys = {
  users: USERS_KEY,
  usersList: (params: UserListQuery = {}) => [...USERS_KEY, params] as const,
  userDetail: (id: string) => ["console", "users", id] as const,
  userGroups: USER_GROUPS_KEY,
  userGroupDetail: (id: string) => ["console", "user-groups", id] as const,
  registrationCodes: REGISTRATION_CODES_KEY,
  registrationCodeDetail: (id: string) => ["console", "registration-invitation-codes", id] as const,
  policies: POLICIES_KEY,
  policyDetail: (id: string) => ["console", "api-key-policies", id] as const,
  adminApiKeys: ADMIN_KEYS_KEY,
  adminApiKeysList: (params: AdminApiKeyListQuery = {}) => [...ADMIN_KEYS_KEY, params] as const,
  adminApiKeyDetail: (id: string) => ["console", "admin-api-keys", id] as const,
} as const;

// ---- Users ----
export function usersQueryOptions(params: UserListQuery = {}, options?: { enabled?: boolean }) {
  return queryOptions({
    queryKey: userKeys.usersList(params),
    queryFn: ({ signal }) => apiGet<UserPage>(`/users${buildQuery(params)}`, signal),
    placeholderData: keepPreviousData,
    enabled: options?.enabled ?? true,
  });
}

export const userQueryOptions = makeDetailQueryOptions<
  ControlPlaneUser,
  ReturnType<typeof userKeys.userDetail>
>("/users", userKeys.userDetail);

export function useUsers(params: UserListQuery = {}, options?: { enabled?: boolean }) {
  return useQuery(usersQueryOptions(params, options));
}

export const useUser = makeDetail(userQueryOptions);

export function useInviteUser() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: InviteUserInput) => apiPost<InvitationResponse>("/users", input),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.users });
    },
  });
}

export function useReissueUserInvitation(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () => apiPost<InvitationResponse>(`/users/${id}/invitation`),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.users });
      void queryClient.invalidateQueries({ queryKey: userKeys.userDetail(id) });
    },
  });
}

export function useIssueTemporaryPassword(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: TemporaryPasswordInput) =>
      apiPost<TemporaryPasswordResponse>(`/users/${id}/temporary-password`, input),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.users });
      void queryClient.invalidateQueries({ queryKey: userKeys.userDetail(id) });
    },
  });
}

export function useUpdateUser(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: UserUpdateInput; ifMatch: string }) =>
      apiSend<MutationResponse>(`/users/${id}`, "PATCH", input, { ifMatch }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.users });
      void queryClient.invalidateQueries({ queryKey: userKeys.userDetail(id) });
      void queryClient.invalidateQueries({ queryKey: ["console", "me", "settings"] });
    },
  });
}

export function useBatchUpdateUsers() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: UserBatchUpdateInput) =>
      apiPost<UserBatchUpdateResponse>("/users/batch", input),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.users });
    },
  });
}

export function useDeleteUser(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`/users/${id}`, "DELETE", undefined, { ifMatch }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.users });
      void queryClient.invalidateQueries({ queryKey: userKeys.adminApiKeys });
      void queryClient.removeQueries({ queryKey: userKeys.userDetail(id) });
    },
  });
}

// ---- User Groups ----
export const userGroupsQueryOptions = makeListQueryOptions<
  UserGroupView,
  typeof userKeys.userGroups
>("/user-groups", userKeys.userGroups);

export const userGroupQueryOptions = makeDetailQueryOptions<
  UserGroupView,
  ReturnType<typeof userKeys.userGroupDetail>
>("/user-groups", userKeys.userGroupDetail);

export const useUserGroups = makeList(userGroupsQueryOptions);
export const useUserGroup = makeDetail(userGroupQueryOptions);
export const useCreateUserGroup = makeCreate<UserGroupInput, MutationResponse>(
  "/user-groups",
  userKeys.userGroups,
);

export function useUpdateUserGroup(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ input, ifMatch }: { input: UserGroupInput; ifMatch: string }) =>
      apiPut<MutationResponse>(`/user-groups/${id}`, input, ifMatch),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.userGroups });
      void queryClient.invalidateQueries({ queryKey: userKeys.userGroupDetail(id) });
      void queryClient.invalidateQueries({ queryKey: userKeys.users });
      void queryClient.invalidateQueries({
        queryKey: ["console", "me", "codex-quotas"],
      });
    },
  });
}

export function useDeleteUserGroup(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`/user-groups/${id}`, "DELETE", undefined, {
        ifMatch,
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.userGroups });
      void queryClient.invalidateQueries({ queryKey: userKeys.users });
      void queryClient.invalidateQueries({ queryKey: userKeys.registrationCodes });
      void queryClient.invalidateQueries({
        queryKey: ["console", "me", "api-key-options"],
      });
      void queryClient.invalidateQueries({
        queryKey: ["console", "me", "codex-quotas"],
      });
      void queryClient.removeQueries({ queryKey: userKeys.userGroupDetail(id) });
    },
  });
}

// ---- Registration Invitation Codes ----
export const registrationInvitationCodesQueryOptions = makeListQueryOptions<
  RegistrationInvitationCodeView,
  typeof userKeys.registrationCodes
>("/registration-invitation-codes", userKeys.registrationCodes);

export const registrationInvitationCodeQueryOptions = makeDetailQueryOptions<
  RegistrationInvitationCodeView,
  ReturnType<typeof userKeys.registrationCodeDetail>
>("/registration-invitation-codes", userKeys.registrationCodeDetail);

export const useRegistrationInvitationCodes = makeList(registrationInvitationCodesQueryOptions);
export const useRegistrationInvitationCode = makeDetail(registrationInvitationCodeQueryOptions);
export const useCreateRegistrationInvitationCode = makeCreate<
  RegistrationInvitationCodeCreateInput,
  RegistrationInvitationCodeCreateResponse
>("/registration-invitation-codes", userKeys.registrationCodes);
export const useUpdateRegistrationInvitationCode =
  makeUpdate<RegistrationInvitationCodeUpdateInput>(
    "/registration-invitation-codes",
    userKeys.registrationCodes,
    userKeys.registrationCodeDetail,
  );

// ---- API Key Policies ----
export const apiKeyPoliciesQueryOptions = makeListQueryOptions<
  ApiKeyPolicyView,
  typeof userKeys.policies
>("/api-key-policies", userKeys.policies);

export const apiKeyPolicyQueryOptions = makeDetailQueryOptions<
  ApiKeyPolicyView,
  ReturnType<typeof userKeys.policyDetail>
>("/api-key-policies", userKeys.policyDetail);

export const useApiKeyPolicies = makeList(apiKeyPoliciesQueryOptions);
export const useApiKeyPolicy = makeDetail(apiKeyPolicyQueryOptions);
export const useCreateApiKeyPolicy = makeCreate<ApiKeyPolicyInput, MutationResponse>(
  "/api-key-policies",
  userKeys.policies,
);
export const useUpdateApiKeyPolicy = makeUpdate<ApiKeyPolicyInput>(
  "/api-key-policies",
  userKeys.policies,
  userKeys.policyDetail,
);

// ---- Admin API Keys ----
export function adminApiKeysQueryOptions(
  params: AdminApiKeyListQuery = {},
  options?: { enabled?: boolean },
) {
  return queryOptions({
    queryKey: userKeys.adminApiKeysList(params),
    queryFn: ({ signal }) => apiGet<AdminApiKeyPage>(`/api-keys${buildQuery(params)}`, signal),
    placeholderData: keepPreviousData,
    enabled: options?.enabled ?? true,
  });
}

export const adminApiKeyQueryOptions = makeDetailQueryOptions<
  AdminApiKeyView,
  ReturnType<typeof userKeys.adminApiKeyDetail>
>("/api-keys", userKeys.adminApiKeyDetail);

export function useAdminApiKeys(
  params: AdminApiKeyListQuery = {},
  options?: { enabled?: boolean },
) {
  return useQuery(adminApiKeysQueryOptions(params, options));
}

export const useAdminApiKey = makeDetail(adminApiKeyQueryOptions);
export const useCreateAdminApiKey = makeCreate<ApiKeyCreateInput, MutationResponse>(
  "/api-keys",
  userKeys.adminApiKeys,
);
export const useUpdateAdminApiKey = makeUpdate<ApiKeyUpdateInput>(
  "/api-keys",
  userKeys.adminApiKeys,
  userKeys.adminApiKeyDetail,
);

export function useRevokeAdminApiKey() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ id, reason }: { id: string; reason: { reason: string } }) =>
      apiPost<MutationResponse>(`/api-keys/${id}/revoke`, reason),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.adminApiKeys });
    },
  });
}

export function useDeleteAdminApiKey(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ifMatch }: { ifMatch: string }) =>
      apiSend<MutationResponse>(`/api-keys/${id}`, "DELETE", undefined, {
        ifMatch,
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: userKeys.adminApiKeys });
      queryClient.removeQueries({ queryKey: userKeys.adminApiKeyDetail(id) });
    },
  });
}
