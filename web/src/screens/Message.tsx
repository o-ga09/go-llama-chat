import { AuiIf, MessagePrimitive } from "@assistant-ui/react";
import { Check, Copy, Cpu, User } from "lucide-react";
import remarkGfm from "remark-gfm";
import {
  AgentAvatar,
  AssistantBody,
  AssistantMessageRoot,
  CopyButton,
  CopyDone,
  CopyIdle,
  MarkdownText,
  MessageActions,
  Pending,
  UserAvatar,
  UserBubble,
  UserMessageRoot,
} from "../components/ui/thread";

export function UserMessage() {
  return (
    <UserMessageRoot>
      <UserBubble>
        <MessagePrimitive.Parts />
      </UserBubble>
      <UserAvatar role="img" aria-label="ユーザー">
        <User size={18} />
      </UserAvatar>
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
      <AgentAvatar role="img" aria-label="エージェント">
        <Cpu size={18} />
      </AgentAvatar>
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
