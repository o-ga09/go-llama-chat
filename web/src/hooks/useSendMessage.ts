import { generateId } from "@assistant-ui/react";
import { useMutation, useMutationState, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef } from "react";
import {
  type ChatTarget,
  type DelegationAnswer,
  type ReplyStream,
  stopDelegation,
  streamChat,
  streamDelegation,
  streamProgress,
} from "../api/chat";
import { ApiError } from "../api/client";
import {
  type Attachment,
  type CodeRepository,
  isWorking,
  type Message,
  type Session,
} from "../api/sessions";
import { queryKeys } from "./queryKeys";

type ReplyInput = {
  sessionId: string;
  /** 応答が届く前の画面に反映する変更。 */
  prepare: (messages: Message[]) => Message[];
  /** prepareの後に、応答を書き込む発言のID。 */
  replyId: string;
  open: (signal: AbortSignal) => Promise<ReplyStream>;
};

type SendInput = {
  sessionId: string;
  target: ChatTarget;
  repository?: CodeRepository;
  text: string;
  attachments: Attachment[];
};

const mutationKey = ["reply"];

/** 作業の途中で接続が切れてから、つなぎ直すまでの時間。 */
const RECONNECT_MS = 2000;

const wait = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => {
      clearTimeout(timer);
      resolve();
    });
  });

const newMessage = (
  role: Message["role"],
  content: string,
  attachments?: Attachment[],
): Message => ({
  id: generateId(),
  role,
  content,
  attachments,
  createdAt: new Date().toISOString(),
});

/** 発言や提案への返事を送り、届いた応答をセッションのキャッシュへ逐次反映する。 */
export function useSendMessage() {
  const queryClient = useQueryClient();
  const controllers = useRef(new Map<string, AbortController>());

  const stop = useMutation({ mutationFn: stopDelegation });
  const { mutateAsync, error, variables } = useMutation({
    mutationKey,
    onMutate: () => stop.reset(), // 前の停止を、次の作業に持ち越さない
    mutationFn: async ({ sessionId, prepare, replyId, open }: ReplyInput) => {
      const queryKey = queryKeys.session(sessionId);
      const updateMessages = (update: (messages: Message[]) => Message[]) =>
        queryClient.setQueryData<Session>(
          queryKey,
          (session) => session && { ...session, messages: update(session.messages) },
        );
      // サーバーが発行したIDを受け取ったら、以後はそれを使う。
      let currentId = replyId;
      const updateReply = (update: (reply: Message) => Message) =>
        updateMessages((messages) => messages.map((m) => (m.id === currentId ? update(m) : m)));

      const controller = new AbortController();
      controllers.current.set(sessionId, controller);
      await queryClient.cancelQueries({ queryKey });
      updateMessages(prepare);

      const currentReply = () =>
        queryClient.getQueryData<Session>(queryKey)?.messages.find((m) => m.id === currentId);
      const receive = async (openStream: ReplyInput["open"]) => {
        const updates = await openStream(controller.signal);
        // 最初の発言でタイトルが決まるため、応答の完了を待たずに一覧へ反映する。
        void queryClient.invalidateQueries({ queryKey: queryKeys.sessionList });
        for await (const update of updates) {
          if ("message" in update) {
            updateReply(() => update.message);
            currentId = update.message.id;
          } else {
            updateReply((m) => ({ ...m, content: m.content + update.delta }));
          }
        }
      };
      /** Claudeの作業は、接続が切れても続いている。つなぎ直して、終わるまで受け取る。 */
      const receiveAll = async () => {
        let openStream = open;
        for (;;) {
          try {
            return await receive(openStream);
          } catch (error) {
            const lost = !(error instanceof ApiError) && isWorking(currentReply()?.delegation);
            if (!lost || controller.signal.aborted) throw error;
          }
          await wait(RECONNECT_MS, controller.signal);
          openStream = (signal) => streamProgress(sessionId, currentId, signal);
        }
      };

      try {
        await receiveAll();
        await queryClient.invalidateQueries({ queryKey });
      } catch (error) {
        updateMessages((messages) =>
          messages.filter((m) => m.id !== currentId || m.content !== "" || m.delegation),
        );
        if (controller.signal.aborted) return; // 利用者による停止は失敗ではない
        await queryClient.invalidateQueries({ queryKey });
        throw error;
      } finally {
        controllers.current.delete(sessionId);
      }
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: queryKeys.sessionList }),
  });

  const runningSessionIds = useMutationState({
    filters: { mutationKey, status: "pending" },
    select: (mutation) => (mutation.state.variables as ReplyInput).sessionId,
  });

  const send = ({ sessionId, text, attachments, ...options }: SendInput) => {
    const reply = newMessage("assistant", "");
    return mutateAsync({
      sessionId,
      replyId: reply.id,
      prepare: (messages) => [...messages, newMessage("user", text, attachments), reply],
      open: (signal) => streamChat({ sessionId, text, attachments, signal, ...options }),
    });
  };

  const answerDelegation = (sessionId: string, messageId: string, answer: DelegationAnswer) =>
    mutateAsync({
      sessionId,
      replyId: messageId,
      prepare: (messages) =>
        messages.map((m) => {
          if (m.id !== messageId) return m;
          const { delegation, ...rest } = m;
          if (answer.action === "decline" || !delegation) return { ...rest, content: "" };
          return {
            ...rest,
            content: "",
            delegation: { ...delegation, status: "running", error: undefined },
          };
        }),
      open: (signal) => streamDelegation({ sessionId, messageId, answer, signal }),
    });

  /** 画面を開き直したときに、進んでいる作業の続きを受け取る。 */
  const follow = useCallback(
    async (sessionId: string, messageId: string) => {
      if (controllers.current.has(sessionId)) return;
      await mutateAsync({
        sessionId,
        replyId: messageId,
        prepare: (messages) => messages,
        open: (signal) => streamProgress(sessionId, messageId, signal),
      });
    },
    [mutateAsync],
  );

  const cancel = (sessionId: string) => {
    const session = queryClient.getQueryData<Session>(queryKeys.session(sessionId));
    const working = isWorking(session?.messages.at(-1)?.delegation);
    // 誰が答えるかがまだ届いていないこともあるので、どちらの場合もサーバーに伝える。
    stop.mutate(sessionId);
    // 作業中なら、止まった結果が届くまで受け取り続ける。
    if (!working) controllers.current.get(sessionId)?.abort();
  };

  const isRunning = (sessionId: string) => runningSessionIds.includes(sessionId);

  return {
    send,
    answerDelegation,
    follow,
    cancel,
    isRunning,
    isStopping: (sessionId: string) =>
      isRunning(sessionId) && stop.variables === sessionId && !stop.isError,
    errorOf: (sessionId: string | undefined) =>
      (variables?.sessionId === sessionId ? error : null) ??
      (stop.variables === sessionId ? stop.error : null),
  };
}
