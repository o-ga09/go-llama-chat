import { generateId } from "@assistant-ui/react";
import { useMutation, useMutationState, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef } from "react";
import { streamChat } from "../api/chat";
import type { Attachment, Message, Session } from "../api/sessions";
import { queryKeys } from "./queryKeys";

type SendMessageInput = { sessionId: string; text: string; attachments: Attachment[] };

const mutationKey = ["sendMessage"];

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

/** 発言を送り、届いた応答をセッションのキャッシュへ逐次反映する。 */
export function useSendMessage() {
  const queryClient = useQueryClient();
  const controllers = useRef(new Map<string, AbortController>());

  const { mutateAsync, error, variables } = useMutation({
    mutationKey,
    mutationFn: async ({ sessionId, text, attachments }: SendMessageInput) => {
      const queryKey = queryKeys.session(sessionId);
      const updateMessages = (update: (messages: Message[]) => Message[]) =>
        queryClient.setQueryData<Session>(
          queryKey,
          (session) => session && { ...session, messages: update(session.messages) },
        );

      const controller = new AbortController();
      controllers.current.set(sessionId, controller);
      const reply = newMessage("assistant", "");
      await queryClient.cancelQueries({ queryKey });
      updateMessages((messages) => [...messages, newMessage("user", text, attachments), reply]);

      try {
        const { signal } = controller;
        const deltas = await streamChat({ sessionId, text, attachments, signal });
        // 最初の発言でタイトルが決まるため、応答の完了を待たずに一覧へ反映する。
        void queryClient.invalidateQueries({ queryKey: queryKeys.sessionList });
        for await (const delta of deltas) {
          updateMessages((messages) =>
            messages.map((m) => (m.id === reply.id ? { ...m, content: m.content + delta } : m)),
          );
        }
        await queryClient.invalidateQueries({ queryKey });
      } catch (error) {
        updateMessages((messages) => messages.filter((m) => m.id !== reply.id || m.content !== ""));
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
    select: (mutation) => (mutation.state.variables as SendMessageInput).sessionId,
  });

  const cancel = useCallback(
    (sessionId: string) => controllers.current.get(sessionId)?.abort(),
    [],
  );

  return {
    send: mutateAsync,
    cancel,
    runningSessionIds,
    error,
    failedSessionId: error ? variables?.sessionId : undefined,
  };
}
