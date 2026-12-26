import { jsonBody, requestJson } from "./client";

export type Attachment = {
  id: string;
  name: string;
  mediaType: string;
  /** 送信した直後だけ入る。サーバーが発言を保存するまで、添付は取得できない。 */
  file?: File;
};

export type DelegationStatus =
  | "setup"
  | "proposed"
  | "running"
  | "waiting"
  | "done"
  | "failed"
  | "stopped";

export type DelegationStep = {
  id: string;
  label: string;
  code?: string;
  status: "running" | "done" | "failed";
};

export type DelegationFile = {
  path: string;
  size: number;
  /** 保存した先。保存先の中でのパス。 */
  savedPath?: string;
  /** クラウドのジョブが作り、作業場所がなくなった後も見られるように写した場所。 */
  storedPath?: string;
  /** 保存しないまま、作業場所がなくなった。 */
  expired?: boolean;
};

/** 許可を尋ねる操作。kindがなければ、新しい相手への接続。 */
export type AccessKind = "mcp" | "github-write";

export type AccessRequest = {
  id: string;
  kind?: AccessKind;
  label: string;
  hosts: string[];
  /** 許可を求めるきっかけになった操作。 */
  detail?: string;
};

/** Claudeに扱わせるリポジトリ。どちらか一方だけが入る。 */
export type CodeRepository = {
  /** このパソコンにあるリポジトリ。 */
  path?: string;
  /** GitHubの「所有者/名前」。 */
  github?: string;
};

/** 作業した後のリポジトリの状態。 */
export type DelegationRepository = {
  name: string;
  branch: string;
  /** 作業を始めてから増えたコミットの数。 */
  commits: number;
  /** コミットしていないファイルの数。 */
  uncommitted: number;
  importable?: boolean;
  /** 手元のリポジトリに取り込んだブランチ。 */
  imported?: string[];
};

/** 応答をClaudeに任せた経過と結果。 */
export type Delegation = {
  id: string;
  status: DelegationStatus;
  /** 手元のモデルで答えない理由。利用者がClaudeを指定したときはない。 */
  reason?: string;
  model?: string;
  sent?: string[];
  steps?: DelegationStep[];
  files?: DelegationFile[];
  repository?: DelegationRepository;
  /** 許可を待っている接続。 */
  access?: AccessRequest;
  startedAt?: string;
  durationMs?: number;
  error?: string;
};

/** 作業中か、作業の途中で許可を待っているか。 */
export const isWorking = (delegation: Delegation | undefined) =>
  delegation?.status === "running" || delegation?.status === "waiting";

export type Message = {
  id: string;
  role: "user" | "assistant";
  content: string;
  createdAt: string;
  /** 添付があれば、contentは空のことがある。 */
  attachments?: Attachment[];
  delegation?: Delegation;
};

export type SessionSummary = {
  id: string;
  title: string;
  pinned: boolean;
  createdAt: string;
  updatedAt: string;
};

export type Session = SessionSummary & { messages: Message[]; repository?: CodeRepository };

export type Model = {
  /** 空文字なら手元のモデルがなく、すべての発言にClaudeが答える。 */
  name: string;
};

export const getModel = () => requestJson<Model>("/api/model");

export const listSessions = () => requestJson<SessionSummary[]>("/api/sessions");

export const getSession = (id: string) =>
  requestJson<Session>(`/api/sessions/${encodeURIComponent(id)}`);

export const createSession = () => requestJson<Session>("/api/sessions", { method: "POST" });

export const setSessionPinned = (id: string, pinned: boolean) =>
  requestJson<SessionSummary>(
    `/api/sessions/${encodeURIComponent(id)}`,
    jsonBody("PATCH", { pinned }),
  );
