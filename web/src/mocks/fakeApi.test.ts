import { describe, expect, it, vi } from "vitest";
import { attachmentUrl, uploadAttachment } from "../api/attachments";
import { streamChat } from "../api/chat";
import { createSession, getSession, listSessions } from "../api/sessions";
import { server } from "../test/server";
import { autoReply } from "./autoReply";
import { FakeApi, sessionOf } from "./fakeApi";

function start(api: FakeApi) {
  server.use(...api.handlers);
  return api;
}

async function chat(sessionId: string, text: string, signal = new AbortController().signal) {
  let reply = "";
  const updates = await streamChat({ sessionId, target: "auto", text, attachments: [], signal });
  for await (const update of updates) if ("delta" in update) reply += update.delta;
  return reply;
}

const contents = async (id: string) => (await getSession(id)).messages.map((m) => m.content);

describe("FakeApi", () => {
  it("自動応答は、発言を引用した返答を流して履歴に残す", async () => {
    start(new FakeApi({ onChat: autoReply }));
    const { id } = await createSession();

    const reply = await chat(id, "一行目\n二行目");

    expect(reply).toContain("> 一行目\n> 二行目");
    expect(await contents(id)).toEqual(["一行目\n二行目", reply]);
  });

  it("同時に進む2つの会話の応答が混ざらない", async () => {
    start(new FakeApi({ sessions: [sessionOf("a", "A"), sessionOf("b", "B")], onChat: autoReply }));

    const [a, b] = await Promise.all([chat("a", "りんご"), chat("b", "みかん")]);

    expect(a).toContain("りんご");
    expect(a).not.toContain("みかん");
    expect(await contents("a")).toEqual(["りんご", a]);
    expect(await contents("b")).toEqual(["みかん", b]);
  });

  it("途中で停止すると、届いた分だけが履歴に残る", async () => {
    const api = start(new FakeApi({ sessions: [sessionOf("s1", "会話")] }));
    const controller = new AbortController();
    const deltas = await streamChat({
      sessionId: "s1",
      target: "auto",
      text: "やあ",
      attachments: [],
      signal: controller.signal,
    });
    api.reply!.delta("途中");
    await deltas.next();

    controller.abort();
    await expect(deltas.next()).rejects.toThrow();

    await vi.waitFor(async () => expect(await contents("s1")).toEqual(["やあ", "途中"]));
    expect(api.reply!.closed).toBe(true);
  });

  it("タイトルは最初の発言の1行目で決まり、続きを送っても変わらない", async () => {
    start(new FakeApi({ onChat: autoReply }));
    const { id } = await createSession();
    await chat(id, "最初\n補足");
    await chat(id, "続き");
    expect((await getSession(id)).title).toBe("最初");
  });

  it("同時にアップロードしたファイルを取り違えない", async () => {
    start(new FakeApi({ sessions: [sessionOf("s1", "会話")] }));
    const files = ["一", "二"].map((text) => new File([text], `${text}.txt`));

    const uploaded = await Promise.all(files.map((file) => uploadAttachment("s1", file)));

    const texts = uploaded.map(async ({ id }) => (await fetch(attachmentUrl("s1", id))).text());
    expect(await Promise.all(texts)).toEqual(["一", "二"]);
  });

  it("一覧は更新の新しい順に並ぶ", async () => {
    const old = { updatedAt: "2026-01-01T00:00:00.000Z" };
    const recent = { updatedAt: "2026-02-01T00:00:00.000Z" };
    start(
      new FakeApi({
        sessions: [sessionOf("old", "古い", [], old), sessionOf("recent", "新しい", [], recent)],
        onChat: autoReply,
      }),
    );
    expect((await listSessions()).map((s) => s.id)).toEqual(["recent", "old"]);

    await chat("old", "やあ");

    expect((await listSessions()).map((s) => s.id)).toEqual(["old", "recent"]);
  });
});
