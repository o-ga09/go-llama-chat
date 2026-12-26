import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw/http";
import { describe, expect, it } from "vitest";
import { App } from "./App";
import { FakeApi, sessionOf } from "./mocks/fakeApi";
import { server } from "./test/server";

const bucket = { name: "Cloud Storage", exportsNotes: true };

function renderApp(storage?: typeof bucket) {
  const session = sessionOf("s1", "過去の会話", ["質問", "回答"]);
  session.messages[1]!.delegation = {
    id: "d",
    status: "done",
    files: [{ path: "graph.png", size: 10 }],
  };
  const api = new FakeApi({ sessions: [session, sessionOf("s2", "別の会話", ["やあ"])], storage });
  server.use(...api.handlers);
  render(<App />);
}

const open = async (name: RegExp) => userEvent.click(await screen.findByRole("button", { name }));

describe("保存先", () => {
  it("Cloud Storageでは、求めたときに会話のノートを書き出す", async () => {
    renderApp(bucket);
    await open(/過去の会話/);
    await open(/ノートを書き出す/);
    const status = () => screen.getByRole("status");
    await waitFor(() =>
      expect(status()).toHaveTextContent("書き出しました gs://mock/data/chats/s1.md"),
    );

    await open(/別の会話/);
    await screen.findByText("やあ");
    expect(status()).toBeEmptyDOMElement();
  });

  it("ノートを書き出せなければ、理由を表示する", async () => {
    renderApp(bucket);
    server.use(
      http.post("/api/sessions/:id/note", () =>
        HttpResponse.json({ error: "internal server error" }, { status: 500 }),
      ),
    );
    await open(/過去の会話/);
    await open(/ノートを書き出す/);
    expect(await screen.findByRole("alert")).toHaveTextContent("internal server error");
  });

  it("作ったファイルの保存先の名前を表示する", async () => {
    renderApp(bucket);
    await open(/過去の会話/);
    const files = within(await screen.findByRole("region", { name: "作ったファイル" }));
    expect(await files.findByRole("button", { name: "すべてCloud Storageに保存" })).toBeVisible();
    expect(files.getByRole("button", { name: "graph.pngをCloud Storageに保存" })).toBeVisible();
  });

  it("Vaultでは、いつもノートがあるため、書き出すボタンを出さない", async () => {
    renderApp();
    await open(/過去の会話/);
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "すべてVaultに保存" })).toBeVisible(),
    );
    expect(screen.queryByRole("button", { name: "ノートを書き出す" })).not.toBeInTheDocument();
  });
});
