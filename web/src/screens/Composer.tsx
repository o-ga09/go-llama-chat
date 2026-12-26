import { AuiIf } from "@assistant-ui/react";
import { ArrowUp, Paperclip, Square } from "lucide-react";
import { AttachButton, AttachmentDropzone, DropGuide } from "../components/ui/attachments";
import {
  ComposerInput,
  ComposerOptions,
  ComposerRoot,
  ComposerToolbar,
  Key,
  SendButton,
  Shortcut,
  ShortcutHint,
  StopButton,
} from "../components/ui/composer";
import { useChatActions } from "../hooks/useChatActions";
import { DraftAttachments } from "./Attachments";
import { CommandMenu, useCommandMenu } from "./CommandMenu";
import { RepositoryPicker } from "./RepositoryPicker";
import { TargetPicker } from "./TargetPicker";

const modifierKey = navigator.userAgent.includes("Mac") ? "⌘" : "Ctrl";

export function Composer({ placeholder }: { placeholder: string }) {
  const { target } = useChatActions();
  const menu = useCommandMenu();
  return (
    <>
      <AttachmentDropzone>
        <CommandMenu {...menu} />
        <ComposerRoot data-target={target}>
          <DraftAttachments />
          <ComposerInput
            aria-label="メッセージ"
            placeholder={placeholder}
            submitMode="ctrlEnter"
            minRows={2}
            maxRows={10}
            autoFocus
            {...menu.inputProps}
          />
          <ComposerToolbar>
            <AttachButton aria-label="ファイルを添付" title="ファイルを添付">
              <Paperclip size={16} />
            </AttachButton>
            <ComposerOptions>
              <TargetPicker />
              {target === "claude" && <RepositoryPicker />}
            </ComposerOptions>
            <AuiIf condition={(s) => !s.thread.isRunning}>
              <SendButton aria-label="送信">
                <ArrowUp size={16} />
              </SendButton>
            </AuiIf>
            <AuiIf condition={(s) => s.thread.isRunning}>
              <StopButton aria-label="停止">
                <Square size={12} fill="currentColor" />
              </StopButton>
            </AuiIf>
          </ComposerToolbar>
        </ComposerRoot>
        <DropGuide>
          <Paperclip size={20} />
          ここにドロップして添付
        </DropGuide>
      </AttachmentDropzone>
      <ShortcutHint>
        <Shortcut>
          <Key>Enter</Key> で改行
        </Shortcut>
        <Shortcut>
          <Key>{modifierKey}</Key>
          <Key>Enter</Key> で送信
        </Shortcut>
      </ShortcutHint>
    </>
  );
}
