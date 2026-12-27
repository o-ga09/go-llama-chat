import { http, HttpResponse } from "msw/http";
import type { Extension, ExtensionId, ExtensionKind, ExtensionList } from "../api/extensions";
import { sameName } from "../lib/extension";

export const sampleExtensions = (): ExtensionList => ({
  registered: [
    {
      kind: "skill",
      name: "code-review",
      description: "変更した箇所を読み、不具合と直し方を重要な順に挙げる",
      content: "# レビューの進め方\n\n1. mainとの差分を読む\n2. 不具合、読みにくさの順に挙げる",
      options: "allowed-tools: Read, Grep",
      files: [{ path: "references/checklist.md", size: 2048 }],
    },
    {
      kind: "agent",
      name: "proofreader",
      description: "日本語の文章を読み、誤字と読みにくい文を指摘する",
      content: "あなたは校正の担当です。",
      options: "",
      files: [],
    },
  ],
  copied: [
    { kind: "command", name: "changelog" },
    { kind: "skill", name: "code-review", overridden: true },
    { kind: "agent", name: "researcher" },
    { kind: "skill", name: "weekly-report" },
  ],
});

/** Goのサーバーと同じ、スキルなどのAPIを再現する。 */
export function extensionHandlers(api: { extensions: ExtensionList }) {
  const reply = (registered: Extension[], status = 200) => {
    api.extensions = {
      registered: registered.toSorted((a, b) => a.name.localeCompare(b.name)),
      copied: api.extensions.copied.map((c) => ({
        ...c,
        overridden: registered.some((e) => sameName(e, c)),
      })),
    };
    return HttpResponse.json(api.extensions, { status });
  };
  const without = ({ kind, name }: ExtensionId) =>
    api.extensions.registered.filter((e) => e.kind !== kind || e.name !== name);
  const url = "/api/claude/extensions/:kind/:name";
  return [
    http.get("/api/claude/extensions", () => HttpResponse.json(api.extensions)),
    http.post<never, Extension>("/api/claude/extensions", async ({ request }) =>
      reply([...api.extensions.registered, await request.json()], 201),
    ),
    http.put<ExtensionId, Extension>(url, async ({ params, request }) =>
      reply([...without(params), await request.json()]),
    ),
    http.delete<ExtensionId>(url, ({ params }) => reply(without(params))),
    // 中身の読み取りは再現せず、ファイル全体を指示とする。
    http.post("/api/claude/extensions/read", async ({ request }) => {
      const query = new URL(request.url).searchParams;
      const text = await request.text();
      const zip = query.get("name")!.endsWith(".zip");
      return HttpResponse.json({
        kind: query.get("kind") as ExtensionKind,
        name: "meeting-minutes",
        description: "会議の文字起こしを、決定事項と宿題に分けて議事録にまとめる",
        content: zip ? "# 議事録の作り方" : text,
        options: "model: opus",
        files: zip ? [{ path: "templates/minutes.md", size: 5, data: "aGVsbG8=" }] : [],
        skipped: zip ? [".env"] : undefined,
      });
    }),
  ];
}
