import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import {
  answerAccess,
  type Claude,
  getClaude,
  importRepository,
  isReady,
  listCommands,
  listDelegations,
  listRepositories,
  loginClaude,
  saveWorkspaceFiles,
  warmClaude,
} from "../api/claude";
import type { CodeRepository, Message, Session } from "../api/sessions";
import { queryKeys } from "./queryKeys";

const POLL_INTERVAL_MS = 1000;
const COMMANDS_POLL_INTERVAL_MS = 2000;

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

type CommandsInput = {
  /** 「/」から始まる入力をしていること。 */
  typing: boolean;
  /** 宛先がClaudeであること。まだ一覧がなければ、作業環境を起動して確かめる。 */
  toClaude: boolean;
  sessionId: string | undefined;
  repository: CodeRepository | undefined;
};

/** 使えるスラッシュコマンド。Claudeの準備ができていなければundefinedを返す。 */
export function useCommands({ typing, toClaude, sessionId, repository }: CommandsInput) {
  const { data: claude } = useClaude();
  const enabled = typing && !!claude && isReady(claude);
  const { data } = useQuery({
    queryKey: queryKeys.commands(repository?.path, repository?.github),
    queryFn: () => listCommands(repository),
    enabled,
    refetchInterval: ({ state }) =>
      toClaude && state.data?.ready === false ? COMMANDS_POLL_INTERVAL_MS : false,
  });
  const unknown = enabled && toClaude && data?.ready === false;
  useEffect(() => {
    if (unknown) warmClaude({ sessionId, repository }).catch(() => {}); // 送信したときにも起動する
  }, [unknown, sessionId, repository]);
  return enabled ? data : undefined;
}

type NewChatInput = {
  /** まだ始まっていない、Claude宛ての会話を開いていること。 */
  active: boolean;
  /** 「新しいチャット」を押すたびに変わる値。ページを開いただけなら0。 */
  requests: number;
};

/**
 * 新しい会話を開いた時点で、作業環境を起動しておく。
 * ページを開いただけなら、続きを話すかもしれないので、ほかの会話の作業環境を残す。
 */
export function useWarmNewChat({ active, requests }: NewChatInput) {
  const { data: claude } = useClaude();
  const enabled = active && !!claude && isReady(claude);
  useEffect(() => {
    if (enabled) warmClaude({ keepCurrent: requests === 0 }).catch(() => {}); // 送信したときにも起動する
  }, [enabled, requests]);
}

export function useDelegationLog() {
  return useQuery({ queryKey: queryKeys.delegations, queryFn: listDelegations, staleTime: 0 });
}
