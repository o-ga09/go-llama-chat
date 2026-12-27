import type { Extension, ExtensionId, ExtensionKind } from "../api/extensions";

type KindText = { name: string; note: string; fileNote: string; accept: string };

export const extensionKinds: Record<ExtensionKind, KindText> = {
  skill: {
    name: "スキル",
    note: "作業の手順や知識です。Claudeが必要なときに使います。/ で呼び出すこともできます。",
    fileNote: "SKILL.mdか、スキルのフォルダーをまとめたzipを読み込めます。",
    accept: ".md,.zip",
  },
  agent: {
    name: "エージェント",
    note: "役割を決めた担当です。Claudeが作業の一部を任せます。",
    fileNote: "エージェントのMarkdownファイルを読み込めます。",
    accept: ".md",
  },
  command: {
    name: "コマンド",
    note: "決まった指示です。/ で呼び出したときに使います。",
    fileNote: "コマンドのMarkdownファイルを読み込めます。",
    accept: ".md",
  },
};

export const blankExtension: Extension = {
  kind: "skill",
  name: "",
  description: "",
  content: "",
  options: "",
  files: [],
};

/** Claude Codeから見て名前が重なるか。スキルとコマンドは、どちらも「/名前」で呼び出す。 */
export const sameName = (a: ExtensionId, b: ExtensionId) =>
  a.name.toLowerCase() === b.name.toLowerCase() && (a.kind === "agent") === (b.kind === "agent");

export type ExtensionErrors = Partial<Record<"name" | "description" | "content", string>>;

/** 送る前に、欄ごとに直せる誤りを見つける。othersは、変更中のものを除いた登録済みのもの。 */
export function checkExtension(extension: Extension, others: ExtensionId[]): ExtensionErrors {
  const errors: ExtensionErrors = {};
  if (!extension.name) errors.name = "名前を入力してください。";
  else if (!/^[a-z0-9]+(-[a-z0-9]+)*$/.test(extension.name))
    errors.name = "半角の英小文字、数字、ハイフンだけで入力してください。";
  else if (others.some((other) => sameName(other, extension)))
    errors.name = "同じ名前のものを登録しています。別の名前にするか、一覧から変更してください。";
  if (!extension.description.trim()) errors.description = "説明を入力してください。";
  if (!extension.content.trim()) errors.content = "Claudeへの指示を入力してください。";
  return errors;
}
