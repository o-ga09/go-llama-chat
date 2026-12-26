import { describe, expect, it, vi } from "vitest";
import { streamChat } from "./chat";
import { ApiError } from "./client";

const encoder = new TextEncoder();

function respondWith(chunks: Uint8Array[], init?: ResponseInit) {
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(chunk);
      controller.close();
    },
  });
  return vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(body, init));
}

async function collect(stream: AsyncIterable<string>) {
  const deltas: string[] = [];
  for await (const delta of stream) deltas.push(delta);
  return deltas;
}

const input = { sessionId: "s1", text: "やあ", signal: new AbortController().signal };

const sse =
  'data: {"type":"start"}\n\ndata: {"type":"text-start","id":"text"}\n\n' +
  'data: {"type":"text-delta","id":"text","delta":"こん"}\n\n' +
  'data: {"type":"text-delta","id":"text","delta":"にちは\\n"}\n\n' +
  'data: {"type":"text-end","id":"text"}\n\ndata: {"type":"finish"}\n\ndata: [DONE]\n\n';

describe("streamChat", () => {
  it("AI SDK形式のリクエストを送り、テキストの差分だけを順に返す", async () => {
    const fetch = respondWith([encoder.encode(sse)]);

    expect(await collect(await streamChat(input))).toEqual(["こん", "にちは\n"]);

    const [url, init] = fetch.mock.calls[0]!;
    expect(url).toBe("/api/chat");
    expect(JSON.parse(init!.body as string)).toEqual({
      id: "s1",
      messages: [{ role: "user", parts: [{ type: "text", text: "やあ" }] }],
    });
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
    respondWith([encoder.encode('{"error":"session not found"}')], { status: 404 });
    await expect(streamChat(input)).rejects.toEqual(new ApiError(404, "session not found"));
  });
});
