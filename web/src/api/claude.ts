import { jsonBody, request, requestJson } from "./client";
import type { AccessRequest, CodeRepository, DelegationStatus, Message } from "./sessions";

/** 確認の仕方。名前と意味はClaude Codeの権限モードと同じ。 */
export type ClaudeMode = "manual" | "auto" | "bypassPermissions";

export type ClaudeSettings = {
  mode: ClaudeMode;
  /** 手元のモデルの判断でClaudeに任せるか。 */
  suggest: boolean;
  /** Claude Codeのモデルの別名。空文字ならClaude Codeの既定。 */
  model: string;
  allowedHosts: string[];
};

export type HostGroup = Omit<AccessRequest, "detail">;

export type Claude = {
  environment: {
    state: "empty" | "preparing" | "ready";
    /** ダウンロードしたClaude Codeの版。 */
    version?: string;
    /** すでに入っているClaude Codeを使う。ダウンロードするのはLinuxだけになる。 */
    hostClaude?: boolean;
    loadedBytes?: number;
    totalBytes?: number;
    failed?: boolean;
  };
  account: {
    loggedIn: boolean;
    email?: string;
    plan?: string;
    /** ブラウザでの認証を待っている。 */
    pending?: boolean;
    /** 認証の後に表示されるコードを、画面に貼り付けてもらう。 */
    needsCode?: boolean;
  };
  settings: ClaudeSettings;
  /** settings.allowedHosts の表示用の名前。 */
  allowedHosts: HostGroup[];
};

export type LoginMethod = "claudeai" | "console";

export type DelegationLogEntry = {
  id: string;
  sessionId: string;
  sessionTitle: string;
  sent: string[] | null;
  model: string;
  hosts: string[] | null;
  startedAt: string;
  durationMs: number;
  status: DelegationStatus;
};

export const isReady = ({ environment, account }: Claude) =>
  environment.state === "ready" && account.loggedIn;

/** 手元のモデルが難しいと判断したら、確認せずにClaudeへ送る設定か。 */
export const sendsWithoutAsking = (claude: Claude) =>
  isReady(claude) && claude.settings.suggest && claude.settings.mode !== "manual";

export const getClaude = () => requestJson<Claude>("/api/claude");

/** 作業環境のダウンロードか更新を始める。 */
export const prepareClaude = () =>
  requestJson<Claude>("/api/claude/environment", { method: "POST" });

export const updateClaudeSettings = (settings: ClaudeSettings) =>
  requestJson<Claude>("/api/claude/settings", jsonBody("PUT", settings));

/** ログインを始め、ブラウザで開くURLを受け取る。 */
export const loginClaude = (method: LoginMethod) =>
  requestJson<{ url: string }>("/api/claude/login", jsonBody("POST", { method }));

/** 認証の後に表示されたコードを渡し、ログインが終わるのを待つ。 */
export const submitLoginCode = (code: string) =>
  requestJson<Claude>("/api/claude/login/code", jsonBody("POST", { code }));

export const logoutClaude = () => requestJson<Claude>("/api/claude/login", { method: "DELETE" });

export const listDelegations = () => requestJson<DelegationLogEntry[]>("/api/delegations");

const sessionUrl = (sessionId: string) => `/api/sessions/${encodeURIComponent(sessionId)}`;

export const answerAccess = (
  sessionId: string,
  id: string,
  answer: { allow: boolean; remember: boolean },
) => request(`${sessionUrl(sessionId)}/access/${encodeURIComponent(id)}`, jsonBody("POST", answer));

/** まだ保存していない、作業場所のファイル。 */
export const workspaceFileUrl = (sessionId: string, path: string) =>
  `${sessionUrl(sessionId)}/files/${path.split("/").map(encodeURIComponent).join("/")}`;

/** 選んだファイルを会話と同じ保存先に残し、更新後の発言を受け取る。 */
export const saveWorkspaceFiles = (sessionId: string, messageId: string, paths: string[]) =>
  requestJson<Message>(
    `${sessionUrl(sessionId)}/messages/${encodeURIComponent(messageId)}/files`,
    jsonBody("POST", { paths }),
  );

export type LocalRepository = { path: string; name: string };

export const listRepositories = () => requestJson<LocalRepository[]>("/api/repositories");

/** Claude Codeのスラッシュコマンド。スキルとプラグインのコマンドも含む。 */
export type Command = {
  /** 先頭の「/」を除いた名前。 */
  name: string;
  description: string;
  argumentHint?: string;
  aliases?: string[];
};

export type CommandList = {
  commands: Command[];
  /** falseなら、このリポジトリで使えるものを、まだ確かめていない。 */
  ready: boolean;
};

export const listCommands = ({ path, github }: CodeRepository = {}) =>
  requestJson<CommandList>(
    `/api/claude/commands?${new URLSearchParams({ path: path ?? "", github: github ?? "" })}`,
  );

export type WarmRequest = {
  sessionId?: string;
  repository?: CodeRepository;
  /** ほかの会話の作業環境が動いていれば、止めずに残す。 */
  keepCurrent?: boolean;
};

/** 最初の発言を待たせないように、作業環境を先に起動しておく。 */
export const warmClaude = (input: WarmRequest) =>
  request("/api/claude/warm", jsonBody("POST", input));

/** 作業したブランチを手元のリポジトリに取り込み、更新後の発言を受け取る。 */
export const importRepository = (sessionId: string, messageId: string) =>
  requestJson<Message>(
    `${sessionUrl(sessionId)}/messages/${encodeURIComponent(messageId)}/repository`,
    { method: "POST" },
  );
