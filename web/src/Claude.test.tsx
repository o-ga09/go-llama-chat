import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw/http";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Delegation } from "./api/sessions";
import { App } from "./App";
import { FakeApi, sessionOf } from "./mocks/fakeApi";
import { emptyClaude, readyClaude } from "./mocks/fakeClaude";
import { server } from "./test/server";

const csv = new File(["a,b"], "売上.csv", { type: "text/csv" });

async function renderApp(options: ConstructorParameters<typeof FakeApi>[0] = {}) {
  const session = sessionOf("s1", "過去の会話", ["前の質問", "前の回答"]);
  const api = new FakeApi({ sessions: [session], ...options });
  server.use(...api.handlers);
  render(<App />);
  await userEvent.click(await screen.findByRole("button", { name: /過去の会話/ }));
  await screen.findByText("前の回答");
  return api;
}

const composer = () => screen.getByRole("textbox", { name: "メッセージ" });
const region = async (name: string) => within(await screen.findByRole("region", { name }));
const button = (name: string | RegExp) => screen.findByRole("button", { name });

async function send(text: string, file?: File) {
  if (file) {
    await userEvent.click(await button("ファイルを添付"));
    await userEvent.upload(document.querySelector<HTMLInputElement>("input[type=file]")!, file);
    await screen.findByRole("list", { name: "送信する添付ファイル" });
  }
  await userEvent.type(composer(), text);
  await userEvent.keyboard("{Control>}{Enter}{/Control}");
}

async function chooseClaude() {
  await userEvent.click(await button("宛先: 手元のモデル"));
  await userEvent.click(await screen.findByRole("menuitemradio", { name: /Claude/ }));
}

const working: Partial<Delegation> = {
  status: "running",
  model: "Opus 5.6",
  startedAt: new Date().toISOString(),
  steps: [
    { id: "a", label: "売上.csv を読む", code: "/work/売上.csv", status: "done" },
    { id: "b", label: "集計する", code: "python3 a.py", status: "running" },
  ],
};

describe("Claudeへの委任", () => {
  it("提案で選んだものだけを送り、経過と返答を表示する", async () => {
    const api = await renderApp();
    await send("集計して", csv);
    const offer = await region("Claudeへの委任の確認");
    expect(screen.queryByText("Claudeには任せませんでした。")).not.toBeInTheDocument();
    expect(screen.getByText(/手元のモデルにはファイル名しか伝わりません/)).toBeVisible();
    expect(offer.getByRole("checkbox", { name: "このメッセージ" })).toBeDisabled();

    await userEvent.click(offer.getByRole("checkbox", { name: "これまでの会話" }));
    await userEvent.click(offer.getByRole("button", { name: "Claudeに任せる" }));

    await waitFor(() =>
      expect(api.answer).toEqual({
        action: "start",
        history: false,
        attachments: [expect.any(String)],
      }),
    );
    const { delegation } = api.reply!.message;
    api.reply!.update({ delegation: { ...delegation!, ...working } });
    const progress = await region("作業の経過");
    expect(await progress.findByText("作業中")).toBeVisible();
    expect(screen.getByText("Opus 5.6")).toBeVisible();
    expect(progress.queryByText("python3 a.py")).not.toBeInTheDocument();
    await userEvent.click(progress.getByRole("button", { name: "コマンドを見る" }));
    expect(progress.getByText("python3 a.py")).toBeVisible();

    api.reply!.update({
      content: "まとめました",
      delegation: { ...delegation!, ...working, status: "done", durationMs: 108_000 },
    });
    api.reply!.finish();
    expect(await screen.findByText("まとめました")).toBeVisible();
    expect(progress.getByText("完了")).toBeVisible();
    expect(progress.getByText("1:48")).toBeVisible();
    expect(await button("送信")).toBeInTheDocument();
  });

  it("作業をせずに答えたときは、経過の枠を出さない", async () => {
    const api = await renderApp();
    await chooseClaude();
    await send("やあ");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    const { delegation } = api.reply!.message;
    api.reply!.update({ content: "こんにちは", delegation: { ...delegation!, status: "done" } });
    api.reply!.finish();

    await button("送信");
    expect(screen.getByText("こんにちは")).toBeVisible();
    expect(screen.queryByRole("region", { name: "作業の経過" })).not.toBeInTheDocument();
  });

  it("断ると、提案の代わりに手元のモデルの応答を表示する", async () => {
    const api = await renderApp();
    await send("集計して", csv);
    await userEvent.click(await button("手元のモデルで答える"));

    await waitFor(() => expect(api.answer).toEqual({ action: "decline" }));
    expect(await screen.findByText("応答を待っています…")).toBeVisible();
    api.reply!.delta("手順は次のとおりです");
    api.reply!.finish();

    expect(await screen.findByText("手順は次のとおりです")).toBeVisible();
    expect(screen.queryByText("Claudeに任せますか？")).not.toBeInTheDocument();
    expect(api.sessions[0]!.messages).toHaveLength(4);
  });

  it("続きを話した後の提案には、返事ができない", async () => {
    const api = await renderApp();
    await send("集計して", csv);
    await region("Claudeへの委任の確認");
    await send("やっぱりいい");
    await waitFor(() => expect(api.sessions[0]!.messages).toHaveLength(5));
    api.reply!.delta("わかりました");
    api.reply!.finish();

    // 応答が終わると発言のIDが変わり、要素が作り直される。
    await button("送信");
    expect(screen.getByText("わかりました")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Claudeに任せる" })).not.toBeInTheDocument();
    expect(screen.getByText("Claudeには任せませんでした。")).toBeVisible();
  });

  it.each([
    ["許可する", { allow: true, remember: true }],
    ["許可せずに続ける", { allow: false, remember: false }],
  ])("接続の許可を尋ね、「%s」を伝える", async (name, expected) => {
    const api = await renderApp();
    await chooseClaude();
    await send("やって");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    const access = { id: "x", label: "Pythonパッケージの配布元", hosts: ["pypi.org"] };
    const answered = api.reply!.askAccess(access);
    const { delegation } = api.reply!.message;
    api.reply!.update({ delegation: { ...delegation!, ...working, status: "waiting", access } });

    const question = within(await screen.findByRole("group", { name: "許可の確認" }));
    expect(question.getByText("Pythonパッケージの配布元への接続を許可しますか？")).toBeVisible();
    await userEvent.click(question.getByRole("checkbox", { name: "次からは確認しない" }));
    await userEvent.click(question.getByRole("button", { name }));

    expect(await answered).toBe(expected.allow);
    expect(api.accessAnswer).toEqual(expected);
  });

  it.each([
    [{ kind: "mcp", label: "Gmail" }, "「Gmail」のツールの使用を許可しますか？"],
    [{ kind: "github-write", label: "GitHub" }, "GitHubへの書き込みを許可しますか？"],
  ] as const)("隔離した環境の外への操作は、内容を見せて尋ねる", async (target, title) => {
    const api = await renderApp();
    await chooseClaude();
    await send("やって");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    const { delegation } = api.reply!.message;
    const access = { id: "x", hosts: [], detail: "POST /repos/o/r/issues", ...target };
    api.reply!.update({ delegation: { ...delegation!, ...working, status: "waiting", access } });

    const question = within(await screen.findByRole("group", { name: "許可の確認" }));
    expect(question.getByText(title)).toBeVisible();
    expect(question.getByText("POST /repos/o/r/issues")).toBeVisible();
  });

  it("作業を停止し、続きから再開できる", async () => {
    const api = await renderApp();
    await chooseClaude();
    await send("やって");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    const { delegation } = api.reply!.message;
    api.reply!.update({ delegation: { ...delegation!, ...working } });
    await region("作業の経過");

    await userEvent.click(await button("停止"));

    expect(await screen.findByRole("heading", { name: "停止" })).toBeVisible();
    expect(screen.getByRole("img", { name: "できませんでした" })).toBeInTheDocument();
    await userEvent.click(await button("続きから再開"));
    await waitFor(() => expect(api.answer).toEqual({ action: "resume" }));
    expect(await screen.findByRole("heading", { name: "作業中" })).toBeVisible();
  });

  it("停止を頼んでから止まるまで、待っていることを伝える", async () => {
    const api = await renderApp();
    await chooseClaude();
    await send("やって");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    api.reply!.update({ delegation: { ...api.reply!.message.delegation!, ...working } });
    await region("作業の経過");
    server.use(
      http.post("/api/sessions/:id/stop", () => new HttpResponse(null, { status: 202 }), {
        once: true,
      }),
    );
    await userEvent.click(await button("停止"));
    expect(await screen.findByRole("heading", { name: "停止しています" })).toBeVisible();

    api.reply!.stop();
    expect(await screen.findByRole("heading", { name: "停止" })).toBeVisible();
    expect(await button("続きから再開")).toBeVisible();
  });

  it("停止できなければ、作業中のまま理由を表示する", async () => {
    const api = await renderApp();
    await chooseClaude();
    await send("やって");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    api.reply!.update({ delegation: { ...api.reply!.message.delegation!, ...working } });
    await region("作業の経過");
    server.use(
      http.post("/api/sessions/:id/stop", () =>
        HttpResponse.json({ error: "作業を止められませんでした" }, { status: 500 }),
      ),
    );
    await userEvent.click(await button("停止"));
    expect(await screen.findByRole("alert")).toHaveTextContent("作業を止められませんでした");
    expect(screen.getByRole("heading", { name: "作業中" })).toBeVisible();
  });

  it("画面を開き直すと、続いている作業の経過と結果を表示する", async () => {
    const api = await renderApp();
    await chooseClaude();
    await send("やって");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    const { delegation } = api.reply!.message;
    api.reply!.update({ delegation: { ...delegation!, ...working } });
    await region("作業の経過");

    cleanup();
    render(<App />);
    await userEvent.click(await button(/過去の会話/));

    expect(await screen.findByRole("heading", { name: "作業中" })).toBeVisible();
    expect(screen.getByText("集計する")).toBeVisible();
    expect(await button("停止")).toBeVisible();
    await waitFor(() => expect(api.follows).toBe(1));
    api.reply!.update({ content: "できました", delegation: { ...delegation!, status: "done" } });
    api.reply!.finish();
    expect(await screen.findByText("できました")).toBeVisible();
    expect(await button("送信")).toBeVisible();
    expect(api.follows).toBe(1);
  });

  it("作業の途中で接続が切れたら、つなぎ直して続きを表示する", async () => {
    const api = await renderApp();
    await chooseClaude();
    await send("やって");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    const { delegation } = api.reply!.message;
    api.reply!.update({ delegation: { ...delegation!, ...working } });
    await region("作業の経過");

    api.reply!.disconnect();
    await waitFor(() => expect(api.follows).toBe(1), { timeout: 4000 });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    api.reply!.update({ content: "できました", delegation: { ...delegation!, status: "done" } });
    api.reply!.finish();
    expect(await screen.findByText("できました")).toBeVisible();
  });

  it("作ったファイルを、選んでVaultに保存する", async () => {
    const session = sessionOf("s1", "過去の会話", ["前の質問", "前の回答"]);
    session.messages[1]!.delegation = {
      id: "d",
      status: "done",
      files: [
        { path: "out/結果 1.md", size: 2048 },
        { path: "graph.png", size: 10 },
        { path: "old.txt", size: 1, expired: true },
      ],
    };
    await renderApp({ sessions: [session] });
    const files = await region("作ったファイル");
    expect(files.getByRole("link", { name: "out/結果 1.md" })).toHaveAttribute(
      "href",
      `/api/sessions/s1/files/out/${encodeURIComponent("結果 1.md")}`,
    );
    expect(files.queryByRole("link", { name: "old.txt" })).not.toBeInTheDocument();

    await userEvent.click(files.getByRole("button", { name: "graph.pngをVaultに保存" }));
    expect(await files.findByText("Claude/過去の会話/graph.png")).toBeVisible();
    await userEvent.click(files.getByRole("button", { name: "すべてVaultに保存" }));

    expect(await files.findByText("Claude/過去の会話/out/結果 1.md")).toBeVisible();
    expect(files.getAllByText("保存済み")).toHaveLength(2);
    expect(files.queryByRole("button", { name: /保存/ })).not.toBeInTheDocument();
  });

  it.each([
    ["manual", "手元のモデルに伝わるのはファイル名だけです。中身は読み取れません。"],
    ["auto", "ファイルの中身もClaudeに渡します。"],
  ] as const)("%sの設定で、添付がどこへ渡るかを送る前に知らせる", async (mode, note) => {
    const claude = readyClaude();
    claude.settings.mode = mode;
    await renderApp({ claude });
    await userEvent.click(await button("ファイルを添付"));
    await userEvent.upload(document.querySelector<HTMLInputElement>("input[type=file]")!, csv);
    expect(await screen.findByText(note)).toBeVisible();
  });

  it("Claudeを選ぶと先に起動し、選んだリポジトリで作業して、結果を手元に取り込む", async () => {
    const api = await renderApp({
      repositories: [
        { path: "/src/app", name: "app" },
        { path: "/src/other", name: "other" },
      ],
    });
    expect(screen.queryByRole("button", { name: "リポジトリを選ぶ" })).not.toBeInTheDocument();
    await chooseClaude();
    await userEvent.click(await button("リポジトリを選ぶ"));
    await userEvent.type(screen.getByRole("textbox", { name: "リポジトリを探す" }), "app");
    expect(screen.queryByRole("button", { name: /other/ })).not.toBeInTheDocument();
    await userEvent.click(await button(/\/src\/app/));
    expect(await button("リポジトリを選ぶ")).toHaveTextContent("app");
    await waitFor(() =>
      expect(api.warms).toEqual([
        { sessionId: "s1" },
        { sessionId: "s1", repository: { path: "/src/app" } },
      ]),
    );

    await send("直して");
    await waitFor(() => expect(api.sessions[0]!.repository).toEqual({ path: "/src/app" }));
    const { delegation } = api.reply!.message;
    const repository = { name: "app", branch: "fix/x", commits: 2, uncommitted: 1 };
    api.reply!.update({
      content: "直しました",
      delegation: {
        ...delegation!,
        model: "Opus 5.6",
        status: "done",
        repository: { ...repository, importable: true },
      },
    });
    api.reply!.finish();

    await button("送信");
    const changes = await region("リポジトリの変更");
    expect(changes.getByText("fix/x に2件のコミット、コミットしていない変更が1件")).toBeVisible();
    await userEvent.click(changes.getByRole("button", { name: "手元に取り込む" }));
    expect(await changes.findByText(/手元の claude\/fix\/x に入れました/)).toBeVisible();
    expect(screen.queryByRole("button", { name: "リポジトリを選ぶ" })).not.toBeInTheDocument();
  });

  it("GitHubのリポジトリは、URLでも指定できる", async () => {
    const api = await renderApp();
    await chooseClaude();
    await userEvent.click(await button("リポジトリを選ぶ"));
    await userEvent.type(
      screen.getByRole("textbox", { name: "リポジトリを探す" }),
      "https://github.com/me/app.git",
    );
    await userEvent.click(await button(/GitHubから取得/));
    await waitFor(() => expect(api.warms.at(-1)?.repository).toEqual({ github: "me/app" }));
  });

  it("別の会話に移ると、宛先は手元のモデルに戻る", async () => {
    await renderApp();
    await chooseClaude();
    expect(await button("宛先: Claude")).toBeInTheDocument();
    await userEvent.click(await button("新しいチャット"));
    expect(await button("宛先: 手元のモデル")).toBeInTheDocument();
  });

  describe("手元のモデルがないとき", () => {
    it("宛先を選ばせず、すべての発言をClaudeに送る", async () => {
      const api = await renderApp({ model: "", repositories: [{ path: "/src/app", name: "app" }] });
      await userEvent.click(await button("リポジトリを選ぶ"));
      await userEvent.click(await button(/\/src\/app/));
      expect(screen.queryByRole("button", { name: /宛先/ })).not.toBeInTheDocument();
      expect(screen.getByTitle("会話と添付をAnthropicに送ります")).toHaveTextContent("Claude");

      await send("見て", csv);

      await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
      expect(api.sessions[0]!.repository).toEqual({ path: "/src/app" });
      expect(screen.queryByText(/手元のモデル/)).not.toBeInTheDocument();
    });

    it("添付の中身も渡ることを、送る前に知らせる", async () => {
      await renderApp({ model: "" });
      await userEvent.click(await button("ファイルを添付"));
      await userEvent.upload(document.querySelector<HTMLInputElement>("input[type=file]")!, csv);
      expect(await screen.findByText("ファイルの中身もClaudeに渡します。")).toBeVisible();
    });

    it("準備ができていなければ設定を案内し、手元のモデルには触れない", async () => {
      await renderApp({ model: "", claude: emptyClaude() });
      await send("やあ");
      const guide = await region("Claudeの設定の案内");
      expect(guide.queryByRole("button", { name: /手元のモデル/ })).not.toBeInTheDocument();

      await userEvent.click(guide.getByRole("button", { name: "設定を開く" }));
      expect(await screen.findByRole("radio", { name: "確認する" })).toBeInTheDocument();
      expect(screen.queryByText(/手元のモデル/)).not.toBeInTheDocument();
      expect(screen.queryByText(/任せる前/)).not.toBeInTheDocument();
    });

    it("最初の画面では、Claudeと会話することを伝える", async () => {
      server.use(...new FakeApi({ model: "" }).handlers);
      render(<App />);
      expect(await screen.findByText("Claudeと会話する")).toBeVisible();
      expect(screen.queryByText(/ローカル/)).not.toBeInTheDocument();
    });
  });

  it("記録の一覧から、その会話を開ける", async () => {
    await renderApp({
      delegations: [
        {
          id: "l",
          sessionId: "s1",
          sessionTitle: "集計の依頼",
          sent: ["メッセージ", "売上.csv"],
          model: "Opus 5.6",
          hosts: null,
          startedAt: "2026-12-26T06:04:00Z",
          durationMs: 52_000,
          status: "failed",
        },
      ],
    });
    await userEvent.click(await button("ユーザーのメニュー"));
    await userEvent.click(await screen.findByRole("menuitem", { name: "委任の記録" }));

    const row = within((await screen.findByText("メッセージ、売上.csv")).closest("tr")!);
    for (const text of ["Opus 5.6", "なし", "0:52", "失敗"])
      expect(row.getByText(text)).toBeVisible();
    await userEvent.click(row.getByRole("button", { name: "集計の依頼" }));
    expect(await screen.findByText("前の回答")).toBeVisible();
  });
});

describe("Claudeの設定", () => {
  const tab = {
    closed: false,
    opener: {},
    location: { href: "" },
    document: { body: { textContent: "" } },
    close: vi.fn(),
  };
  beforeEach(() => {
    vi.stubGlobal(
      "open",
      vi.fn(() => tab),
    );
    tab.location.href = "";
  });
  afterEach(() => vi.useRealTimers());

  const openSettings = async () => {
    await userEvent.click(await button("ユーザーのメニュー"));
    await userEvent.click(await screen.findByRole("menuitem", { name: "設定" }));
    await userEvent.click(screen.getByRole("tab", { name: "Claudeへの委任" }));
  };

  it("準備ができていなければ、提案の代わりに設定を案内する", async () => {
    const claude = emptyClaude();
    await renderApp({ claude });
    await send("集計して", csv);
    await userEvent.click(await button("設定を開く"));

    expect(await screen.findByRole("tab", { name: "Claudeへの委任" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(screen.queryByRole("button", { name: "Claudeにログイン" })).not.toBeInTheDocument();
    claude.environment = readyClaude().environment;
    await userEvent.click(screen.getByRole("radio", { name: "Auto" }));
    expect(await button("Claudeにログイン")).toBeInTheDocument();
  });

  it.each([
    ["Claudeにログイン", "claudeai"],
    ["APIの従量課金を使う", "console"],
  ])("「%s」で、ブラウザの認証画面を開く", async (name, method) => {
    const claude = { ...readyClaude(), account: { loggedIn: false } };
    const api = await renderApp({ claude });
    await openSettings();

    await userEvent.click(await button(name));

    await waitFor(() => expect(tab.location.href).toBe("https://claude.com/mock-login"));
    expect(tab.opener).toBeNull();
    expect(api.loginMethod).toBe(method);
    expect(await screen.findByText(/ブラウザでの認証を待っています/)).toBeVisible();
    // 認証が終わると、画面を操作しなくても反映される。
    claude.account = readyClaude().account;
    expect(await screen.findByText("user@example.com、max", {}, { timeout: 3000 })).toBeVisible();
  });

  it("ブラウザが別のパソコンにあるときは、表示されたコードを貼り付けてログインする", async () => {
    const claude = { ...readyClaude(), account: { loggedIn: false } };
    const api = await renderApp({ claude, remoteLogin: true });
    await openSettings();
    await userEvent.click(await button("Claudeにログイン"));
    const code = await screen.findByRole("textbox", { name: "ログインのコード" });
    expect(screen.getByRole("link", { name: "開かないときはこちら" })).toHaveAttribute(
      "href",
      "https://claude.com/mock-login?1",
    );
    expect(await button("ログインを完了")).toBeDisabled();

    await userEvent.type(code, "abc");
    await userEvent.click(await button("ログインを完了"));
    expect(await screen.findByText(/すべてコピーしてください/)).toBeVisible();
    await userEvent.type(code, "#state{Enter}");

    expect(await screen.findByText("user@example.com、max")).toBeVisible();
    expect(api.loginCode).toBe("abc#state");
    expect(screen.queryByText(/すべてコピーしてください/)).not.toBeInTheDocument();
  });

  it("コードが認められなければ、理由を見せて最初からやり直せる", async () => {
    const claude = { ...readyClaude(), account: { loggedIn: false } };
    await renderApp({ claude, remoteLogin: true });
    await openSettings();
    await userEvent.click(await button("Claudeにログイン"));
    await userEvent.type(
      await screen.findByRole("textbox", { name: "ログインのコード" }),
      "wrong#state{Enter}",
    );

    expect(await screen.findByText(/ログインできませんでした/)).toBeVisible();
    await userEvent.click(await button("Claudeにログイン"));
    const code = await screen.findByRole("textbox", { name: "ログインのコード" });
    expect(screen.queryByText(/ログインできませんでした/)).not.toBeInTheDocument();
    await userEvent.type(code, "old");
    await userEvent.click(await button("やり直す"));
    await waitFor(() =>
      expect(screen.getByRole("textbox", { name: "ログインのコード" })).toHaveValue(""),
    );
  });

  it("Claude Codeが入っていれば、Linuxだけをダウンロードする", async () => {
    const claude = emptyClaude();
    claude.environment.hostClaude = true;
    await renderApp({ claude });
    await openSettings();
    expect(await screen.findByText(/Linuxと道具を入れます。約300MBです。/)).toBeVisible();

    claude.environment = { state: "ready", hostClaude: true };
    await userEvent.click(screen.getByRole("radio", { name: "Auto" }));

    expect(
      await screen.findByText("準備できています。入っているClaude Codeを使います。"),
    ).toBeVisible();
    expect(screen.queryByRole("button", { name: "更新を確認" })).not.toBeInTheDocument();
  });

  it("確認の仕方を変え、許可した接続先を取り消せる", async () => {
    const claude = readyClaude();
    claude.settings.allowedHosts = ["pypi"];
    claude.allowedHosts = [{ id: "pypi", label: "Pythonパッケージの配布元", hosts: ["pypi.org"] }];
    const api = await renderApp({ claude });
    await openSettings();

    await userEvent.click(await button("Pythonパッケージの配布元の許可を取り消す"));
    await waitFor(() => expect(api.claude.settings.allowedHosts).toEqual([]));
    await userEvent.click(screen.getByRole("checkbox", { name: /Claudeに任せる/ }));
    await waitFor(() => expect(api.claude.settings.suggest).toBe(false));
    await userEvent.click(screen.getByRole("radio", { name: "Bypass Permissions" }));

    await waitFor(() => expect(api.claude.settings.mode).toBe("bypassPermissions"));
    await waitFor(() =>
      expect(screen.queryByText("確認せずに許可するもの")).not.toBeInTheDocument(),
    );
  });
});

describe("新しいチャットの先回りの起動", () => {
  const newChat = () => button("新しいチャット");
  const kept = { keepCurrent: true };

  it("開いたときは動いている環境を残し、新しいチャットを押したら入れ替える", async () => {
    const api = new FakeApi({
      model: "",
      sessions: [sessionOf("s1", "過去の会話", ["前の質問", "前の回答"])],
    });
    server.use(...api.handlers);
    render(<App />);
    await waitFor(() => expect(api.warms).toEqual([kept]));

    await userEvent.click(await button(/過去の会話/));
    await screen.findByText("前の回答");
    expect(api.warms).toEqual([kept]);

    await userEvent.click(await newChat());
    await waitFor(() => expect(api.warms).toEqual([kept, { keepCurrent: false }]));

    await send("やって");
    await waitFor(() => expect(api.reply?.message.delegation?.status).toBe("running"));
    expect(api.warms).toHaveLength(2);
  });

  it("選んだリポジトリの環境を、入れ替えない", async () => {
    const api = new FakeApi({ model: "", repositories: [{ path: "/src/app", name: "app" }] });
    server.use(...api.handlers);
    render(<App />);
    await waitFor(() => expect(api.warms).toEqual([kept]));
    await userEvent.click(await button("リポジトリを選ぶ"));
    await userEvent.click(await button(/\/src\/app/));
    await waitFor(() => expect(api.warms).toEqual([kept, { repository: { path: "/src/app" } }]));
  });

  it.each([
    ["手元のモデルを使える", {}],
    ["Claudeの準備ができていない", { model: "", claude: emptyClaude() }],
  ])("%sときは、起動しない", async (_, options) => {
    const api = await renderApp(options);
    await userEvent.click(await newChat());
    await userEvent.type(composer(), "こんにちは");
    expect(api.warms).toEqual([]);
  });
});
