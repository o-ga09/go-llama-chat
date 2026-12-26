import { ComposerPrimitive } from "@assistant-ui/react";
import { styled } from "./styled";

export const Welcome = styled(
  "div",
  "flex flex-1 flex-col items-center justify-center gap-7 bg-radial-[at_50%_45%] from-accent-soft to-transparent to-55% px-4 pb-24",
);

export const WelcomeHeading = styled("div", "space-y-2 text-center");

export const WelcomeTitle = styled("h1", "text-3xl font-semibold tracking-tight");

export const WelcomeLead = styled("p", "text-muted");

export const WelcomeComposer = styled("div", "w-full max-w-2xl space-y-3");

export const ComposerRoot = styled(
  ComposerPrimitive.Root,
  "rounded-2xl border border-line bg-canvas shadow-sm focus-within:border-accent data-[target=claude]:border-remote",
);

export const ComposerInput = styled(
  ComposerPrimitive.Input,
  "block w-full resize-none bg-transparent px-4 pt-4 leading-6 outline-none placeholder:text-muted",
);

export const ComposerToolbar = styled("div", "flex items-center gap-1 px-3 pt-1 pb-3");

/** 左に操作を寄せ、送信ボタンを右端に置く。 */
export const ComposerOptions = styled("div", "mr-auto flex min-w-0 items-center gap-1");

const roundButton =
  "inline-flex size-8 shrink-0 items-center justify-center rounded-full bg-ink text-canvas hover:bg-accent disabled:bg-bubble disabled:text-muted";

export const SendButton = styled(ComposerPrimitive.Send, roundButton);

export const StopButton = styled(ComposerPrimitive.Cancel, roundButton);

export const ShortcutHint = styled(
  "p",
  "flex items-center justify-center gap-4 text-xs text-muted",
);

export const Shortcut = styled("span", "inline-flex items-center gap-1");

export const Key = styled(
  "kbd",
  "rounded border border-line bg-canvas px-1.5 py-0.5 font-mono text-[11px]",
);
