import type { FakeReply } from "./fakeApi";

const CHUNK_LENGTH = 6;
const CHUNK_INTERVAL_MS = 30;

/** 発言を引用した返答を、モデルが生成しているように少しずつ流す。 */
export async function autoReply(reply: FakeReply, prompt: string) {
  const quoted = prompt.trim().replaceAll("\n", "\n> ");
  const text = `**モックの応答です。** Goのサーバーには接続していません。\n\n> ${quoted}`;
  for (let i = 0; i < text.length; i += CHUNK_LENGTH) {
    await new Promise((resolve) => setTimeout(resolve, CHUNK_INTERVAL_MS));
    if (reply.closed) return;
    reply.delta(text.slice(i, i + CHUNK_LENGTH));
  }
  reply.finish();
}
