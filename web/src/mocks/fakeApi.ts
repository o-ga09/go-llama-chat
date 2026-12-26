import { http, HttpResponse } from "msw/http";
import type { GoogleAccount, IconOwner, Profile } from "../api/profile";
import type { Attachment, Message, Session } from "../api/sessions";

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

function append(
  session: Session,
  role: Message["role"],
  content: string,
  attachments: Attachment[] = [],
) {
  const { id, messages } = session;
  const message = newMessage(`${id}-m${messages.length}`, role, content);
  if (attachments.length > 0) message.attachments = attachments;
  session.messages = [...messages, message];
  session.updatedAt = now();
}

/** 1回の応答。delta で少しずつ流し、finish か fail で終える。 */
export class FakeReply {
  readonly body: ReadableStream<Uint8Array>;
  closed = false;
  private controller!: ReadableStreamDefaultController<Uint8Array>;
  private readonly session: Session;
  private content = "";

  constructor(session: Session) {
    this.session = session;
    this.body = new ReadableStream({
      start: (controller) => {
        this.controller = controller;
      },
      // 画面側で停止したとき。本物のサーバーと同じく、届いた分は履歴に残す。
      cancel: () => this.save(),
    });
  }

  delta(delta: string) {
    this.content += delta;
    this.emit({ type: "text-delta", id: "text", delta });
  }

  finish() {
    this.save();
    this.emit("[DONE]");
    this.controller.close();
  }

  fail(errorText: string) {
    this.save();
    this.emit({ type: "error", errorText });
    this.controller.close();
  }

  private save() {
    this.closed = true;
    if (this.content) append(this.session, "assistant", this.content);
  }

  private emit(event: object | "[DONE]") {
    const data = typeof event === "string" ? event : JSON.stringify(event);
    this.controller.enqueue(new TextEncoder().encode(`data: ${data}\n\n`));
  }
}

type Options = {
  sessions?: Session[];
  /** 設定すると、画面にGoogle連携が現れる。 */
  googleClientId?: string;
  /** 発言を受け取るたびに呼ばれる。省略した場合は、呼び出し側が reply を操作して応答を進める。 */
  onChat?: (reply: FakeReply, prompt: string) => void;
};

type ChatPart =
  | { type: "text"; text: string }
  | { type: "file"; mediaType: string; filename: string; url: string };

type ChatRequest = { id: string; messages: { parts: ChatPart[] }[] };

const notFound = () => HttpResponse.json({ error: "session not found" }, { status: 404 });

/** Goのサーバーと同じAPIをメモリ上で再現する。テストと pnpm dev:mock の両方で使う。 */
export class FakeApi {
  sessions: Session[];
  /** 直近の応答。 */
  reply?: FakeReply;
  private readonly onChat: Options["onChat"];
  private readonly googleClientId: string;
  private readonly icons: Record<IconOwner, string> = { user: "", agent: "" };
  private google?: GoogleAccount;
  private readonly files = new Map<string, { content: ArrayBuffer; mediaType: string }>();
  private uploadCount = 0;

  constructor({ sessions = [], googleClientId = "", onChat }: Options = {}) {
    this.sessions = sessions;
    this.onChat = onChat;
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
      http.get("/api/model", () => HttpResponse.json({ name: "mock-model" })),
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
        const { id, messages } = await request.json();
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
        append(session, "user", prompt, attachments);
        const reply = new FakeReply(session);
        this.reply = reply;
        this.onChat?.(reply, prompt);
        return new HttpResponse(reply.body, { headers: { "Content-Type": "text/event-stream" } });
      }),
    ];
  }

  private find(id: string) {
    return this.sessions.find((s) => s.id === id);
  }
}
