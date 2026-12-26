import { AuiIf, MessagePrimitive, useAuiState } from "@assistant-ui/react";
import { Check, Copy } from "lucide-react";
import remarkGfm from "remark-gfm";
import type { Delegation } from "../api/sessions";
import { Author, AuthorModel } from "../components/ui/delegation";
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
  WorkSections,
} from "../components/ui/thread";
import { MessageAttachments } from "./Attachments";
import { AgentIcon, ClaudeIcon, UserIcon } from "./Avatar";
import {
  DelegationFiles,
  DelegationOffer,
  DelegationOutcome,
  DelegationProgress,
  RepositoryChanges,
} from "./Delegation";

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
  const delegation = useAuiState((s) => s.message.metadata.custom.delegation) as
    | Delegation
    | undefined;
  const offering = delegation?.status === "setup" || delegation?.status === "proposed";
  return (
    <AssistantMessageRoot>
      {delegation && !offering ? <ClaudeIcon /> : <AgentIcon />}
      <AssistantBody>
        {delegation && offering && <Offer delegation={delegation} />}
        {delegation && !offering && <Work delegation={delegation} />}
        {!delegation && <Reply />}
      </AssistantBody>
    </AssistantMessageRoot>
  );
}

function Reply() {
  return (
    <>
      <AuiIf condition={(s) => s.message.status?.type === "running" && !hasText(s.message.content)}>
        <Pending>応答を待っています…</Pending>
      </AuiIf>
      <ReplyText />
    </>
  );
}

function ReplyText() {
  return (
    <>
      <MessagePrimitive.Parts components={{ Text: AssistantText }} />
      <AuiIf condition={(s) => s.message.status?.type !== "running" && hasText(s.message.content)}>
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
    </>
  );
}

function Offer({ delegation }: { delegation: Delegation }) {
  const id = useAuiState((s) => s.message.id);
  // 続きを話した後は、もう返事ができない。
  const answerable = useAuiState((s) => s.message.isLast);
  const request = useAuiState((s) => s.thread.messages[s.message.index - 1]);
  const hasHistory = useAuiState((s) => s.message.index > 1);
  const attachments = (request?.role === "user" ? request.attachments : undefined) ?? [];
  return (
    <DelegationOffer
      messageId={id}
      delegation={delegation}
      attachments={attachments.map(({ id, name, contentType = "" }) => ({
        id,
        name,
        mediaType: contentType,
      }))}
      hasHistory={hasHistory}
      answerable={answerable}
    />
  );
}

function Work({ delegation }: { delegation: Delegation }) {
  const id = useAuiState((s) => s.message.id);
  const answerable = useAuiState((s) => s.message.isLast && !s.thread.isRunning);
  return (
    <WorkSections>
      <Author>
        Claude <AuthorModel>{delegation.model}</AuthorModel>
      </Author>
      <DelegationProgress delegation={delegation} />
      <DelegationOutcome messageId={id} delegation={delegation} answerable={answerable} />
      <ReplyText />
      {delegation.repository && (
        <RepositoryChanges messageId={id} repository={delegation.repository} />
      )}
      {!!delegation.files?.length && <DelegationFiles messageId={id} files={delegation.files} />}
    </WorkSections>
  );
}

const hasText = (content: readonly { type: string; text?: string }[]) =>
  content.some((part) => part.type === "text" && part.text);
