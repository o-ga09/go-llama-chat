import { http, HttpResponse } from "msw/http";
import { describe, expect, it } from "vitest";
import { server } from "../test/server";
import { type ReplyStream, streamChat } from "./chat";
import { ApiError } from "./client";

const encoder = new TextEncoder();

/** 渡したチャンクを順に返す。受け取ったリクエスト本文は requests に記録する。 */
function respondWith(chunks: Uint8Array[]) {
  const requests: unknown[] = [];
  server.use(
    http.post("/api/chat", async ({ request }) => {
      requests.push(await request.json());
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          for (const chunk of chunks) controller.enqueue(chunk);
          controller.close();
        },
      });
      return new HttpResponse(body, { headers: { "Content-Type": "text/event-stream" } });
    }),
  );
  return requests;
}

async function collect(stream: ReplyStream) {
  const deltas: string[] = [];
  for await (const update of stream) if ("delta" in update) deltas.push(update.delta);
  return deltas;
}

const input = {
  sessionId: "s1",
  target: "auto" as const,
  text: "やあ",
  attachments: [],
  signal: new AbortController().signal,
};

const sse =
  'data: {"type":"start"}\n\ndata: {"type":"text-start","id":"text"}\n\n' +
  'data: {"type":"text-delta","id":"text","delta":"こん"}\n\n' +
  'data: {"type":"text-delta","id":"text","delta":"にちは\\n"}\n\n' +
  'data: {"type":"text-end","id":"text"}\n\ndata: {"type":"finish"}\n\ndata: [DONE]\n\n';

describe("streamChat", () => {
  it("AI SDK形式のリクエストを送り、テキストの差分だけを順に返す", async () => {
    const requests = respondWith([encoder.encode(sse)]);

    expect(await collect(await streamChat(input))).toEqual(["こん", "にちは\n"]);

    expect(requests).toEqual([
      {
        id: "s1",
        target: "auto",
        messages: [{ role: "user", parts: [{ type: "text", text: "やあ" }] }],
      },
    ]);
  });

  it("添付はfileパートとして、本文より前に送る", async () => {
    const requests = respondWith([encoder.encode(sse)]);
    const attachments = [{ id: "0a.png", name: "猫.png", mediaType: "image/png" }];

    await collect(await streamChat({ ...input, attachments }));
    await collect(await streamChat({ ...input, attachments, text: "" }));

    const file = {
      type: "file",
      mediaType: "image/png",
      filename: "猫.png",
      url: "/api/sessions/s1/attachments/0a.png",
    };
    expect(requests).toEqual([
      {
        id: "s1",
        target: "auto",
        messages: [{ role: "user", parts: [file, { type: "text", text: "やあ" }] }],
      },
      { id: "s1", target: "auto", messages: [{ role: "user", parts: [file] }] },
    ]);
  });

  it("イベントやマルチバイト文字の途中でチャンクが分かれても復元する", async () => {
    respondWith(Array.from(encoder.encode(sse), (byte) => Uint8Array.of(byte)));
    expect(await collect(await streamChat(input))).toEqual(["こん", "にちは\n"]);
  });

  it("errorイベントを受け取ったらそのメッセージで失敗する", async () => {
    respondWith([
      encoder.encode('data: {"type":"error","errorText":"生成に失敗"}\n\ndata: [DONE]\n\n'),
    ]);
    await expect(collect(await streamChat(input))).rejects.toThrow("生成に失敗");
  });

  it("[DONE]より前に接続が切れたら失敗として扱う", async () => {
    respondWith([encoder.encode('data: {"type":"text-delta","id":"text","delta":"途中"}\n\n')]);
    await expect(collect(await streamChat(input))).rejects.toThrow("接続が途中で切れました");
  });

  it("受け付けられなかったらストリームを返さずApiErrorになる", async () => {
    server.use(
      http.post("/api/chat", () =>
        HttpResponse.json({ error: "session not found" }, { status: 404 }),
      ),
    );
    await expect(streamChat(input)).rejects.toEqual(new ApiError(404, "session not found"));
  });
});
