import { http, HttpResponse } from "msw/http";
import type { Message, Session } from "../api/sessions";

const NOW = new Date().toISOString();

export function sessionOf(id: string, title: string, contents: string[] = []): Session {
  const messages = contents.map((content, i): Message => messageOf(`${id}-m${i}`, "user", content));
  return { id, title, pinned: false, createdAt: NOW, updatedAt: NOW, messages };
}

const messageOf = (id: string, role: Message["role"], content: string): Message => ({
  id,
  role,
  content,
  createdAt: NOW,
});

type ChatRequest = { id: string; messages: { parts: { text: string }[] }[] };

const notFound = () => HttpResponse.json({ error: "session not found" }, { status: 404 });

/** Goのサーバーと同じAPIをメモリ上で再現する。応答は delta / finish / fail で1歩ずつ進める。 */
export class FakeApi {
  sessions: Session[];
  private stream?: ReadableStreamDefaultController<Uint8Array>;
  private active?: Session;
  private reply = "";

  constructor(sessions: Session[] = []) {
    this.sessions = sessions;
  }

  get handlers() {
    return [
      http.get("/api/model", () => HttpResponse.json({ name: "test-model" })),
      http.get("/api/sessions", () => HttpResponse.json(this.sessions)),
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
      http.post<never, ChatRequest>("/api/chat", async ({ request }) => {
        const { id, messages } = await request.json();
        this.active = this.find(id);
        if (!this.active) return notFound();
        const text = messages[0]!.parts[0]!.text;
        this.append("user", text);
        this.active.title = text;
        this.reply = "";
        const body = new ReadableStream<Uint8Array>({
          start: (controller) => {
            this.stream = controller;
          },
        });
        return new HttpResponse(body, { headers: { "Content-Type": "text/event-stream" } });
      }),
    ];
  }

  delta(delta: string) {
    this.emit({ type: "text-delta", id: "text", delta });
    this.reply += delta;
  }

  finish() {
    this.append("assistant", this.reply);
    this.emit("[DONE]");
    this.stream!.close();
  }

  fail(errorText: string) {
    this.emit({ type: "error", errorText });
    this.stream!.close();
  }

  private find(id: string) {
    return this.sessions.find((s) => s.id === id);
  }

  private append(role: Message["role"], content: string) {
    const { id, messages } = this.active!;
    this.active!.messages = [...messages, messageOf(`${id}-m${messages.length}`, role, content)];
  }

  private emit(event: object | "[DONE]") {
    const data = typeof event === "string" ? event : JSON.stringify(event);
    this.stream!.enqueue(new TextEncoder().encode(`data: ${data}\n\n`));
  }
}
