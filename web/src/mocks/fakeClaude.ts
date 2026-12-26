import type { Claude, Command, DelegationLogEntry } from "../api/claude";
import type { Delegation } from "../api/sessions";
import type { FakeReply } from "./fakeApi";

const MB = 1024 * 1024;

export const readyClaude = (): Claude => ({
  environment: { state: "ready", version: "2.1.358" },
  account: { loggedIn: true, email: "user@example.com", plan: "max" },
  settings: { mode: "manual", suggest: true, model: "", allowedHosts: [] },
  allowedHosts: [],
});

export const emptyClaude = (): Claude => ({
  ...readyClaude(),
  environment: { state: "empty" },
  account: { loggedIn: false },
});

export const sampleCommands = (): Command[] => [
  { name: "commit", description: "変更内容を分析して、コミットする" },
  { name: "compact", description: "会話を要約して、空きを増やす", argumentHint: "<要約への指示>" },
  { name: "context", description: "コンテキストの使用量を表示する" },
  { name: "create-pr", description: "ブランチの変更内容から、Pull Requestを作成する" },
  { name: "review", description: "Pull Requestをレビューする", argumentHint: "[PRの番号]" },
  { name: "security-review", description: "ブランチの変更を、安全性の面から確認する" },
  { name: "usage", description: "プランの使用量を表示する", aliases: ["cost", "stats"] },
];

/** ダウンロードと認証を、少しずつ進める。 */
export async function simulateDownload(claude: Claude) {
  const totalBytes = 163 * MB;
  for (let loadedBytes = 0; loadedBytes < totalBytes; loadedBytes += 16 * MB) {
    claude.environment = { state: "preparing", loadedBytes, totalBytes };
    await wait(300);
  }
  claude.environment = { state: "preparing", loadedBytes: totalBytes, totalBytes };
  await wait(1200);
  claude.environment = { state: "ready", version: "2.1.358" };
}

export async function simulateLogin(claude: Claude) {
  claude.account = { loggedIn: false, pending: true };
  await wait(3000);
  claude.account = readyClaude().account;
}

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

const PACKAGE_HOSTS = {
  id: "pypi",
  label: "Pythonパッケージの配布元",
  hosts: ["pypi.org", "files.pythonhosted.org"],
};

const steps = [
  { label: "作業環境を起動" },
  { label: "売上_2026.csv を読む", code: "/work/売上_2026.csv" },
  { label: "aggregate.py を書く", code: "/work/aggregate.py" },
  { label: "グラフ用のライブラリを入れる", code: "pip install matplotlib" },
  { label: "集計してグラフを作る", code: "python3 aggregate.py" },
  { label: "report.md を書く", code: "/work/report.md" },
];
const INSTALL_STEP = 3;

/** 依頼の内容によらず、売上を集計する作業を再現する。 */
export async function autoDelegate(reply: FakeReply, claude: Claude) {
  const startedAt = Date.now();
  let denied = false;
  let delegation: Delegation = {
    ...reply.message.delegation!,
    status: "running",
    model: "Opus 5.6",
    startedAt: new Date(startedAt).toISOString(),
    steps: [],
  };
  const update = (changes: Partial<Delegation>, content = "") => {
    delegation = { ...delegation, ...changes, durationMs: Date.now() - startedAt };
    reply.update({ delegation, content });
  };

  for (const [i, step] of steps.entries()) {
    const done = delegation.steps!.map((s) => ({
      ...s,
      status: s.status === "failed" ? s.status : ("done" as const),
    }));
    update({ steps: [...done, { id: `step${i}`, ...step, status: "running" }] });
    if (
      i === INSTALL_STEP &&
      claude.settings.mode === "manual" &&
      !claude.settings.allowedHosts.includes(PACKAGE_HOSTS.id)
    ) {
      update({ status: "waiting", access: PACKAGE_HOSTS });
      denied = !(await reply.askAccess(PACKAGE_HOSTS));
      if (reply.closed) return;
      update({ status: "running", access: undefined });
      if (denied) delegation.steps!.at(-1)!.status = "failed";
    }
    await wait(900);
    if (reply.closed) return;
  }
  const files = [
    { path: "aggregate.py", size: 1843 },
    ...(denied ? [] : [{ path: "monthly.png", size: 48_213 }]),
    { path: "report.md", size: 2310 },
  ];
  const content = denied
    ? "月ごとの合計と前月比をレポートにまとめました。グラフのライブラリを入れられなかったため、代わりに表にしています。"
    : "月ごとの合計と前月比をレポートにまとめ、グラフを付けました。日付のない行が3行あり、集計から除いています。";
  update(
    {
      status: "done",
      files,
      ...(reply.repository && {
        repository: {
          name: (reply.repository.github ?? reply.repository.path!).split("/").at(-1)!,
          branch: "feature/sales-report",
          commits: 2,
          uncommitted: 0,
          importable: !!reply.repository.path,
        },
      }),
      steps: delegation.steps!.map((s) => (s.status === "running" ? { ...s, status: "done" } : s)),
    },
    content,
  );
  reply.finish();
}

const HOUR = 60 * 60 * 1000;

export const sampleDelegations = (): DelegationLogEntry[] => [
  {
    id: "log1",
    sessionId: "sample-markdown",
    sessionTitle: "Markdownの表示例",
    sent: ["メッセージ", "これまでの会話"],
    model: "Sonnet 5.6",
    hosts: null,
    startedAt: new Date(Date.now() - 2 * HOUR).toISOString(),
    durationMs: 36_000,
    status: "done",
  },
  {
    id: "log2",
    sessionId: "sample-long",
    sessionTitle: "スクロールが必要な長い会話",
    sent: ["メッセージ", "請求書.pdf"],
    model: "Opus 5.6",
    hosts: ["pypi.org", "files.pythonhosted.org"],
    startedAt: new Date(Date.now() - 20 * HOUR).toISOString(),
    durationMs: 140_000,
    status: "stopped",
  },
];
