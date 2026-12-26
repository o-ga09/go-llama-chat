import { attachmentUrl } from "./attachments";
import { jsonBody, request } from "./client";
import type { Attachment, CodeRepository, Message } from "./sessions";

/** 応答する相手。autoなら、手元のモデルで答えるかをサーバーが判断する。 */
export type ChatTarget = "auto" | "claude";

export type ChatInput = {
  sessionId: string;
  target: ChatTarget;
  /** Claudeに扱わせるリポジトリ。会話で最初に指定したものだけが使われる。 */
  repository?: CodeRepository;
  text: string;
  /** アップロード済みの添付。 */
  attachments: Attachment[];
  signal: AbortSignal;
};

/** AI SDKのUI Message Stream Protocolのうち、このアプリが受け取るイベント。 */
type StreamEvent =
  | { type: "start" | "text-start" | "text-end" | "finish" }
  | { type: "text-delta"; delta: string }
  | { type: "data-message"; data: Message }
  | { type: "error"; errorText: string };

/** 応答の更新。deltaは本文の続きで、messageは発言全体を置き換える。 */
export type ReplyUpdate = { delta: string } | { message: Message };

export type ReplyStream = AsyncGenerator<ReplyUpdate>;

/**
 * 発言を送り、応答の更新を順に返す。
 * サーバーが発言を受け付けた時点で解決し、受け付けられなければ ApiError で失敗する。
 */
export async function streamChat({
  sessionId,
  target,
  repository,
  text,
  attachments,
  signal,
}: ChatInput): Promise<ReplyStream> {
  const files = attachments.map(({ id, name, mediaType }) => ({
    type: "file",
    mediaType,
    filename: name,
    url: attachmentUrl(sessionId, id),
  }));
  const response = await request("/api/chat", {
    ...jsonBody("POST", {
      id: sessionId,
      target,
      repository,
      messages: [{ role: "user", parts: [...files, ...(text ? [{ type: "text", text }] : [])] }],
    }),
    signal,
  });
  return readReply(response.body!);
}

/** 委任の提案への返事。startでは、送ってよい範囲を添える。 */
export type DelegationAnswer =
  | { action: "start"; attachments: string[]; history: boolean }
  | { action: "resume" | "decline" };

type AnswerInput = {
  sessionId: string;
  messageId: string;
  answer: DelegationAnswer;
  signal: AbortSignal;
};

/** 提案に返事をし、同じ発言の続きを受け取る。 */
export async function streamDelegation({
  sessionId,
  messageId,
  answer,
  signal,
}: AnswerInput): Promise<ReplyStream> {
  const path = `/api/sessions/${encodeURIComponent(sessionId)}/messages/${encodeURIComponent(messageId)}/delegation`;
  const response = await request(path, { ...jsonBody("POST", answer), signal });
  return readReply(response.body!);
}

/** 進んでいる作業の続きを受け取る。もう終わっていれば、結果だけが届く。 */
export async function streamProgress(
  sessionId: string,
  messageId: string,
  signal: AbortSignal,
): Promise<ReplyStream> {
  const path = `/api/sessions/${encodeURIComponent(sessionId)}/messages/${encodeURIComponent(messageId)}/stream`;
  const response = await request(path, { signal });
  return readReply(response.body!);
}

/** Claudeの作業を止める。接続を切っただけでは止まらない。 */
export const stopDelegation = (sessionId: string) =>
  request(`/api/sessions/${encodeURIComponent(sessionId)}/stop`, { method: "POST" });

async function* readReply(body: ReadableStream<Uint8Array>): ReplyStream {
  for await (const data of readServerSentEvents(body)) {
    if (data === "[DONE]") return;
    const event = JSON.parse(data) as StreamEvent;
    if (event.type === "error") throw new Error(event.errorText);
    if (event.type === "text-delta") yield { delta: event.delta };
    if (event.type === "data-message") yield { message: event.data };
  }
  throw new Error("接続が途中で切れました");
}

async function* readServerSentEvents(body: ReadableStream<Uint8Array>): AsyncGenerator<string> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return;
      buffer += decoder.decode(value, { stream: true });
      const events = buffer.split("\n\n");
      buffer = events.pop()!;
      for (const event of events) yield event.replace(/^data: /, "");
    }
  } finally {
    await reader.cancel().catch(() => {});
  }
}
