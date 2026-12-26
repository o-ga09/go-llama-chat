import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "./api/sessions";
import { App } from "./App";

const NOW = new Date().toISOString();

function sessionOf(id: string, title: string, overrides: Partial<Session> = {}): Session {
  return { id, title, pinned: false, createdAt: NOW, updatedAt: NOW, messages: [], ...overrides };
}

/** 本物のサーバーと同じAPIを、メモリ上で再現する。 */
class FakeServer {
  sessions: Session[] = [];
  down = false;
  private stream?: ReadableStreamDefaultController<Uint8Array>;
  private reply = "";
  private active?: Session;

  fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    if (this.down) throw new TypeError("Failed to fetch");
    const path = String(input);
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(init.body as string) : undefined;
    const session = this.sessions.find((s) => path.endsWith(s.id));

    if (path === "/api/model") return Response.json({ name: "test-model" });
    if (path === "/api/sessions" && method === "GET") return Response.json(this.sessions);
    if (path === "/api/sessions" && method === "POST") {
      const created = sessionOf(`s${this.sessions.length + 1}`, "新しい会話");
      this.sessions = [created, ...this.sessions];
      return Response.json(created, { status: 201 });
    }
    if (path === "/api/chat") {
      this.active = this.sessions.find((s) => s.id === body.id)!;
      const text = body.messages[0].parts[0].text;
      this.append("user", text);
      this.active.title = text;
      this.reply = "";
      return new Response(
        new ReadableStream<Uint8Array>({
          start: (controller) => {
            this.stream = controller;
            init?.signal?.addEventListener("abort", () =>
              controller.error(new DOMException("aborted", "AbortError")),
            );
          },
        }),
      );
    }
    if (session && method === "PATCH") {
      session.pinned = body.pinned;
      return Response.json(session);
    }
    return session
      ? Response.json(session)
      : Response.json({ error: "not found" }, { status: 404 });
  };

  private append(role: "user" | "assistant", content: string) {
    const id = `${this.active!.id}-m${this.active!.messages.length}`;
    this.active!.messages = [...this.active!.messages, { id, role, content, createdAt: NOW }];
  }

  private emit(event: object | string) {
    const data = typeof event === "string" ? event : JSON.stringify(event);
    this.stream!.enqueue(new TextEncoder().encode(`data: ${data}\n\n`));
  }

  delta(delta: string) {
    this.reply += delta;
    this.emit({ type: "text-delta", id: "text", delta });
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
}

let server: FakeServer;

beforeEach(() => {
  server = new FakeServer();
  vi.spyOn(globalThis, "fetch").mockImplementation(server.fetch);
});

const composer = () => screen.getByRole("textbox", { name: "メッセージ" });
const section = (name: string) => within(screen.getByRole("region", { name }));

async function send(text: string) {
  await userEvent.type(composer(), text);
  await userEvent.keyboard("{Control>}{Enter}{/Control}");
}

describe("App", () => {
  it("新しい会話で送信すると、応答が逐次表示され、一覧に現れる", async () => {
    render(<App />);
    expect(screen.getByRole("heading", { name: "go-llama-chat" })).toBeVisible();

    await send("やあ");
    await waitFor(() => server.delta("こんに"));
    expect(await screen.findByText("こんに")).toBeVisible();
    server.delta("ちは **太字**");
    expect(await screen.findByText("太字")).toHaveProperty("tagName", "STRONG");
    expect(screen.getByRole("button", { name: "停止" })).toBeEnabled();

    server.finish();
    expect(await screen.findByRole("button", { name: "送信" })).toBeInTheDocument();
    expect(await section("最近の更新").findByText("やあ")).toBeVisible();
    expect(screen.getByRole("heading", { name: "やあ" })).toBeVisible();
    expect(composer()).toHaveValue("");
  });

  it("Enterだけでは送信せず改行する", async () => {
    render(<App />);
    await userEvent.type(composer(), "一行目{Enter}二行目");
    expect(composer()).toHaveValue("一行目\n二行目");
    expect(server.sessions).toHaveLength(0);
  });

  it("保存済みの会話を開いて続きを送れる", async () => {
    server.sessions = [
      sessionOf("s1", "過去の会話", {
        messages: [{ id: "m1", role: "user", content: "前の発言", createdAt: NOW }],
      }),
    ];
    render(<App />);

    await userEvent.click(await screen.findByRole("button", { name: /過去の会話/ }));
    expect(await screen.findByText("前の発言")).toBeVisible();
    await send("続き");

    await waitFor(() =>
      expect(server.sessions[0]!.messages.map((m) => m.content)).toEqual(["前の発言", "続き"]),
    );
    expect(server.sessions).toHaveLength(1);
  });

  it("ピン留めした会話はピン留め欄へ移る", async () => {
    server.sessions = [sessionOf("s1", "大事な会話")];
    render(<App />);

    await userEvent.click(await screen.findByRole("button", { name: "ピン留めする" }));

    expect(await section("ピン留め").findByText("大事な会話")).toBeVisible();
    expect(section("最近の更新").queryByText("大事な会話")).not.toBeInTheDocument();
  });

  it("停止すると、届いた分の応答を残して送信可能に戻る", async () => {
    render(<App />);
    await send("やあ");
    await waitFor(() => server.delta("途中まで"));
    await screen.findByText("途中まで");

    await userEvent.click(screen.getByRole("button", { name: "停止" }));

    expect(await screen.findByRole("button", { name: "送信" })).toBeInTheDocument();
    expect(screen.getByText("途中まで")).toBeVisible();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("応答の生成に失敗したら理由を表示する", async () => {
    render(<App />);
    await send("やあ");
    await waitFor(() => server.fail("応答の生成に失敗しました"));
    expect(await screen.findByRole("alert")).toHaveTextContent("応答の生成に失敗しました");
  });

  it("サーバーに届かなければ、エラーを表示して下書きを戻す", async () => {
    render(<App />);
    await screen.findByText("test-model");
    server.down = true;
    await send("消えないで");
    expect(await screen.findByRole("alert")).toBeVisible();
    await waitFor(() => expect(composer()).toHaveValue("消えないで"));
  });
});
