import { ActionBarPrimitive, MessagePrimitive, ThreadPrimitive } from "@assistant-ui/react";
import { MarkdownTextPrimitive } from "@assistant-ui/react-markdown";
import { styled } from "./styled";

export const ThreadRoot = styled(ThreadPrimitive.Root, "relative flex min-h-0 flex-1 flex-col");

export const ThreadViewport = styled(
  ThreadPrimitive.Viewport,
  "min-h-0 flex-1 overflow-y-auto px-4",
);

export const MessageColumn = styled("div", "mx-auto w-full max-w-3xl space-y-8 py-8");

/** 左右の余白2rem分だけ広げ、入力欄の幅を MessageColumn と揃える。 */
export const ThreadFooter = styled(
  "div",
  "relative mx-auto w-full max-w-[50rem] shrink-0 space-y-2 px-4 pb-4",
);

export const ScrollToBottomButton = styled(
  ThreadPrimitive.ScrollToBottom,
  "absolute -top-12 left-1/2 inline-flex -translate-x-1/2 items-center gap-1.5 rounded-full border border-line bg-canvas px-4 py-2 font-medium shadow-md hover:bg-sidebar disabled:invisible",
);

export const UserMessageRoot = styled(MessagePrimitive.Root, "flex justify-end gap-3");

export const UserBubble = styled(
  "div",
  "max-w-[80%] rounded-2xl bg-bubble px-4 py-3 leading-6 wrap-anywhere whitespace-pre-wrap",
);

export const AssistantMessageRoot = styled(MessagePrimitive.Root, "flex gap-3");

export const AssistantBody = styled("div", "min-w-0 flex-1 space-y-2 pt-0.5");

const avatar = "inline-flex size-8 shrink-0 items-center justify-center rounded-full";

export const AgentAvatar = styled("span", `${avatar} bg-accent-soft text-accent`);

/** 吹き出しの1行目と高さの中心を揃える。 */
export const UserAvatar = styled("span", `${avatar} mt-2 bg-bubble text-muted`);

export const MarkdownText = styled(MarkdownTextPrimitive, "markdown");

export const Pending = styled("p", "animate-pulse leading-7 text-muted motion-reduce:animate-none");

export const MessageActions = styled(ActionBarPrimitive.Root, "flex");

export const CopyButton = styled(
  ActionBarPrimitive.Copy,
  "group -ml-2 inline-flex size-8 items-center justify-center rounded-md text-muted hover:bg-bubble hover:text-ink",
);

/** 親のコピーボタンが data-copied を持つ間だけ入れ替わる。 */
export const CopyIdle = styled("span", "group-data-[copied]:hidden");
export const CopyDone = styled("span", "hidden text-accent group-data-[copied]:block");
