import { sessionOf } from "./fakeApi";

const HOUR = 60 * 60 * 1000;

const updatedHoursAgo = (hours: number) => ({
  updatedAt: new Date(Date.now() - hours * HOUR).toISOString(),
});

const markdownSample = `見出し、表、コード、リストの見え方を確認するための会話です。

## 設定の優先順位

| 設定元 | 例 | 優先度 |
| --- | --- | --- |
| 環境変数 | \`GO_LLAMA_CHAT_VAULT\` | 低 |
| CLIフラグ | \`-vault ~/vault\` | 高 |

\`\`\`sh
go run ./cmd/server -vault ~/vault
\`\`\`

1. 保存先がなければ作成します
2. 待ち受けは **127.0.0.1** だけです

> 引用と[リンク](https://example.com)の表示です。`;

const longConversation = Array.from({ length: 30 }, (_, i) =>
  i % 2 === 0 ? `質問 ${i / 2 + 1}` : `回答 ${(i + 1) / 2}`,
);

export const sampleSessions = () => [
  sessionOf("sample-markdown", "Markdownの表示例", ["いろいろな書式で答えて", markdownSample], {
    pinned: true,
    ...updatedHoursAgo(2),
  }),
  sessionOf("sample-long", "スクロールが必要な長い会話", longConversation, updatedHoursAgo(20)),
  sessionOf(
    "sample-title",
    "一行に収まらない長いタイトルは末尾を省略して表示する",
    ["長いタイトルの表示例", "サイドバーと見出しの両方で省略されます。"],
    updatedHoursAgo(75),
  ),
];
