import { AttachmentPrimitive, ComposerPrimitive } from "@assistant-ui/react";
import { styled } from "./styled";

/** ファイルを受け付ける範囲。入力欄だけを囲む。 */
export const AttachmentDropzone = styled(
  ComposerPrimitive.AttachmentDropzone,
  "group/drop relative",
);

/** ファイルをドラッグしている間だけ、入力欄に重ねる。 */
export const DropGuide = styled(
  "div",
  "pointer-events-none absolute inset-0 z-10 hidden items-center justify-center gap-2 rounded-2xl border-2 border-dashed border-accent bg-accent-soft/95 font-semibold text-accent group-data-dragging/drop:flex",
);

export const AttachButton = styled(
  ComposerPrimitive.AddAttachment,
  "inline-flex size-8 shrink-0 items-center justify-center rounded-full text-muted hover:bg-bubble hover:text-ink",
);

export const DraftList = styled("ul", "flex flex-wrap gap-3 px-4 pt-4");

export const DraftItem = styled("li", "relative");

export const DraftNote = styled(
  "p",
  "px-4 pt-2 text-xs text-muted data-[target=claude]:text-remote",
);

const thumbnail = "size-16 rounded-xl border border-line bg-sidebar object-cover";

export const DraftImage = styled("img", thumbnail);

export const DraftVideo = styled("video", thumbnail);

export const RemoveButton = styled(
  AttachmentPrimitive.Remove,
  "absolute -top-2 -right-2 inline-flex size-6 items-center justify-center rounded-full border border-line bg-canvas text-muted shadow-sm hover:bg-bubble hover:text-ink",
);

export const SentAttachments = styled("div", "flex flex-wrap justify-end gap-2");

export const ImageLink = styled("a", "block");

/** 会話の流れを妨げない大きさにする。元の大きさでは、押して開いた先で見る。 */
export const SentImage = styled(
  "img",
  "max-h-40 min-h-16 max-w-full rounded-xl border border-line object-contain",
);

export const SentVideo = styled(
  "video",
  "max-h-40 max-w-full rounded-xl border border-line bg-ink",
);

export const SentAudio = styled("audio", "w-72 max-w-full");

const card =
  "flex h-16 max-w-64 min-w-0 items-center gap-3 rounded-xl border border-line bg-canvas px-3";

export const FileCard = styled("div", card);

export const FileLink = styled("a", `${card} hover:bg-sidebar`);

export const FileIcon = styled(
  "span",
  "inline-flex size-9 shrink-0 items-center justify-center rounded-lg bg-accent-soft text-accent",
);

export const FileText = styled("span", "flex min-w-0 flex-col");

export const FileName = styled("span", "truncate font-medium");

export const FileKind = styled("span", "truncate text-xs text-muted");
