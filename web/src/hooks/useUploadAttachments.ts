import { useMutation } from "@tanstack/react-query";
import { uploadAttachment } from "../api/attachments";

type UploadInput = { sessionId: string; files: File[] };

/** 発言に添えるファイルをまとめて保存する。1つでも失敗したら全体を失敗とする。 */
export function useUploadAttachments() {
  return useMutation({
    mutationFn: ({ sessionId, files }: UploadInput) =>
      Promise.all(files.map((file) => uploadAttachment(sessionId, file))),
  });
}
