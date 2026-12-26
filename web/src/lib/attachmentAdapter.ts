import { type AttachmentAdapter, generateId } from "@assistant-ui/react";
import { MAX_ATTACHMENT_BYTES } from "../api/attachments";

async function rejectionReason(file: File) {
  if (file.size > MAX_ATTACHMENT_BYTES) {
    return `「${file.name}」は${MAX_ATTACHMENT_BYTES / 1024 / 1024}MBを超えているため添付できません`;
  }
  try {
    await file.slice(0, 1).arrayBuffer(); // フォルダもファイルとして渡されるが、読むと失敗する
  } catch {
    return `「${file.name}」を読み込めないため添付できません`;
  }
}

/**
 * 選ばれたファイルを、送信まで入力欄に保持する。
 * 会話がまだ作られていないことがあるため、アップロードは送信時に useChatRuntime が行う。
 */
export const createAttachmentAdapter = (onReject: (reason: string) => void): AttachmentAdapter => ({
  accept: "*",
  async add({ file }) {
    const reason = await rejectionReason(file);
    if (reason) {
      onReject(reason);
      throw new Error(reason);
    }
    return {
      id: generateId(),
      type: "file",
      name: file.name,
      contentType: file.type,
      file,
      status: { type: "requires-action", reason: "composer-send" },
    };
  },
  send: async (attachment) => ({ ...attachment, status: { type: "complete" }, content: [] }),
  remove: async () => {},
});
