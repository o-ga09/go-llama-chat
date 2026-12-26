import { requestJson } from "./client";
import type { Attachment } from "./sessions";

/** 1ファイルの上限。サーバー側の maxAttachmentBytes と揃える。 */
export const MAX_ATTACHMENT_BYTES = 200 * 1024 * 1024;

const attachmentsUrl = (sessionId: string) =>
  `/api/sessions/${encodeURIComponent(sessionId)}/attachments`;

export const attachmentUrl = (sessionId: string, id: string) =>
  `${attachmentsUrl(sessionId)}/${encodeURIComponent(id)}`;

/** ファイルを会話に保存する。発言と一緒に送るまで、会話には現れない。 */
export async function uploadAttachment(sessionId: string, file: File): Promise<Attachment> {
  const { id } = await requestJson<{ id: string }>(
    `${attachmentsUrl(sessionId)}?name=${encodeURIComponent(file.name)}`,
    { method: "POST", body: file },
  );
  return { id, name: file.name, mediaType: file.type || "application/octet-stream", file };
}
