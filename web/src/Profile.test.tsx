import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { type GoogleAccount, renderGoogleButton } from "./lib/google";
import { toIconDataUrl } from "./lib/toIconDataUrl";
import { FakeApi, sessionOf } from "./mocks/fakeApi";
import { server } from "./test/server";

// 画像の縮小はcanvas、Googleのボタンは外部スクリプトが必要なため、jsdomでは差し替える。
vi.mock("./lib/toIconDataUrl");
vi.mock("./lib/google");

const ICON = "data:image/png;base64,iVBORw0KGgo=";
const file = new File(["x"], "icon.png", { type: "image/png" });

let linkGoogle: (account: GoogleAccount) => void;

beforeEach(() => {
  vi.mocked(toIconDataUrl).mockResolvedValue(ICON);
  vi.mocked(renderGoogleButton).mockImplementation(async (_parent, _clientId, onAccount) => {
    linkGoogle = onAccount;
  });
});

async function openSettings(options: ConstructorParameters<typeof FakeApi>[0] = {}) {
  const api = new FakeApi({ sessions: [sessionOf("s1", "会話", ["質問", "回答"])], ...options });
  server.use(...api.handlers);
  render(<App />);
  await userEvent.click(await screen.findByRole("button", { name: /会話/ }));
  await screen.findByText("回答");
  await userEvent.click(screen.getByRole("button", { name: "ユーザーのメニュー" }));
  await userEvent.click(await screen.findByRole("menuitem", { name: "設定" }));
  return api;
}

const settings = (name: string) =>
  within(within(screen.getByRole("dialog")).getByRole("group", { name }));
const thread = () => screen.getByRole("main");
const imageIn = (name: string) =>
  within(thread()).getByRole("img", { name }).querySelector("img")?.getAttribute("src");

describe("アイコンの設定", () => {
  it.each([
    ["ユーザー", "エージェント"],
    ["エージェント", "ユーザー"],
  ])("%sの画像を設定すると発言に反映され、元に戻せる", async (target, other) => {
    await openSettings();
    expect(imageIn(target)).toBeUndefined();

    await userEvent.upload(settings(target).getByLabelText("画像を選ぶ"), file);
    await waitFor(() => expect(imageIn(target)).toBe(ICON));
    expect(imageIn(other)).toBeUndefined();

    await userEvent.click(settings(target).getByRole("button", { name: "元に戻す" }));
    await waitFor(() => expect(imageIn(target)).toBeUndefined());
  });

  it("設定を閉じると、メニューのボタンにフォーカスが戻る", async () => {
    await openSettings();
    await userEvent.click(screen.getByRole("button", { name: "設定を閉じる" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "ユーザーのメニュー" })).toHaveFocus();
  });

  it("画面の外側を押すと閉じ、内側を押しても閉じない", async () => {
    await openSettings();
    const dialog = screen.getByRole("dialog");
    await userEvent.click(within(dialog).getByRole("heading", { name: "設定" }));
    expect(dialog).toBeInTheDocument();
    await userEvent.click(dialog); // 外側（::backdrop）を押すと、dialog自身がイベントを受け取る
    expect(dialog).not.toBeInTheDocument();
  });

  it("内側で押し始めて外側で離しても閉じない", async () => {
    await openSettings();
    const dialog = screen.getByRole("dialog");
    await userEvent.pointer([
      { keys: "[MouseLeft>]", target: within(dialog).getByRole("heading", { name: "設定" }) },
      { target: dialog },
      { keys: "[/MouseLeft]", target: dialog },
    ]);
    expect(dialog).toBeInTheDocument();
  });

  it("画像として読めないファイルなら理由を表示する", async () => {
    vi.mocked(toIconDataUrl).mockRejectedValue(new Error("画像を読み込めませんでした"));
    await openSettings();
    await userEvent.upload(settings("ユーザー").getByLabelText("画像を選ぶ"), file);
    expect(await screen.findByRole("alert")).toHaveTextContent("画像を読み込めませんでした");
  });

  it("画像を表示できなければ既定のアイコンに戻す", async () => {
    await openSettings();
    await userEvent.upload(settings("ユーザー").getByLabelText("画像を選ぶ"), file);
    await waitFor(() => expect(imageIn("ユーザー")).toBe(ICON));
    fireEvent.error(within(thread()).getByRole("img", { name: "ユーザー" }).querySelector("img")!);
    expect(imageIn("ユーザー")).toBeUndefined();
  });
});

describe("Googleアカウント連携", () => {
  it("クライアントIDが未設定なら表示しない", async () => {
    await openSettings();
    expect(renderGoogleButton).not.toHaveBeenCalled();
  });

  it("連携中はGoogleの名前とアイコンを優先し、解除すると設定した画像に戻る", async () => {
    await openSettings({ googleClientId: "client-id" });
    await userEvent.upload(settings("ユーザー").getByLabelText("画像を選ぶ"), file);
    await waitFor(() => expect(imageIn("ユーザー")).toBe(ICON));

    linkGoogle({ name: "山田 太郎", picture: "https://example.com/a.png" });

    await waitFor(() => expect(imageIn("山田 太郎")).toBe("https://example.com/a.png"));
    const sidebar = within(screen.getByRole("complementary"));
    expect(sidebar.getAllByText("山田 太郎")).toHaveLength(2); // サイドバー下部と設定画面
    expect(settings("ユーザー").queryByLabelText("画像を選ぶ")).not.toBeInTheDocument();

    await userEvent.click(settings("ユーザー").getByRole("button", { name: "連携を解除" }));
    await waitFor(() => expect(imageIn("ユーザー")).toBe(ICON));
  });
});
