import {
  keepPreviousData,
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { apiGet, apiGetDetail, apiPost, apiPut } from "@/api/client";
import type { MutationResponse } from "@/api/types";

export function makeListQueryOptions<T, const TKey extends readonly unknown[]>(
  basePath: string,
  queryKey: TKey,
  parse?: (text: string) => unknown,
) {
  return (enabled = true) =>
    queryOptions({
      queryKey,
      queryFn: () => apiGet<T[]>(basePath, undefined, parse),
      placeholderData: keepPreviousData,
      enabled,
    });
}

export function makeList<T, const TKey extends readonly unknown[]>(
  optionsFactory: (
    enabled?: boolean,
  ) => ReturnType<ReturnType<typeof makeListQueryOptions<T, TKey>>>,
) {
  return (enabled = true) => useQuery(optionsFactory(enabled));
}

export function makeDetailQueryOptions<T, const TKey extends readonly unknown[]>(
  basePath: string,
  detailKey: (id: string) => TKey,
  parse?: (text: string) => unknown,
) {
  return (id: string) =>
    queryOptions({
      queryKey: detailKey(id),
      queryFn: ({ signal }) => apiGetDetail<T>(`${basePath}/${id}`, signal, parse),
      enabled: Boolean(id) && id !== "new",
      staleTime: 0,
      refetchOnWindowFocus: true,
    });
}

export function makeDetail<T, const TKey extends readonly unknown[]>(
  optionsFactory: (id: string) => ReturnType<ReturnType<typeof makeDetailQueryOptions<T, TKey>>>,
) {
  return (id: string) => {
    const query = useQuery(optionsFactory(id));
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
