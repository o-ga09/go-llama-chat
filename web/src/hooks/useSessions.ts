import { skipToken, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createSession,
  getModel,
  getSession,
  listSessions,
  setSessionPinned,
} from "../api/sessions";
import { queryKeys } from "./queryKeys";

export function useModel() {
  return useQuery({ queryKey: queryKeys.model, queryFn: getModel, staleTime: Infinity });
}

/** 手元のモデルがなく、すべての発言にClaudeが答えるか。 */
export const useClaudeOnly = () => useModel().data?.name === "";

export function useSessionList() {
  return useQuery({ queryKey: queryKeys.sessionList, queryFn: listSessions });
}

/**
 * 会話の本文を取得する。
 * 応答の受信中はキャッシュに差分を直接書き込むため、enabledをfalseにして再取得による上書きを防ぐ。
 */
export function useSession(id: string | undefined, enabled: boolean) {
  return useQuery({
    queryKey: queryKeys.session(id ?? ""),
    queryFn: id ? () => getSession(id) : skipToken,
    enabled,
    // 停止直後はサーバーの保存が終わっていないことがあるため、受信済みの内容をしばらく優先する。
    staleTime: 5_000,
  });
}

export function useCreateSession() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: createSession,
    onSuccess: (session) => queryClient.setQueryData(queryKeys.session(session.id), session),
  });
}

export function usePinSession() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ id, pinned }: { id: string; pinned: boolean }) => setSessionPinned(id, pinned),
    onSettled: () => queryClient.invalidateQueries({ queryKey: queryKeys.sessionList }),
  });
}
