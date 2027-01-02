import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiGet, apiGetDetail, apiPost, apiPut } from "@/api/client";
import type { MutationResponse } from "@/api/types";

export function makeList<T>(
  basePath: string,
  queryKey: readonly unknown[],
  parse?: (text: string) => unknown,
) {
  return (enabled = true) =>
    useQuery({
      queryKey,
      queryFn: () => apiGet<T[]>(basePath, undefined, parse),
      placeholderData: keepPreviousData,
      enabled,
    });
}

export function makeDetail<T>(
  basePath: string,
  detailKey: (id: string) => readonly unknown[],
  parse?: (text: string) => unknown,
) {
  return (id: string) => {
    const query = useQuery({
      queryKey: detailKey(id),
      queryFn: ({ signal }) => apiGetDetail<T>(`${basePath}/${id}`, signal, parse),
      enabled: Boolean(id) && id !== "new",
      staleTime: 0,
      refetchOnWindowFocus: true,
    });
    return {
      data: query.data,
      etag: query.data?.etag ?? "",
      isLoading: query.isLoading,
      error: query.error,
      refetch: query.refetch,
    };
  };
}

export function makeCreate<TBody, TResp extends MutationResponse>(
  basePath: string,
  listKey: readonly unknown[],
) {
  return () => {
    const queryClient = useQueryClient();
    return useMutation({
      mutationFn: (input: TBody) => apiPost<TResp>(basePath, input),
      onSuccess: () => {
        void queryClient.invalidateQueries({ queryKey: listKey });
      },
    });
  };
}

export function makeUpdate<TBody>(
  basePath: string,
  listKey: readonly unknown[],
  detailKey: (id: string) => readonly unknown[],
) {
  return (id: string) => {
    const queryClient = useQueryClient();
    return useMutation({
      mutationFn: ({ input, ifMatch }: { input: TBody; ifMatch: string }) =>
        apiPut<MutationResponse>(`${basePath}/${id}`, input, ifMatch),
      onSuccess: () => {
        void queryClient.invalidateQueries({ queryKey: listKey });
        void queryClient.invalidateQueries({ queryKey: detailKey(id) });
      },
    });
  };
}
