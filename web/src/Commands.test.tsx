import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { App } from "./App";
import { FakeApi, sessionOf } from "./mocks/fakeApi";
import { emptyClaude, sampleCommands } from "./mocks/fakeClaude";
import { server } from "./test/server";

async function renderApp(options: ConstructorParameters<typeof FakeApi>[0] = {}) {
  const api = new FakeApi({
    sessions: [sessionOf("s1", "過去の会話", ["前の質問", "前の回答"])],
    commands: { commands: sampleCommands(), ready: true },
    ...options,
  });
  server.use(...api.handlers);
  render(<App />);
  await userEvent.click(await screen.findByRole("button", { name: /過去の会話/ }));
  await screen.findByText("前の回答");
  return api;
}

const composer = () => screen.getByRole("textbox", { name: "メッセージ" });
const options = async () =>
  (await screen.findAllByRole("option")).map((option) => option.textContent);
const menu = () => screen.queryByRole("listbox", { name: "スラッシュコマンド" });

describe("スラッシュコマンド", () => {
  it("候補から選ぶと、宛先がClaudeになり、引数を付けて送れる", async () => {
    const api = await renderApp();
    await userEvent.type(composer(), "/re");
    expect(await options()).toEqual([
      "/review[PRの番号]Pull Requestをレビューする",
      "/create-prブランチの変更内容から、Pull Requestを作成する",
      "/security-reviewブランチの変更を、安全性の面から確認する",
    ]);

    await userEvent.keyboard("{ArrowDown}{ArrowUp}{Enter}");
    expect(composer()).toHaveValue("/review ");
    expect(menu()).not.toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "宛先: Claude" })).toBeVisible();

    await userEvent.type(composer(), "12{Control>}{Enter}{/Control}");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    expect(api.sessions[0]!.messages.at(-2)?.content).toBe("/review 12");
  });

  it("別の名前でも探せて、押して選べる", async () => {
    await renderApp();
    await userEvent.type(composer(), "/cost");
    await userEvent.click(await screen.findByRole("option", { name: /usage/ }));
    expect(composer()).toHaveValue("/usage ");
    expect(composer()).toHaveFocus();
  });

  it("候補から選ばずに書いても、宛先がClaudeになる", async () => {
    await renderApp();
    await userEvent.type(composer(), "/");
    await options();
    await userEvent.type(composer(), "commit");
    expect(await screen.findByRole("button", { name: "宛先: Claude" })).toBeVisible();
  });

  it("Escで閉じ、続きを書くとまた開く", async () => {
    await renderApp();
    await userEvent.type(composer(), "/co");
    await options();
    await userEvent.keyboard("{Escape}");
    expect(menu()).not.toBeInTheDocument();
    expect(composer()).toHaveValue("/co");
    await userEvent.type(composer(), "m");
    expect(await options()).toHaveLength(2);
  });

  it("パスや知らない名前には、候補を出さず宛先も変えない", async () => {
    await renderApp();
    await userEvent.type(composer(), "/");
    await options();
    await userEvent.type(composer(), "work/a.csv を読んで");
    expect(menu()).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "宛先: 手元のモデル" })).toBeVisible();
  });

  it("まだ確かめていなければ、作業環境を起動して待つ", async () => {
    const api = await renderApp({ model: "", commands: { commands: [], ready: false } });
    await userEvent.type(composer(), "/");
    expect(await screen.findByText(/使えるコマンドを確かめています/)).toBeVisible();
    await waitFor(() => expect(api.warms).toContainEqual({ sessionId: "s1" }));

    api.commands = { commands: sampleCommands(), ready: true };
    await waitFor(() => expect(screen.getAllByRole("option")).toHaveLength(7), { timeout: 4000 });
    expect(screen.queryByText(/使えるコマンドを確かめています/)).not.toBeInTheDocument();
  });

  it("Claudeの準備ができていなければ、候補を出さない", async () => {
    await renderApp({ claude: emptyClaude() });
    await userEvent.type(composer(), "/co");
    expect(menu()).not.toBeInTheDocument();
  });
});
