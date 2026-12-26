import {
  type AppendMessage,
  MessageNotSentError,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import { useState } from "react";
import type { Message } from "../api/sessions";
import { useSendMessage } from "./useSendMessage";
import { useCreateSession, useSession } from "./useSessions";

const NO_MESSAGES: Message[] = [];

const toThreadMessage = ({ id, role, content, createdAt }: Message): ThreadMessageLike => ({
  id,
  role,
  content,
  createdAt: new Date(createdAt),
});

const textOf = (message: AppendMessage) =>
  message.content.map((part) => (part.type === "text" ? part.text : "")).join("");

/** TanStack Queryのキャッシュを正本として、assistant-uiのランタイムにつなぐ。 */
export function useChatRuntime() {
  // undefinedは、まだ保存されていない新しい会話を表す。
  const [sessionId, setSessionId] = useState<string>();
  const createSession = useCreateSession();
  const sendMessage = useSendMessage();
  const isRunning = sessionId !== undefined && sendMessage.runningSessionIds.includes(sessionId);
  const session = useSession(sessionId, !isRunning);

  const ensureSession = async () => {
    if (sessionId) return sessionId;
    try {
      const created = await createSession.mutateAsync();
      setSessionId(created.id);
      return created.id;
    } catch (cause) {
      // 入力欄に下書きを戻させる。
      throw Object.assign(new MessageNotSentError("会話を作成できませんでした"), { cause });
    }
  };

  const runtime = useExternalStoreRuntime({
    messages: session.data?.messages ?? NO_MESSAGES,
    convertMessage: toThreadMessage,
    isRunning,
    isLoading: session.isLoading,
    onNew: async (message) => {
      const id = await ensureSession();
      await sendMessage.send({ sessionId: id, text: textOf(message) }).catch(() => {}); // 失敗はerrorとして表示する
    },
    onCancel: async () => {
      if (sessionId) sendMessage.cancel(sessionId);
    },
    adapters: { threadList: { threadId: sessionId } },
  });

  const sendError = sendMessage.failedSessionId === sessionId ? sendMessage.error : null;
  const error = (sessionId ? null : createSession.error) ?? session.error ?? sendError;

  return { runtime, sessionId, selectSession: setSessionId, error };
}
