import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiGet, apiPost, apiPut, apiSend, buildQuery } from "@/api/client";
import type {
  AdminApiKeyListQuery,
  AdminApiKeyPage,
  AdminApiKeyView,
  ApiKeyPolicyInput,
  ApiKeyPolicyView,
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
import { makeCreate, makeDetail, makeList, makeUpdate } from "./query-helpers";

const USERS_KEY = ["console", "users"] as const;
const USER_GROUPS_KEY = ["console", "user-groups"] as const;
const REGISTRATION_CODES_KEY = ["console", "registration-invitation-codes"] as const;
const POLICIES_KEY = ["console", "api-key-policies"] as const;
const ADMIN_KEYS_KEY = ["console", "admin-api-keys"] as const;

const userKeys = {
  users: USERS_KEY,
  usersList: (params: UserListQuery = {}) => [...USERS_KEY, params] as const,
  userDetail: (id: string) => [...USERS_KEY, id] as const,
  userGroups: USER_GROUPS_KEY,
  userGroupDetail: (id: string) => [...USER_GROUPS_KEY, id] as const,
  registrationCodes: REGISTRATION_CODES_KEY,
  registrationCodeDetail: (id: string) => [...REGISTRATION_CODES_KEY, id] as const,
  policies: POLICIES_KEY,
  policyDetail: (id: string) => [...POLICIES_KEY, id] as const,
  adminApiKeys: ADMIN_KEYS_KEY,
  adminApiKeysList: (params: AdminApiKeyListQuery = {}) => [...ADMIN_KEYS_KEY, params] as const,
  adminApiKeyDetail: (id: string) => [...ADMIN_KEYS_KEY, id] as const,
} as const;

export function useUsers(params: UserListQuery = {}, options?: { enabled?: boolean }) {
  return useQuery({
    queryKey: userKeys.usersList(params),
    queryFn: ({ signal }) => apiGet<UserPage>(`/users${buildQuery(params)}`, signal),
    placeholderData: keepPreviousData,
    enabled: options?.enabled ?? true,
  });
}

export const useUser = makeDetail<ControlPlaneUser>("/users", userKeys.userDetail);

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

export const useUserGroups = makeList<UserGroupView>("/user-groups", userKeys.userGroups);
export const useUserGroup = makeDetail<UserGroupView>("/user-groups", userKeys.userGroupDetail);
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
        queryKey: ["console", "me", "quotas"],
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
        queryKey: ["console", "me", "quotas"],
      });
      void queryClient.removeQueries({ queryKey: userKeys.userGroupDetail(id) });
    },
  });
}

export const useRegistrationInvitationCodes = makeList<RegistrationInvitationCodeView>(
  "/registration-invitation-codes",
  userKeys.registrationCodes,
);
export const useRegistrationInvitationCode = makeDetail<RegistrationInvitationCodeView>(
  "/registration-invitation-codes",
  userKeys.registrationCodeDetail,
);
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

export const useApiKeyPolicies = makeList<ApiKeyPolicyView>("/api-key-policies", userKeys.policies);
export const useApiKeyPolicy = makeDetail<ApiKeyPolicyView>(
  "/api-key-policies",
  userKeys.policyDetail,
);
export const useCreateApiKeyPolicy = makeCreate<ApiKeyPolicyInput, MutationResponse>(
  "/api-key-policies",
  userKeys.policies,
);
export const useUpdateApiKeyPolicy = makeUpdate<ApiKeyPolicyInput>(
  "/api-key-policies",
  userKeys.policies,
  userKeys.policyDetail,
);

export function useAdminApiKeys(
  params: AdminApiKeyListQuery = {},
  options?: { enabled?: boolean },
) {
  return useQuery({
    queryKey: userKeys.adminApiKeysList(params),
    queryFn: ({ signal }) => apiGet<AdminApiKeyPage>(`/api-keys${buildQuery(params)}`, signal),
    placeholderData: keepPreviousData,
    enabled: options?.enabled ?? true,
  });
}

export const useAdminApiKey = makeDetail<AdminApiKeyView>("/api-keys", userKeys.adminApiKeyDetail);
