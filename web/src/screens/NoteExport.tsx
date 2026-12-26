import { FileDown } from "lucide-react";
import {
  HeaderNote,
  HeaderNoteDetail,
  HeaderNoteError,
  HeaderTools,
  IconButton,
} from "../components/ui/layout";
import { useExportNote, useStorage } from "../hooks/useStorage";

/** 会話のノートを書き出すボタン。いつも書き出している保存先では、何も表示しない。 */
export function NoteExport({ sessionId }: { sessionId: string }) {
  const storage = useStorage();
  const { mutate, data, error, isPending } = useExportNote();
  if (!storage.data?.exportsNotes) return null;
  return (
    <HeaderTools>
      <HeaderNote role="status" title={data?.location}>
        {data && (
          <>
            書き出しました <HeaderNoteDetail>{data.location}</HeaderNoteDetail>
          </>
        )}
      </HeaderNote>
      {error && <HeaderNoteError role="alert">{error.message}</HeaderNoteError>}
      <IconButton
        aria-label="ノートを書き出す"
        title="ノートを書き出す"
        disabled={isPending}
        onClick={() => mutate(sessionId)}
      >
        <FileDown size={18} />
      </IconButton>
    </HeaderTools>
  );
}
