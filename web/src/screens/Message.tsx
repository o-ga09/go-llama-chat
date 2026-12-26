import { AuiIf, MessagePrimitive } from "@assistant-ui/react";
import { Check, Copy } from "lucide-react";
import remarkGfm from "remark-gfm";
import {
  AssistantBody,
  AssistantMessageRoot,
  CopyButton,
  CopyDone,
  CopyIdle,
  MarkdownText,
  MessageActions,
  Pending,
  UserAvatarSlot,
  UserBody,
  UserBubble,
  UserMessageRoot,
} from "../components/ui/thread";
import { MessageAttachments } from "./Attachments";
import { AgentIcon, UserIcon } from "./Avatar";

export function UserMessage() {
  return (
    <UserMessageRoot>
      <UserBody>
        <AuiIf condition={(s) => s.message.role === "user" && !!s.message.attachments?.length}>
          <MessageAttachments />
        </AuiIf>
        <AuiIf condition={(s) => hasText(s.message.content)}>
          <UserBubble>
            <MessagePrimitive.Parts />
          </UserBubble>
        </AuiIf>
      </UserBody>
      <UserAvatarSlot>
        <UserIcon />
      </UserAvatarSlot>
    </UserMessageRoot>
  );
}

const remarkPlugins = [remarkGfm];

function AssistantText() {
  return <MarkdownText remarkPlugins={remarkPlugins} smooth={false} />;
}

export function AssistantMessage() {
  return (
    <AssistantMessageRoot>
      <AgentIcon />
      <AssistantBody>
        <AuiIf
          condition={(s) => s.message.status?.type === "running" && !hasText(s.message.content)}
        >
          <Pending>応答を待っています…</Pending>
        </AuiIf>
        <MessagePrimitive.Parts components={{ Text: AssistantText }} />
        <AuiIf condition={(s) => s.message.status?.type !== "running"}>
          <MessageActions>
            <CopyButton aria-label="応答をコピー">
              <CopyIdle>
                <Copy size={16} />
              </CopyIdle>
              <CopyDone>
                <Check size={16} />
              </CopyDone>
            </CopyButton>
          </MessageActions>
        </AuiIf>
      </AssistantBody>
    </AssistantMessageRoot>
  );
}

const hasText = (content: readonly { type: string; text?: string }[]) =>
  content.some((part) => part.type === "text" && part.text);
