import { type Attachment, AuiIf, ComposerPrimitive, MessagePrimitive } from "@assistant-ui/react";
import { FileText as FileTextIcon, X } from "lucide-react";
import { useState } from "react";
import { sendsWithoutAsking } from "../api/claude";
import {
  DraftImage,
  DraftItem,
  DraftList,
  DraftNote,
  DraftVideo,
  FileCard,
  FileIcon,
  FileKind,
  FileLink,
  FileName,
  FileText,
  ImageLink,
  RemoveButton,
  SentAttachments,
  SentAudio,
  SentImage,
  SentVideo,
} from "../components/ui/attachments";
import { useChatActions } from "../hooks/useChatActions";
import { useClaude } from "../hooks/useClaude";
import { useObjectUrl } from "../hooks/useObjectUrl";

/** 手元にファイルがある間はそれを、なければサーバー上のURLを表示に使う。 */
function useAttachmentUrl({ file, content }: Attachment) {
  const localUrl = useObjectUrl(file);
  if (file) return localUrl;
  return content?.find((part) => part.type === "file")?.data;
}

const mediaKind = ({ contentType = "" }: Attachment) => contentType.split("/")[0];

/** 拡張子を種類の代わりに見せる。「資料.pdf」なら「PDF」。 */
const extensionLabel = (name: string) => /\.([^.]+)$/.exec(name)?.[1]?.toUpperCase() ?? "ファイル";

function FileSummary({ name }: { name: string }) {
  return (
    <>
      <FileIcon aria-hidden>
        <FileTextIcon size={18} />
      </FileIcon>
      <FileText>
        <FileName>{name}</FileName> <FileKind>{extensionLabel(name)}</FileKind>
      </FileText>
    </>
  );
}

function DraftPreview({ attachment }: { attachment: Attachment }) {
  const { name } = attachment;
  const url = useAttachmentUrl(attachment);
  const [broken, setBroken] = useState(false);
  const kind = broken ? undefined : mediaKind(attachment);
  const onError = () => setBroken(true);

  if (kind === "image") return <DraftImage src={url} alt={name} onError={onError} />;
  if (kind === "video") {
    return <DraftVideo src={url} aria-label={name} muted preload="metadata" onError={onError} />;
  }
  return (
    <FileCard title={name}>
      <FileSummary name={name} />
    </FileCard>
  );
}

/** 入力欄に出す、送信前の添付。 */
export function DraftAttachments() {
  const { target } = useChatActions();
  const claude = useClaude().data;
  // 添付があれば、手元のモデル宛てでもClaudeに任せることになる。
  const toClaude = target === "claude" || (!!claude && sendsWithoutAsking(claude));
  return (
    <AuiIf condition={(s) => s.composer.attachments.length > 0}>
      <DraftList aria-label="送信する添付ファイル">
        <ComposerPrimitive.Attachments>
          {({ attachment }) => (
            <DraftItem>
              <DraftPreview attachment={attachment} />
              <RemoveButton aria-label={`${attachment.name}を取り消す`}>
                <X size={14} />
              </RemoveButton>
            </DraftItem>
          )}
        </ComposerPrimitive.Attachments>
      </DraftList>
      <DraftNote data-target={toClaude ? "claude" : "auto"}>
        {toClaude
          ? "ファイルの中身もClaudeに渡します。"
          : "手元のモデルに伝わるのはファイル名だけです。中身は読み取れません。"}
      </DraftNote>
    </AuiIf>
  );
}

function SentAttachment({ attachment }: { attachment: Attachment }) {
  const { name } = attachment;
  const url = useAttachmentUrl(attachment);
  // HEICのように、ブラウザが表示できない形式もある。
  const [broken, setBroken] = useState(false);
  const kind = broken ? undefined : mediaKind(attachment);
  const onError = () => setBroken(true);

  if (kind === "image") {
    return (
      <ImageLink href={url} target="_blank" rel="noreferrer">
        <SentImage src={url} alt={name} onError={onError} />
      </ImageLink>
    );
  }
  if (kind === "video") {
    return <SentVideo src={url} aria-label={name} controls preload="metadata" onError={onError} />;
  }
  if (kind === "audio") {
    return <SentAudio src={url} aria-label={name} controls preload="metadata" onError={onError} />;
  }
  return (
    <FileLink href={url} target="_blank" rel="noreferrer" title={name}>
      <FileSummary name={name} />
    </FileLink>
  );
}

/** 会話に出す、送信した添付。 */
export function MessageAttachments() {
  return (
    <SentAttachments>
      <MessagePrimitive.Attachments>
        {({ attachment }) => <SentAttachment attachment={attachment} />}
      </MessagePrimitive.Attachments>
    </SentAttachments>
  );
}
