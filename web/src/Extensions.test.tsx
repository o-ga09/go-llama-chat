import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw/http";
import { describe, expect, it } from "vitest";
import { App } from "./App";
import { FakeApi } from "./mocks/fakeApi";
import { sampleExtensions } from "./mocks/fakeExtensions";
import { server } from "./test/server";

async function openExtensions(extensions = sampleExtensions()) {
  const api = new FakeApi({ extensions });
  server.use(...api.handlers);
  render(<App />);
  await userEvent.click(await screen.findByRole("button", { name: /ユーザー/ }));
  await userEvent.click(await screen.findByRole("menuitem", { name: "設定" }));
  await userEvent.click(await screen.findByRole("tab", { name: "スキルなど" }));
  await screen.findByRole("heading", { name: "普段の設定から写したもの" });
  return api;
}

const click = async (name: string | RegExp) =>
  userEvent.click(await screen.findByRole("button", { name }));
const field = (name: string) => screen.getByRole("textbox", { name });
const registered = () => within(screen.getByRole("list", { name: "画面から登録したもの" }));
const chooseFile = (file: File) =>
  userEvent.upload(screen.getByLabelText("ファイルから読み込む"), file, { applyAccept: false });

describe("スキルなどの登録", () => {
  it("画面で書いて登録する", async () => {
    const api = await openExtensions({ registered: [], copied: [] });
    expect(screen.getByText(/よく頼む作業の手順を登録すると/)).toBeVisible();
    await click("登録する");
    await userEvent.click(screen.getByRole("radio", { name: "コマンド" }));
    await click("登録する");
    expect(screen.getAllByRole("alert")).toHaveLength(3);
    expect(field("名前")).toBeInvalid();

    await userEvent.type(field("名前"), "Fix");
    await userEvent.type(field("説明"), "Issueを直す");
    await userEvent.type(field("Claudeへの指示"), "直して");
    await click("登録する");
    expect(screen.getByRole("alert")).toHaveTextContent("半角の英小文字");
    await userEvent.clear(field("名前"));
    await userEvent.type(field("名前"), "fix-issue");
    expect(screen.getByText(/\/fix-issue で呼び出せます/)).toBeVisible();
    await click("登録する");

    expect(await screen.findByText("「fix-issue」を登録しました。")).toBeVisible();
    expect(registered().getByText("fix-issue")).toBeVisible();
    expect(api.extensions.registered).toEqual([
      {
        kind: "command",
        name: "fix-issue",
        description: "Issueを直す",
        content: "直して",
        options: "",
        files: [],
      },
    ]);
  });

  it("ファイルから読み込み、確かめてから登録する", async () => {
    const api = await openExtensions();
    await click("登録する");
    await chooseFile(new File(["x"], "minutes.zip"));
    await waitFor(() => expect(field("名前")).toHaveValue("meeting-minutes"));
    expect(field("そのほかの設定")).toHaveValue("model: opus");
    expect(screen.getByText(/\.env は外しました/)).toBeVisible();
    expect(screen.getByText("templates/minutes.md")).toBeVisible();
    await click("登録する");
    await screen.findByText("「meeting-minutes」を登録しました。");
    expect(api.extensions.registered.find((e) => e.name === "meeting-minutes")?.files).toEqual([
      { path: "templates/minutes.md", size: 5, data: "aGVsbG8=" },
    ]);
  });

  it("読み込めなければ、理由を表示する", async () => {
    await openExtensions();
    await click("登録する");
    server.use(
      http.post("/api/claude/extensions/read", () =>
        HttpResponse.json({ error: "zipの中にSKILL.mdがありません。" }, { status: 400 }),
      ),
    );
    await chooseFile(new File(["x"], "a.zip"));
    expect(await screen.findByRole("alert")).toHaveTextContent("zipの中にSKILL.mdがありません。");
  });

  it("登録したものを変更する", async () => {
    const api = await openExtensions();
    await click("code-reviewを変更");
    expect(screen.getByRole("heading", { name: "スキルを変更" })).toHaveFocus();
    expect(screen.queryByRole("radio", { name: "コマンド" })).not.toBeInTheDocument();
    expect(screen.getByText(/こちらを優先して使います/)).toBeVisible();
    await userEvent.clear(field("名前"));
    await userEvent.type(field("名前"), "review");
    await click("変更を保存");
    expect(await screen.findByText("「review」を変更しました。")).toBeVisible();
    expect(api.extensions.registered.map((e) => e.name)).toEqual(["proofreader", "review"]);
    expect(api.extensions.registered[1]?.files).toEqual([
      { path: "references/checklist.md", size: 2048 },
    ]);
  });

  it("同じ名前では登録できない", async () => {
    await openExtensions();
    await click("登録する");
    await userEvent.click(screen.getByRole("radio", { name: "コマンド" }));
    await userEvent.type(field("名前"), "code-review");
    await userEvent.type(field("説明"), "x");
    await userEvent.type(field("Claudeへの指示"), "x");
    await click("登録する");
    expect(screen.getByRole("alert")).toHaveTextContent("同じ名前のものを登録しています");
  });

  it("確かめてから削除し、普段の設定のものに戻ることを伝える", async () => {
    await openExtensions();
    const copied = within(screen.getByRole("list", { name: "普段の設定から写したもの" }));
    expect(copied.getByText(/画面から登録したものを使うため、使いません/)).toBeVisible();
    await click("code-reviewを削除");
    const confirm = within(screen.getByRole("group", { name: "削除の確認" }));
    expect(confirm.getByText(/普段の設定にある同じ名前のものを使います/)).toBeVisible();
    await userEvent.click(confirm.getByRole("button", { name: "やめる" }));
    expect(registered().getByText("code-review")).toBeVisible();

    await click("code-reviewを削除");
    await click("削除する");
    expect(await screen.findByText("「code-review」を削除しました。")).toBeVisible();
    expect(registered().queryByText("code-review")).not.toBeInTheDocument();
    expect(copied.queryByText(/使いません/)).not.toBeInTheDocument();
  });
});
