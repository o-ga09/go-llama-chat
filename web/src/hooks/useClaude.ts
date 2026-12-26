import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  answerAccess,
  type Claude,
  getClaude,
  listDelegations,
  loginClaude,
  saveWorkspaceFiles,
} from "../api/claude";
import type { Session } from "../api/sessions";
import { queryKeys } from "./queryKeys";

const POLL_INTERVAL_MS = 1000;

/** ダウンロードやブラウザでの認証は画面の外で進むため、その間だけ状況を確かめ続ける。 */
const isWaiting = (claude: Claude | undefined) =>
  claude?.environment.state === "preparing" || !!claude?.account.pending;

export function useClaude() {
  return useQuery({
    queryKey: queryKeys.claude,
    queryFn: getClaude,
    refetchInterval: ({ state }) => (isWaiting(state.data) ? POLL_INTERVAL_MS : false),
  });
}

/** 状況を変えるAPIはどれも変更後の全体を返すため、操作を受け取って1つにまとめる。 */
export function useUpdateClaude() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (update: () => Promise<Claude>) => update(),
    onSuccess: (claude) => queryClient.setQueryData(queryKeys.claude, claude),
  });
}

export function useLoginClaude() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: loginClaude,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.claude }),
  });
}

export function useAnswerAccess() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ id, ...answer }: { id: string; allow: boolean; remember: boolean }) =>
      answerAccess(id, answer),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.claude }),
  });
}

type SaveInput = { sessionId: string; messageId: string; paths: string[] };

export function useSaveFiles() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ sessionId, messageId, paths }: SaveInput) =>
      saveWorkspaceFiles(sessionId, messageId, paths),
    onSuccess: (saved, { sessionId }) =>
      queryClient.setQueryData<Session>(
        queryKeys.session(sessionId),
        (session) =>
          session && {
            ...session,
            messages: session.messages.map((m) => (m.id === saved.id ? saved : m)),
          },
      ),
  });
}

export function useDelegationLog() {
  return useQuery({ queryKey: queryKeys.delegations, queryFn: listDelegations, staleTime: 0 });
}
