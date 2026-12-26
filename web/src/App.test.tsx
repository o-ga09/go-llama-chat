import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw/http";
import { describe, expect, it } from "vitest";
import type { Session } from "./api/sessions";
import { App } from "./App";
import { FakeApi, sessionOf } from "./mocks/fakeApi";
import { server } from "./test/server";

function renderApp(sessions?: Session[]) {
  const api = new FakeApi({ sessions });
  server.use(...api.handlers);
  render(<App />);
  return api;
}

const composer = () => screen.getByRole("textbox", { name: "メッセージ" });
const section = (name: string) => within(screen.getByRole("region", { name }));

async function send(text: string) {
  await userEvent.type(composer(), text);
  await userEvent.keyboard("{Control>}{Enter}{/Control}");
}

describe("App", () => {
  it("新しい会話で送信すると、応答が逐次表示され、一覧に現れる", async () => {
    const api = renderApp();
    expect(screen.getByRole("heading", { name: "go-llama-chat" })).toBeVisible();

    await send("やあ");
    await waitFor(() => api.reply!.delta("こんに"));
    expect(await screen.findByText("こんに")).toBeVisible();
    api.reply!.delta("ちは **太字**");
    expect(await screen.findByText("太字")).toHaveProperty("tagName", "STRONG");
    expect(screen.getByRole("button", { name: "停止" })).toBeEnabled();

    api.reply!.finish();
    expect(await screen.findByRole("button", { name: "送信" })).toBeInTheDocument();
    expect(await section("最近の更新").findByText("やあ")).toBeVisible();
    expect(screen.getByRole("heading", { name: "やあ" })).toBeVisible();
    expect(composer()).toHaveValue("");
  });

  it("Enterだけでは送信せず改行する", async () => {
    const api = renderApp();
    await userEvent.type(composer(), "一行目{Enter}二行目");
    expect(composer()).toHaveValue("一行目\n二行目");
    expect(api.sessions).toHaveLength(0);
  });

  it("保存済みの会話を開いて続きを送れる", async () => {
    const api = renderApp([sessionOf("s1", "過去の会話", ["前の発言"])]);

    await userEvent.click(await screen.findByRole("button", { name: /過去の会話/ }));
    expect(await screen.findByText("前の発言")).toBeVisible();
    await send("続き");

    await waitFor(() =>
      expect(api.sessions[0]!.messages.map((m) => m.content)).toEqual(["前の発言", "続き"]),
    );
    expect(api.sessions).toHaveLength(1);
  });

  it("発言ごとに送信者のアイコンを表示する", async () => {
    renderApp([sessionOf("s1", "会話", ["質問", "回答", "次の質問"])]);
    await userEvent.click(await screen.findByRole("button", { name: /会話/ }));

    await screen.findByText("次の質問");
    const thread = within(screen.getByRole("main"));
    expect(thread.getAllByRole("img", { name: "ユーザー" })).toHaveLength(2);
    expect(thread.getAllByRole("img", { name: "エージェント" })).toHaveLength(1);
  });

  it("ピン留めした会話はピン留め欄へ移る", async () => {
    renderApp([sessionOf("s1", "大事な会話")]);

    await userEvent.click(await screen.findByRole("button", { name: "ピン留めする" }));

    expect(await section("ピン留め").findByText("大事な会話")).toBeVisible();
    expect(section("最近の更新").queryByText("大事な会話")).not.toBeInTheDocument();
  });

  it("停止すると、届いた分の応答を残して送信可能に戻る", async () => {
    const api = renderApp();
    await send("やあ");
    await waitFor(() => api.reply!.delta("途中まで"));
    await screen.findByText("途中まで");

    await userEvent.click(screen.getByRole("button", { name: "停止" }));

    expect(await screen.findByRole("button", { name: "送信" })).toBeInTheDocument();
    expect(screen.getByText("途中まで")).toBeVisible();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("応答の生成に失敗したら理由を表示する", async () => {
    const api = renderApp();
    await send("やあ");
    await waitFor(() => api.reply!.fail("応答の生成に失敗しました"));
    expect(await screen.findByRole("alert")).toHaveTextContent("応答の生成に失敗しました");
  });

  it("サーバーに届かなければ、エラーを表示して下書きを戻す", async () => {
    renderApp();
    await screen.findByRole("button", { name: "宛先: 手元のモデル" });
    server.use(http.all("/api/*", () => HttpResponse.error()));

    await send("消えないで");

    expect(await screen.findByRole("alert")).toHaveTextContent("サーバーに接続できません");
    await waitFor(() => expect(composer()).toHaveValue("消えないで"));
  });
});
