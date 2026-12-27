import {
  type AppendMessage,
  MessageNotSentError,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import { useCallback, useEffect, useRef, useState } from "react";
import { attachmentUrl } from "../api/attachments";
import type { ChatTarget, DelegationAnswer } from "../api/chat";
import { warmClaude } from "../api/claude";
import { type CodeRepository, isWorking, type Message } from "../api/sessions";
import { createAttachmentAdapter } from "../lib/attachmentAdapter";
import { useWarmNewChat } from "./useClaude";
import { useSendMessage } from "./useSendMessage";
import { useClaudeOnly, useCreateSession, useSession } from "./useSessions";
import { useUploadAttachments } from "./useUploadAttachments";

const NO_MESSAGES: Message[] = [];

const toThreadMessage = (
  sessionId: string,
  { id, role, content, createdAt, attachments, delegation }: Message,
): ThreadMessageLike => ({
  id,
  role,
  content,
  createdAt: new Date(createdAt),
  metadata: { custom: { delegation } },
  attachments: attachments?.map(({ id: attachmentId, name, mediaType, file }) => ({
    id: attachmentId,
    type: "file",
    name,
    contentType: mediaType,
    file,
    status: { type: "complete" },
    content: [{ type: "file", mimeType: mediaType, data: attachmentUrl(sessionId, attachmentId) }],
  })),
});

const textOf = (message: AppendMessage) =>
  message.content.map((part) => (part.type === "text" ? part.text : "")).join("");

const filesOf = (message: AppendMessage) =>
  (message.attachments ?? []).flatMap(({ file }) => file ?? []);

/** 送信前に失敗したときに投げると、入力欄に下書きと添付が戻る。 */
const notSent = (message: string) => (cause: unknown) => {
  throw Object.assign(new MessageNotSentError(message), { cause });
};

/** TanStack Queryのキャッシュを正本として、assistant-uiのランタイムにつなぐ。 */
export function useChatRuntime() {
  // undefinedは、まだ保存されていない新しい会話を表す。
  const [sessionId, setSessionId] = useState<string>();
  const createSession = useCreateSession();
  /** 作成したが、まだ発言を送れていない会話。 */
  const unsentSessionId = useRef<string>(undefined);
  const upload = useUploadAttachments();
  const sendMessage = useSendMessage();
  const [chosenTarget, setTarget] = useState<ChatTarget>("auto");
  const claudeOnly = useClaudeOnly();
  const target = claudeOnly ? "claude" : chosenTarget;
  const [chosenRepository, setChosenRepository] = useState<CodeRepository>();
  const [newChatRequests, setNewChatRequests] = useState(0);
  // リポジトリを選んだときは、prepareで起動している。
  useWarmNewChat({
    active: !sessionId && claudeOnly && !chosenRepository,
    requests: newChatRequests,
  });
  const [attachmentError, setAttachmentError] = useState<Error>();
  const [attachmentAdapter] = useState(() =>
    createAttachmentAdapter((reason) => setAttachmentError(new Error(reason))),
  );
  const isRunning = sessionId !== undefined && sendMessage.isRunning(sessionId);
  const session = useSession(sessionId, !isRunning);

  // 画面を閉じている間も、Claudeの作業は続いている。
  const { follow } = sendMessage;
  const lastMessage = session.data?.messages.at(-1);
  const workingId = isWorking(lastMessage?.delegation) ? lastMessage?.id : undefined;
  useEffect(() => {
    if (sessionId && workingId && !isRunning) follow(sessionId, workingId).catch(() => {}); // 失敗はerrorとして表示する
  }, [sessionId, workingId, isRunning, follow]);

  const ensureSession = async () => {
    if (sessionId) return sessionId;
    unsentSessionId.current ??= (
      await createSession.mutateAsync().catch(notSent("会話を作成できませんでした"))
    ).id;
    return unsentSessionId.current;
  };

  const uploadFiles = async (id: string, files: File[]) => {
    if (files.length === 0) return [];
    return upload.mutateAsync({ sessionId: id, files }).catch((cause: Error) => {
      setAttachmentError(cause);
      return notSent("ファイルを保存できませんでした")(cause);
    });
  };

  const selectSession = (id: string | undefined) => {
    setAttachmentError(undefined);
    setTarget("auto"); // 別の会話を、気づかないうちにClaudeへ送らないようにする
    setChosenRepository(undefined);
    setSessionId(id);
  };

  const startNewChat = () => {
    selectSession(undefined);
    setNewChatRequests((count) => count + 1);
  };

  // 関数が変わると全発言を変換し直すため、会話が変わるまで固定する。
  const convertMessage = useCallback(
    (message: Message) => toThreadMessage(sessionId ?? "", message),
    [sessionId],
  );

  const runtime = useExternalStoreRuntime({
    messages: session.data?.messages ?? NO_MESSAGES,
    convertMessage,
    isRunning,
    isSendDisabled: upload.isPending,
    isLoading: session.isLoading,
    onNew: async (message) => {
      setAttachmentError(undefined);
      const id = await ensureSession();
      const attachments = await uploadFiles(id, filesOf(message));
      // 会話を切り替えると入力欄が作り直されるため、下書きを戻す必要がなくなってから切り替える。
      unsentSessionId.current = undefined;
      setSessionId((current) => current ?? id);
      const text = textOf(message);
      await sendMessage
        .send({ sessionId: id, target, repository: chosenRepository, text, attachments })
        .catch(() => {}); // 失敗はerrorとして表示する
    },
    onCancel: async () => {
      if (sessionId) sendMessage.cancel(sessionId);
    },
    adapters: { threadList: { threadId: sessionId }, attachments: attachmentAdapter },
  });

  const error =
    attachmentError ??
    (sessionId ? null : createSession.error) ??
    session.error ??
    sendMessage.errorOf(sessionId);

  const answerDelegation = (messageId: string, answer: DelegationAnswer) => {
    if (sessionId) sendMessage.answerDelegation(sessionId, messageId, answer).catch(() => {}); // 失敗はerrorとして表示する
  };

  // 最初にClaudeに任せた後は、同じリポジトリを使い続ける。
  const repositoryFixed = !!session.data?.messages.some((m) => m.delegation?.model);
  const repository = repositoryFixed ? session.data?.repository : chosenRepository;

  /** 起動には数秒かかるため、Claudeを使うと分かった時点で始めておく。失敗しても、送信したときに起動する。 */
  const prepare = (nextTarget: ChatTarget, next: CodeRepository | undefined) => {
    setTarget(nextTarget);
    setChosenRepository(next);
    if (nextTarget === "claude") warmClaude({ sessionId, repository: next }).catch(() => {});
  };

  return {
    runtime,
    sessionId,
    selectSession,
    startNewChat,
    target,
    setTarget: (next: ChatTarget) => prepare(next, chosenRepository),
    repository,
    repositoryFixed,
    setRepository: (next: CodeRepository | undefined) => prepare(target, next),
    stopping: sessionId !== undefined && sendMessage.isStopping(sessionId),
    answerDelegation,
    error,
  };
}
