import { requestJson } from "./client";

/** 会話などの保存先。 */
export type Storage = {
  name: string;
  /** trueなら、会話のノートを求めたときにだけ書き出す。falseなら、いつも書き出している。 */
  exportsNotes: boolean;
};

export const getStorage = () => requestJson<Storage>("/api/storage");

/** 会話をObsidianで読めるノートとして保存先に書き出し、その場所を受け取る。 */
export const exportNote = (sessionId: string) =>
  requestJson<{ location: string }>(`/api/sessions/${encodeURIComponent(sessionId)}/note`, {
    method: "POST",
  });
