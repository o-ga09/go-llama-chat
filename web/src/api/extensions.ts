import { jsonBody, requestJson } from "./client";

export type ExtensionKind = "skill" | "agent" | "command";

/** スキルと一緒に使うファイル。 */
export type ExtensionFile = {
  path: string;
  size: number;
  executable?: boolean;
  /** Base64。登録済みのファイルでは省かれ、省いたまま送ると前の中身が残る。 */
  data?: string;
};

/** 画面から登録したスキル、エージェント、コマンド。 */
export type Extension = {
  kind: ExtensionKind;
  name: string;
  description: string;
  /** Claudeへの指示。 */
  content: string;
  /** ファイルの先頭に書く、名前と説明のほかの設定（YAML）。 */
  options: string;
  files: ExtensionFile[];
};

/** 普段の設定から写したもの。 */
export type CopiedExtension = {
  kind: ExtensionKind;
  name: string;
  /** 登録したものと名前が重なるため、使わない。 */
  overridden?: boolean;
};

export type ExtensionList = { registered: Extension[]; copied: CopiedExtension[] };

export type ExtensionDraft = Extension & {
  /** 秘密を含みうるため外したファイル。 */
  skipped?: string[];
};

/** 登録済みのものを指す。名前は変えられるため、変える前の名前を使う。 */
export type ExtensionId = Pick<Extension, "kind" | "name">;

const base = "/api/claude/extensions";
const extensionUrl = ({ kind, name }: ExtensionId) => `${base}/${kind}/${encodeURIComponent(name)}`;

export const listExtensions = () => requestJson<ExtensionList>(base);

export const createExtension = (extension: Extension) =>
  requestJson<ExtensionList>(base, jsonBody("POST", extension));

export const updateExtension = (id: ExtensionId, extension: Extension) =>
  requestJson<ExtensionList>(extensionUrl(id), jsonBody("PUT", extension));

export const deleteExtension = (id: ExtensionId) =>
  requestJson<ExtensionList>(extensionUrl(id), { method: "DELETE" });

/** Markdownか、スキルのフォルダーをまとめたzipを読む。登録はしない。 */
export const readExtension = (kind: ExtensionKind, file: File) =>
  requestJson<ExtensionDraft>(`${base}/read?${new URLSearchParams({ kind, name: file.name })}`, {
    method: "POST",
    body: file,
  });
