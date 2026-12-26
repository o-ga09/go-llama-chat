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
  /** Vaultに保存した先。 */
  savedPath?: string;
  /** 保存しないまま、作業場所がなくなった。 */
  expired?: boolean;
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
  /** 許可を待っている接続。 */
  access?: { id: string; label: string; hosts: string[] };
  startedAt?: string;
  durationMs?: number;
  error?: string;
};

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

export type Session = SessionSummary & { messages: Message[] };

export type Model = { name: string };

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
