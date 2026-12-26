import { afterEach, describe, expect, it, vi } from "vitest";
import { accountFromIdToken, renderGoogleButton } from "./google";

function idToken(payload: object) {
  const bytes = new TextEncoder().encode(JSON.stringify(payload));
  const encoded = btoa(String.fromCharCode(...bytes));
  return `header.${encoded.replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "")}.signature`;
}

afterEach(() => {
  delete window.google;
});

describe("accountFromIdToken", () => {
  it("日本語の名前と画像のURLを取り出す", () => {
    const token = idToken({
      name: "山田 太郎🦙",
      picture: "https://example.com/a.png",
      email: "x",
    });
    expect(accountFromIdToken(token)).toEqual({
      name: "山田 太郎🦙",
      picture: "https://example.com/a.png",
    });
  });

  it("名前や画像がないアカウントでは空文字にする", () => {
    expect(accountFromIdToken(idToken({ sub: "1" }))).toEqual({ name: "", picture: "" });
  });
});

describe("renderGoogleButton", () => {
  it("初期化は1回だけ行い、最後に渡したハンドラーへアカウントを渡す", async () => {
    let callback: (response: { credential: string }) => void = () => {};
    const initialize = vi.fn((options: { callback: typeof callback }) => {
      callback = options.callback;
    });
    const renderButton = vi.fn();
    window.google = { accounts: { id: { initialize, renderButton } } };
    const [first, second] = [vi.fn(), vi.fn()];

    await renderGoogleButton(document.createElement("div"), "client-id", first);
    await renderGoogleButton(document.createElement("div"), "client-id", second);
    callback({ credential: idToken({ name: "山田" }) });

    expect(initialize).toHaveBeenCalledOnce();
    expect(initialize).toHaveBeenCalledWith(expect.objectContaining({ client_id: "client-id" }));
    expect(renderButton).toHaveBeenCalledTimes(2);
    expect(first).not.toHaveBeenCalled();
    expect(second).toHaveBeenCalledWith({ name: "山田", picture: "" });
  });
});
