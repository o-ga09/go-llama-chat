import type { ExtensionList } from "../api/extensions";
import { extensionHandlers } from "./fakeExtensions";
import { http, HttpResponse } from "msw/http";
import type { ChatTarget, DelegationAnswer } from "../api/chat";
import {
  type Claude,
  type ClaudeSettings,
  type CommandList,
  type DelegationLogEntry,
  type HostGroup,
  isReady,
  type LocalRepository,
  type WarmRequest,
  type LoginMethod,
} from "../api/claude";
import type { GoogleAccount, IconOwner, Profile } from "../api/profile";
import type { Storage } from "../api/storage";
import {
  type Attachment,
  type CodeRepository,
  type Delegation,
  isWorking,
  type Message,
  type Session,
} from "../api/sessions";
import { readyClaude, simulateDownload, simulateLogin } from "./fakeClaude";

const now = () => new Date().toISOString();

const newMessage = (id: string, role: Message["role"], content: string): Message => ({
  id,
  role,
  content,
  createdAt: now(),
});

/** contentsは、ユーザーの発言から始まり交互に並ぶ会話。 */
export function sessionOf(
  id: string,
  title: string,
  contents: string[] = [],
  overrides: Partial<Session> = {},
): Session {
  const messages = contents.map((content, i) =>
    newMessage(`${id}-m${i}`, i % 2 === 0 ? "user" : "assistant", content),
  );
  return {
    id,
    title,
    pinned: false,
    createdAt: now(),
    updatedAt: now(),
    messages,
    ...overrides,
  };
}

/** 発言を末尾に加えるか、同じIDの発言と置き換える。 */
function put(session: Session, message: Message) {
  const exists = session.messages.some((m) => m.id === message.id);
  session.messages = exists
    ? session.messages.map((m) => (m.id === message.id ? message : m))
    : [...session.messages, message];
  session.updatedAt = now();
}

const nextId = ({ id, messages }: Session) => `${id}-m${messages.length}`;

const reasonOf = (attachments: Attachment[]) =>
  attachments.length > 0
    ? "添付ファイルの中身を読む必要がありますが、手元のモデルにはファイル名しか伝わりません。"
    : "";

/** 1回の応答。delta で本文を流すか update で発言を置き換え、finish か fail で終える。 */
export class FakeReply {
  message: Message;
  closed = false;
  private readonly controllers = new Set<ReadableStreamDefaultController<Uint8Array>>();
  /** 最初の接続が開く前に流した分。 */
  private early: Uint8Array[] | undefined = [];
  private readonly session: Session;
  private readonly access = new Map<string, (allow: boolean) => void>();

  constructor(session: Session, message: Message) {
    this.session = session;
    this.message = message;
    if (isWorking(message.delegation)) put(session, message); // 開き直した画面からも見える
  }

  /** 経過を受け取る接続を開く。作業の途中から受け取るときは、いまの状態から始める。 */
  connect(resume = false): ReadableStream<Uint8Array> {
    let opened: ReadableStreamDefaultController<Uint8Array>;
    return new ReadableStream({
      start: (controller) => {
        opened = controller;
        this.controllers.add(controller);
        for (const chunk of this.early ?? []) controller.enqueue(chunk);
        this.early = undefined;
        if (this.closed) this.disconnect();
        else if (resume) this.update({});
      },
      cancel: () => {
        this.controllers.delete(opened);
        // 手元のモデルは、接続が切れると生成をやめる。届いた分は履歴に残す。Claudeの作業は続く。
        if (!this.message.delegation) this.save();
      },
    });
  }

  /** 接続だけが切れたことにする。 */
  disconnect() {
    for (const controller of this.controllers) controller.close();
    this.controllers.clear();
  }

  /** Claudeの作業を止める。 */
  stop() {
    const { delegation } = this.message;
    if (this.closed || !isWorking(delegation)) return;
    const steps = delegation!.steps?.map((step) =>
      step.status === "running" ? { ...step, status: "failed" as const } : step,
    );
    this.update({ delegation: { ...delegation!, status: "stopped", access: undefined, steps } });
    this.finish();
    for (const answer of this.access.values()) answer(false);
  }

  belongsTo(sessionId: string) {
    return this.session.id === sessionId;
  }

  /** 会話で扱っているリポジトリ。 */
  get repository() {
    return this.session.repository;
  }

  delta(delta: string) {
    this.message = { ...this.message, content: this.message.content + delta };
    this.emit({ type: "text-delta", id: "text", delta });
  }

  update(changes: Partial<Message>) {
    this.message = { ...this.message, ...changes };
    if (isWorking(this.message.delegation)) put(this.session, this.message);
    this.emit({ type: "data-message", data: this.message });
  }

  /** 接続の許可を求め、画面からの返事を待つ。 */
  askAccess(group: HostGroup): Promise<boolean> {
    return new Promise((resolve) => this.access.set(group.id, resolve));
  }

  answerAccess(id: string, allow: boolean) {
    const answer = this.access.get(id);
    this.access.delete(id);
    answer?.(allow);
    return answer !== undefined;
  }

  finish() {
    this.save();
    this.emit("[DONE]");
    this.disconnect();
  }

  fail(errorText: string) {
    this.save();
    this.emit({ type: "error", errorText });
    this.disconnect();
  }

  private save() {
    this.closed = true;
    if (this.message.content || this.message.delegation) put(this.session, this.message);
  }

  private emit(event: object | "[DONE]") {
    const data = typeof event === "string" ? event : JSON.stringify(event);
    const chunk = new TextEncoder().encode(`data: ${data}\n\n`);
    this.early?.push(chunk);
    for (const controller of this.controllers) controller.enqueue(chunk);
  }
}

type Options = {
  sessions?: Session[];
  /** 手元のモデルの名前。空文字なら、すべての発言にClaudeが答える。 */
  model?: string;
  /** 省略するとVault。 */
  storage?: Storage;
  /** 設定すると、画面にGoogle連携が現れる。 */
  googleClientId?: string;
  /** 発言を受け取るたびに呼ばれる。省略した場合は、呼び出し側が reply を操作して応答を進める。 */
  onChat?: (reply: FakeReply, prompt: string) => void;
  /** Claudeの準備の状況と設定。省略すると、準備が済んでいて、確認する設定になる。 */
  claude?: Claude;
  /** Claudeが作業を始めるたびに呼ばれる。省略した場合は、呼び出し側が reply を操作して進める。 */
  onDelegate?: (reply: FakeReply, claude: Claude) => void;
  delegations?: DelegationLogEntry[];
  repositories?: LocalRepository[];
  /** 使えるスラッシュコマンド。省略すると、まだ確かめていない状態になる。 */
  commands?: CommandList;
  /** スキルなど。省略すると、どちらも空になる。 */
  extensions?: ExtensionList;
  /** ブラウザが別のパソコンにあるときのログイン。コードの貼り付けを待つ。 */
  remoteLogin?: boolean;
};

type ChatPart =
  | { type: "text"; text: string }
  | { type: "file"; mediaType: string; filename: string; url: string };

type ChatRequest = {
  id: string;
  target: ChatTarget;
  repository?: CodeRepository;
  messages: { parts: ChatPart[] }[];
};

const stream = (reply: FakeReply, resume = false) =>
  new HttpResponse(reply.connect(resume), { headers: { "Content-Type": "text/event-stream" } });

const notFound = () => HttpResponse.json({ error: "session not found" }, { status: 404 });

/** Goのサーバーと同じAPIをメモリ上で再現する。テストと pnpm dev:mock の両方で使う。 */
export class FakeApi {
  sessions: Session[];
  /** 直近の応答。 */
  reply?: FakeReply;
  readonly claude: Claude;
  commands: CommandList;
  extensions: ExtensionList;
  /** 直近の、提案への返事と接続の許可への返事。 */
  answer?: DelegationAnswer;
  accessAnswer?: { allow: boolean; remember: boolean };
  /** 作業の続きを受け取りに来た回数。 */
  follows = 0;
  loginMethod?: LoginMethod;
  loginCode?: string;
  readonly delegations: DelegationLogEntry[];
  /** 先に起動するように頼まれた内容。 */
  readonly warms: WarmRequest[] = [];
  private readonly model: string;
  private readonly storage: Storage;
  private readonly repositories: LocalRepository[];
  private readonly remoteLogin: boolean;
  private readonly onChat: Options["onChat"];
  private readonly onDelegate: Options["onDelegate"];
  private readonly googleClientId: string;
  private readonly icons: Record<IconOwner, string> = { user: "", agent: "" };
  private google?: GoogleAccount;
  private readonly files = new Map<string, { content: ArrayBuffer; mediaType: string }>();
  private uploadCount = 0;
  private loginCount = 0;

  constructor(options: Options = {}) {
    const {
      sessions = [],
      googleClientId = "",
      claude = readyClaude(),
      delegations = [],
    } = options;
    this.sessions = sessions;
    this.model = options.model ?? "mock-model";
    this.storage = options.storage ?? { name: "Vault", exportsNotes: false };
    this.onChat = options.onChat;
    this.onDelegate = options.onDelegate;
    this.claude = claude;
    this.commands = options.commands ?? { commands: [], ready: false };
    this.extensions = options.extensions ?? { registered: [], copied: [] };
    this.delegations = delegations;
    this.repositories = options.repositories ?? [];
    this.remoteLogin = options.remoteLogin ?? false;
    this.googleClientId = googleClientId;
  }

  private get profile(): Profile {
    return {
      user: { name: this.google?.name ?? "", icon: this.google?.picture || this.icons.user },
      agent: { icon: this.icons.agent },
      google: { clientId: this.googleClientId, linked: this.google !== undefined },
    };
  }

  get handlers() {
    return [
      http.get("/api/model", () => HttpResponse.json({ name: this.model })),
      http.get("/api/storage", () => HttpResponse.json(this.storage)),
      http.get("/api/profile", () => HttpResponse.json(this.profile)),
      http.put<{ owner: IconOwner }, { icon: string }>(
        "/api/profile/icons/:owner",
        async ({ params, request }) => {
          this.icons[params.owner] = (await request.json()).icon;
          return HttpResponse.json(this.profile);
        },
      ),
      http.delete<{ owner: IconOwner }>("/api/profile/icons/:owner", ({ params }) => {
        this.icons[params.owner] = "";
        return HttpResponse.json(this.profile);
      }),
      http.put<never, GoogleAccount>("/api/profile/google", async ({ request }) => {
        this.google = await request.json();
        return HttpResponse.json(this.profile);
      }),
      http.delete("/api/profile/google", () => {
        this.google = undefined;
        return HttpResponse.json(this.profile);
      }),
      http.get("/api/sessions", () =>
        HttpResponse.json(this.sessions.toSorted((a, b) => b.updatedAt.localeCompare(a.updatedAt))),
      ),
      http.post("/api/sessions", () => {
        const created = sessionOf(`s${this.sessions.length + 1}`, "新しい会話");
        this.sessions = [created, ...this.sessions];
        return HttpResponse.json(created, { status: 201 });
      }),
      http.get<{ id: string }>("/api/sessions/:id", ({ params }) => {
        const session = this.find(params.id);
        return session ? HttpResponse.json(session) : notFound();
      }),
      http.patch<{ id: string }, { pinned: boolean }>(
        "/api/sessions/:id",
        async ({ params, request }) => {
          const session = this.find(params.id);
          if (!session) return notFound();
          session.pinned = (await request.json()).pinned;
          return HttpResponse.json(session);
        },
      ),
      http.post<{ id: string }>("/api/sessions/:id/note", ({ params }) =>
        this.storage.exportsNotes && this.find(params.id)
          ? HttpResponse.json({ location: `gs://mock/data/chats/${params.id}.md` })
          : notFound(),
      ),
      http.post<{ id: string }>("/api/sessions/:id/attachments", async ({ params, request }) => {
        if (!this.find(params.id)) return notFound();
        const extension = /\.[a-z0-9]+$/i.exec(new URL(request.url).searchParams.get("name")!);
        const id = `file${++this.uploadCount}${extension?.[0].toLowerCase() ?? ""}`;
        const mediaType = request.headers.get("Content-Type") ?? "";
        this.files.set(id, { content: await request.arrayBuffer(), mediaType });
        return HttpResponse.json({ id }, { status: 201 });
      }),
      http.get<{ attachmentId: string }>(
        "/api/sessions/:id/attachments/:attachmentId",
        ({ params }) => {
          const file = this.files.get(params.attachmentId);
          return file
            ? new HttpResponse(file.content, { headers: { "Content-Type": file.mediaType } })
            : HttpResponse.json({ error: "attachment not found" }, { status: 404 });
        },
      ),
      http.post<never, ChatRequest>("/api/chat", async ({ request }) => {
        const { id, repository, messages, ...options } = await request.json();
        const target = this.model ? options.target : "claude";
        const session = this.find(id);
        if (!session) return notFound();
        const { parts } = messages[0]!;
        const prompt = parts.map((part) => (part.type === "text" ? part.text : "")).join("");
        const attachments = parts.flatMap((part) =>
          part.type === "file"
            ? { id: part.url.split("/").at(-1)!, name: part.filename, mediaType: part.mediaType }
            : [],
        );
        if (session.messages.length === 0) {
          session.title = prompt.trim().split("\n")[0] || attachments[0]!.name;
        }
        if (target === "claude") session.repository ??= repository;
        const sent = newMessage(nextId(session), "user", prompt);
        put(session, attachments.length > 0 ? { ...sent, attachments } : sent);
        const message = newMessage(nextId(session), "assistant", "");
        const delegation = this.decide(target, attachments);
        const reply = this.open(session, delegation ? { ...message, delegation } : message);
        if (delegation?.status === "running") this.onDelegate?.(reply, this.claude);
        else if (!delegation) this.onChat?.(reply, prompt);
        else {
          reply.update({});
          reply.finish();
        }
        return stream(reply);
      }),
      http.post<{ id: string; messageId: string }, DelegationAnswer>(
        "/api/sessions/:id/messages/:messageId/delegation",
        async ({ params, request }) => {
          const session = this.find(params.id);
          const message = session?.messages.find((m) => m.id === params.messageId);
          if (!session || !message?.delegation) return notFound();
          this.answer = await request.json();
          if (this.answer.action === "decline") {
            const { delegation: _, ...rest } = message;
            const reply = this.open(session, { ...rest, content: "" });
            this.onChat?.(reply, session.messages.at(-2)?.content ?? "");
            return stream(reply);
          }
          const delegation = { ...message.delegation, status: "running" as const };
          const reply = this.open(session, { ...message, delegation });
          this.onDelegate?.(reply, this.claude);
          return stream(reply);
        },
      ),
      http.post<{ id: string; messageId: string }, { paths: string[] }>(
        "/api/sessions/:id/messages/:messageId/files",
        async ({ params, request }) => {
          const session = this.find(params.id);
          const message = session?.messages.find((m) => m.id === params.messageId);
          if (!session || !message?.delegation) return notFound();
          const { paths } = await request.json();
          const files = message.delegation.files?.map((file) =>
            paths.includes(file.path)
              ? { ...file, savedPath: `Claude/${session.title}/${file.path}` }
              : file,
          );
          const saved = { ...message, delegation: { ...message.delegation, files } };
          put(session, saved);
          return HttpResponse.json(saved);
        },
      ),
      http.get<{ id: string }>("/api/sessions/:id/messages/:messageId/stream", ({ params }) => {
        const working = this.reply && !this.reply.closed && this.reply.belongsTo(params.id);
        if (!working) return notFound();
        this.follows++;
        return stream(this.reply!, true);
      }),
      http.post<{ id: string }>("/api/sessions/:id/stop", ({ params }) => {
        if (this.reply?.belongsTo(params.id)) this.reply.stop();
        return new HttpResponse(null, { status: 202 });
      }),
      http.post<{ id: string; accessId: string }, { allow: boolean; remember: boolean }>(
        "/api/sessions/:id/access/:accessId",
        async ({ params, request }) => {
          this.accessAnswer = await request.json();
          if (!this.reply?.answerAccess(params.accessId, this.accessAnswer.allow))
            return notFound();
          return new HttpResponse(null, { status: 204 });
        },
      ),
      http.post<{ id: string; messageId: string }>(
        "/api/sessions/:id/messages/:messageId/repository",
        ({ params }) => {
          const session = this.find(params.id);
          const message = session?.messages.find((m) => m.id === params.messageId);
          const repository = message?.delegation?.repository;
          if (!session || !message?.delegation || !repository) return notFound();
          const imported = [`claude/${repository.branch}`];
          const delegation = { ...message.delegation, repository: { ...repository, imported } };
          put(session, { ...message, delegation });
          return HttpResponse.json({ ...message, delegation });
        },
      ),
      http.get("/api/repositories", () => HttpResponse.json(this.repositories)),
      http.get("/api/claude/commands", () => HttpResponse.json(this.commands)),
      http.post<never, FakeApi["warms"][number]>("/api/claude/warm", async ({ request }) => {
        this.warms.push(await request.json());
        return new HttpResponse(null, { status: 202 });
      }),
      ...extensionHandlers(this),
      http.get("/api/delegations", () => HttpResponse.json(this.delegations)),
      http.get("/api/claude", () => HttpResponse.json(this.claude)),
      http.put<never, ClaudeSettings>("/api/claude/settings", async ({ request }) => {
        this.claude.settings = await request.json();
        this.claude.allowedHosts = this.claude.allowedHosts.filter(({ id }) =>
          this.claude.settings.allowedHosts.includes(id),
        );
        return HttpResponse.json(this.claude);
      }),
      http.post("/api/claude/environment", () => {
        void simulateDownload(this.claude);
        return HttpResponse.json(this.claude, { status: 202 });
      }),
      http.post<never, { method: LoginMethod }>("/api/claude/login", async ({ request }) => {
        this.loginMethod = (await request.json()).method;
        this.loginCount++;
        if (this.remoteLogin) {
          this.claude.account = { loggedIn: false, pending: true, needsCode: true };
        } else {
          void simulateLogin(this.claude);
        }
        const url = "https://claude.com/mock-login";
        return HttpResponse.json({ url: this.remoteLogin ? `${url}?${this.loginCount}` : url });
      }),
      http.post<never, { code: string }>("/api/claude/login/code", async ({ request }) => {
        const { code } = await request.json();
        if (!/^[^\s#]+#[^\s#]+$/.test(code)) {
          const error =
            "コードが途中で切れています。「#」の後ろも含めて、すべてコピーしてください。";
          return HttpResponse.json({ error }, { status: 400 });
        }
        if (code.startsWith("wrong")) {
          this.claude.account = { loggedIn: false };
          const error = "ログインできませんでした。もう一度ログインしてください。";
          return HttpResponse.json({ error }, { status: 422 });
        }
        this.loginCode = code;
        this.claude.account = readyClaude().account;
        return HttpResponse.json(this.claude);
      }),
      http.delete("/api/claude/login", () => {
        this.claude.account = { loggedIn: false };
        return HttpResponse.json(this.claude);
      }),
    ];
  }

  private open(session: Session, message: Message) {
    this.reply = new FakeReply(session, message);
    return this.reply;
  }

  /** 本物のサーバーの判断のうち、添付と宛先による部分だけを再現する。 */
  private decide(target: ChatTarget, attachments: Attachment[]): Delegation | undefined {
    const { settings } = this.claude;
    const reason = target === "claude" ? undefined : reasonOf(attachments);
    if (target !== "claude" && (!reason || !settings.suggest)) return undefined;
    const asks = target !== "claude" && settings.mode === "manual";
    const status = !isReady(this.claude) ? "setup" : asks ? "proposed" : "running";
    return { id: "delegation", status, reason };
  }

  private find(id: string) {
    return this.sessions.find((s) => s.id === id);
  }
}
