import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  answerAccess,
  type Claude,
  getClaude,
  importRepository,
  listDelegations,
  listRepositories,
  loginClaude,
  saveWorkspaceFiles,
} from "../api/claude";
import type { Message, Session } from "../api/sessions";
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

type AccessAnswer = { sessionId: string; id: string; allow: boolean; remember: boolean };

export function useAnswerAccess() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ sessionId, id, ...answer }: AccessAnswer) => answerAccess(sessionId, id, answer),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.claude }),
  });
}

/** 発言を変えるAPIは更新後の発言を返すため、キャッシュの同じ発言と置き換える。 */
function useUpdateMessage<Input extends { sessionId: string }>(
  mutationFn: (input: Input) => Promise<Message>,
) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn,
    onSuccess: (updated, { sessionId }) =>
      queryClient.setQueryData<Session>(
        queryKeys.session(sessionId),
        (session) =>
          session && {
            ...session,
            messages: session.messages.map((m) => (m.id === updated.id ? updated : m)),
          },
      ),
  });
}

type MessageInput = { sessionId: string; messageId: string };

export const useSaveFiles = () =>
  useUpdateMessage(({ sessionId, messageId, paths }: MessageInput & { paths: string[] }) =>
    saveWorkspaceFiles(sessionId, messageId, paths),
  );

export const useImportRepository = () =>
  useUpdateMessage(({ sessionId, messageId }: MessageInput) =>
    importRepository(sessionId, messageId),
  );

export function useRepositories() {
  return useQuery({ queryKey: queryKeys.repositories, queryFn: listRepositories });
}

export function useDelegationLog() {
  return useQuery({ queryKey: queryKeys.delegations, queryFn: listDelegations, staleTime: 0 });
}
