import { generateId } from "@assistant-ui/react";
import { useMutation, useMutationState, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef } from "react";
import {
  type ChatTarget,
  type DelegationAnswer,
  type ReplyStream,
  streamChat,
  streamDelegation,
} from "../api/chat";
import type { Attachment, CodeRepository, Message, Session } from "../api/sessions";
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

  const { mutateAsync, error, variables } = useMutation({
    mutationKey,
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

      try {
        const updates = await open(controller.signal);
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
        await queryClient.invalidateQueries({ queryKey });
      } catch (error) {
        updateMessages((messages) =>
          messages.filter((m) => m.id !== currentId || m.content !== "" || m.delegation),
        );
        if (controller.signal.aborted) {
          updateReply(stopped);
          return; // 利用者による停止は失敗ではない
        }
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

  const cancel = useCallback(
    (sessionId: string) => controllers.current.get(sessionId)?.abort(),
    [],
  );

  return {
    send,
    answerDelegation,
    cancel,
    runningSessionIds,
    error,
    failedSessionId: error ? variables?.sessionId : undefined,
  };
}

/** 停止した作業を、サーバーの保存を待たずに画面へ反映する。 */
function stopped(message: Message): Message {
  const { delegation } = message;
  if (!delegation) return message;
  return {
    ...message,
    delegation: {
      ...delegation,
      status: "stopped",
      access: undefined,
      steps: delegation.steps?.map((step) =>
        step.status === "running" ? { ...step, status: "failed" } : step,
      ),
    },
  };
}
