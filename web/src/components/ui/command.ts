import { styled } from "./styled";

/** 入力欄のすぐ上に重ねる。 */
export const CommandPanel = styled(
  "div",
  "absolute inset-x-0 bottom-full z-20 mb-2 rounded-xl border border-line bg-canvas p-1 shadow-lg",
);

export const CommandOptions = styled("div", "max-h-64 overflow-y-auto");

export const CommandOption = styled(
  "div",
  "flex min-h-11 cursor-pointer flex-col justify-center rounded-lg px-3 py-1.5 select-none hover:bg-bubble aria-selected:bg-bubble",
);

export const CommandTitle = styled("span", "flex min-w-0 items-baseline gap-2");

export const CommandName = styled("span", "shrink-0 font-mono font-medium");

export const CommandHint = styled("span", "truncate font-mono text-xs text-muted");

export const CommandNote = styled("span", "truncate text-xs text-muted");

export const CommandStatus = styled("p", "px-3 py-3 text-xs text-muted");
