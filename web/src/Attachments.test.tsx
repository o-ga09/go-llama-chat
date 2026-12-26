import { createEvent, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw/http";
import { describe, expect, it } from "vitest";
import { MAX_ATTACHMENT_BYTES } from "./api/attachments";
import type { Attachment } from "./api/sessions";
import { App } from "./App";
import { FakeApi, sessionOf } from "./mocks/fakeApi";
import { readyClaude } from "./mocks/fakeClaude";
import { server } from "./test/server";

const png = new File(["png"], "猫.png", { type: "image/png" });
const mp4 = new File(["mp4"], "散歩.mp4", { type: "video/mp4" });
const pdf = new File(["%PDF"], "資料.pdf", { type: "application/pdf" });

/** 添付を送ってもClaudeを提案しない設定。 */
function localOnly() {
  const claude = readyClaude();
  claude.settings.suggest = false;
  return claude;
}

async function renderApp(attachments: Attachment[] = []) {
  const session = sessionOf("s1", "過去の会話", ["前の発言"]);
  session.messages[0]!.attachments = attachments;
  const api = new FakeApi({ sessions: [session], claude: localOnly() });
  server.use(...api.handlers);
  render(<App />);
  await screen.findByText("過去の会話");
  return api;
}

const main = () => within(screen.getByRole("main"));
const composer = () => screen.getByRole("textbox", { name: "メッセージ" });
/** 送信前の添付の一覧。 */
const drafts = async () =>
  within(await screen.findByRole("list", { name: "送信する添付ファイル" }));
const sendByKeyboard = () => userEvent.keyboard("{Control>}{Enter}{/Control}");

const dataTransfer = (...files: File[]) => ({ files, types: ["Files"] });
const drop = (...files: File[]) =>
  fireEvent.drop(composer(), { dataTransfer: dataTransfer(...files) });

describe("添付ファイル", () => {
  it("ファイルを選んで送ると、本文と一緒に会話へ表示される", async () => {
    const api = await renderApp();

    await userEvent.click(screen.getByRole("button", { name: "ファイルを添付" }));
    await userEvent.upload(document.querySelector<HTMLInputElement>("input[type=file]")!, [
      png,
      pdf,
    ]);
    expect((await drafts()).getByRole("img", { name: "猫.png" })).toBeVisible();
    expect((await drafts()).getByText("資料.pdf")).toBeVisible();
    expect(screen.getByText(/モデルに伝わるのはファイル名だけ/)).toBeVisible();

    await userEvent.type(composer(), "これは？");
    await sendByKeyboard();
    await waitFor(() => expect(api.reply).toBeDefined());
    // サーバーが発言を保存するまでは取得できないため、手元のファイルを表示する。
    expect(main().getByRole("img", { name: "猫.png" })).toHaveAttribute("src", "blob:test");
    api.reply!.finish();

    const session = api.sessions[0]!;
    const sent = session.messages[0]!;
    expect(sent.content).toBe("これは？");
    expect(sent.attachments).toEqual([
      { id: expect.any(String), name: "猫.png", mediaType: "image/png" },
      { id: expect.any(String), name: "資料.pdf", mediaType: "application/pdf" },
    ]);
    const url = (i: number) =>
      `/api/sessions/${session.id}/attachments/${sent.attachments![i]!.id}`;
    await waitFor(() =>
      expect(main().getByRole("img", { name: "猫.png" })).toHaveAttribute("src", url(0)),
    );
    expect(main().getByRole("link", { name: /資料\.pdf/ })).toHaveAttribute("href", url(1));
    expect(main().getByText("これは？", { ignore: "h1" })).toBeVisible();
    expect(screen.queryByRole("list", { name: "送信する添付ファイル" })).not.toBeInTheDocument();
  });

  it("入力欄にドラッグすると案内を出し、ドロップで添付する", async () => {
    await renderApp();
    // 案内はCSSで出し分けるため、その条件の属性を確かめる。
    const guiding = () =>
      screen.getByText("ここにドロップして添付").closest("[data-dragging]") !== null;
    expect(guiding()).toBe(false);

    fireEvent.dragEnter(composer(), { dataTransfer: dataTransfer(png) });
    expect(guiding()).toBe(true);
    drop(png, mp4);

    expect((await drafts()).getByRole("img", { name: "猫.png" })).toBeVisible();
    expect((await drafts()).getByLabelText("散歩.mp4")).toHaveProperty("tagName", "VIDEO");
    expect(guiding()).toBe(false);
  });

  it.each(["main", "complementary"])(
    "入力欄の外（%s）では、添付もブラウザでの表示もさせない",
    async (role) => {
      await renderApp();
      const outside = screen.getByRole(role);
      const transfer = { ...dataTransfer(png), dropEffect: "copy" };

      fireEvent.dragEnter(outside, { dataTransfer: transfer });
      const over = createEvent.dragOver(outside, { dataTransfer: transfer });
      fireEvent(outside, over);

      expect(screen.getByText("ここにドロップして添付").closest("[data-dragging]")).toBeNull();
      expect(over.defaultPrevented).toBe(true);
      expect(transfer.dropEffect).toBe("none"); // この状態で離すと、dropは起きない
    },
  );

  it("入力欄の上では、ドロップを受け付ける", async () => {
    await renderApp();
    const transfer = { ...dataTransfer(png), dropEffect: "copy" };
    fireEvent.dragOver(composer(), { dataTransfer: transfer });
    expect(transfer.dropEffect).toBe("copy");
  });

  it("入力欄に貼り付けた画像を添付する", async () => {
    await renderApp();
    fireEvent.paste(composer(), { clipboardData: { files: [png] } });
    expect((await drafts()).getByRole("img", { name: "猫.png" })).toBeVisible();
  });

  it("送信前に取り消せる", async () => {
    await renderApp();
    drop(png, pdf);
    await userEvent.click(await screen.findByRole("button", { name: "猫.pngを取り消す" }));
    await waitFor(() => expect(screen.queryByAltText("猫.png")).not.toBeInTheDocument());
    expect((await drafts()).getByText("資料.pdf")).toBeVisible();
  });

  it("本文がなくても、添付だけで送れる", async () => {
    const api = await renderApp();
    drop(pdf);
    (await drafts()).getByText("資料.pdf");

    await userEvent.click(screen.getByRole("button", { name: "送信" }));

    await waitFor(() => expect(api.sessions[0]!.title).toBe("資料.pdf"));
    expect(await main().findByRole("link", { name: /資料\.pdf/ })).toBeVisible();
  });

  it("保存済みの添付を、種類に合わせて表示する", async () => {
    await renderApp([
      { id: "a.png", name: "猫.png", mediaType: "image/png" },
      { id: "b.mp4", name: "散歩.mp4", mediaType: "video/mp4" },
      { id: "c.mp3", name: "音声.mp3", mediaType: "audio/mpeg" },
      { id: "d.pdf", name: "資料.pdf", mediaType: "application/pdf" },
      { id: "e.zip", name: "一式.zip", mediaType: "application/zip" },
    ]);
    await userEvent.click(screen.getByRole("button", { name: /過去の会話/ }));

    const image = await main().findByRole("img", { name: "猫.png" });
    expect(image).toHaveAttribute("src", "/api/sessions/s1/attachments/a.png");
    expect(main().getByLabelText("散歩.mp4")).toHaveProperty("tagName", "VIDEO");
    expect(main().getByLabelText("音声.mp3")).toHaveProperty("tagName", "AUDIO");
    expect(main().getByRole("link", { name: "資料.pdf PDF" })).toBeVisible();
    expect(main().getByRole("link", { name: "一式.zip ZIP" })).toBeVisible();

    // HEICなど、ブラウザが表示できない形式。
    fireEvent.error(image);
    expect(await main().findByRole("link", { name: "猫.png PNG" })).toBeVisible();
  });

  it("大きすぎるファイルは、理由を示して添付しない", async () => {
    await renderApp();
    const huge = new File(["x"], "長編.mp4", { type: "video/mp4" });
    Object.defineProperty(huge, "size", { value: MAX_ATTACHMENT_BYTES + 1 });

    drop(huge, png);

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "「長編.mp4」は200MBを超えているため添付できません",
    );
    expect((await drafts()).getAllByRole("listitem")).toHaveLength(1);
  });

  it.each([
    ["新しい会話", 2],
    ["保存済みの会話", 1],
  ])("%sでアップロードに失敗したら、理由を示して下書きと添付を戻す", async (target, sessions) => {
    const api = await renderApp();
    if (target === "保存済みの会話") {
      await userEvent.click(screen.getByRole("button", { name: /過去の会話/ }));
      await screen.findByText("前の発言");
    }
    server.use(
      http.post("/api/sessions/:id/attachments", () =>
        HttpResponse.json({ error: "disk full" }, { status: 500 }),
      ),
    );
    drop(png);
    (await drafts()).getByRole("img", { name: "猫.png" });
    await userEvent.type(composer(), "これは？");
    await sendByKeyboard();

    expect(await screen.findByRole("alert")).toHaveTextContent("disk full");
    await waitFor(() => expect(composer()).toHaveValue("これは？"));
    expect((await drafts()).getByRole("img", { name: "猫.png" })).toBeVisible();
    expect(api.reply).toBeUndefined();

    server.resetHandlers();
    server.use(...api.handlers);
    await userEvent.click(screen.getByRole("button", { name: "送信" }));
    await waitFor(() => expect(api.sessions[0]!.messages.at(-1)!.attachments).toHaveLength(1));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(api.sessions).toHaveLength(sessions); // 再送しても、空の会話を増やさない
  });
});
