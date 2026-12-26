import { attachmentUrl } from "./attachments";
import { jsonBody, request } from "./client";
import type { Attachment } from "./sessions";

export type ChatInput = {
  sessionId: string;
  text: string;
  /** アップロード済みの添付。 */
  attachments: Attachment[];
  signal: AbortSignal;
};

/** AI SDKのUI Message Stream Protocolのうち、このアプリが受け取るイベント。 */
type StreamEvent =
  | { type: "start" | "text-start" | "text-end" | "finish" }
  | { type: "text-delta"; delta: string }
  | { type: "error"; errorText: string };

/**
 * 発言を送り、応答テキストの差分を順に返す。
 * サーバーが発言を受け付けた時点で解決し、受け付けられなければ ApiError で失敗する。
 */
export async function streamChat({
  sessionId,
  text,
  attachments,
  signal,
}: ChatInput): Promise<AsyncGenerator<string>> {
  const files = attachments.map(({ id, name, mediaType }) => ({
    type: "file",
    mediaType,
    filename: name,
    url: attachmentUrl(sessionId, id),
  }));
  const response = await request("/api/chat", {
    ...jsonBody("POST", {
      id: sessionId,
      messages: [{ role: "user", parts: [...files, ...(text ? [{ type: "text", text }] : [])] }],
    }),
    signal,
  });
  return readTextDeltas(response.body!);
}

async function* readTextDeltas(body: ReadableStream<Uint8Array>): AsyncGenerator<string> {
  for await (const data of readServerSentEvents(body)) {
    if (data === "[DONE]") return;
    const event = JSON.parse(data) as StreamEvent;
    if (event.type === "error") throw new Error(event.errorText);
    if (event.type === "text-delta") yield event.delta;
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
