import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ExtensionKind,
  type ExtensionList,
  listExtensions,
  readExtension,
} from "../api/extensions";
import { queryKeys } from "./queryKeys";

/** ~/.claude は画面の外で変わるため、開くたびに読み直す。 */
export function useExtensions() {
  return useQuery({ queryKey: queryKeys.extensions, queryFn: listExtensions, staleTime: 0 });
}

/** 登録・変更・削除のAPIはどれも変更後の一覧を返すため、操作を受け取って1つにまとめる。 */
export function useUpdateExtensions() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (update: () => Promise<ExtensionList>) => update(),
    onSuccess: (list) => queryClient.setQueryData(queryKeys.extensions, list),
  });
}

export const useReadExtension = () =>
  useMutation({
    mutationFn: ({ kind, file }: { kind: ExtensionKind; file: File }) => readExtension(kind, file),
  });
