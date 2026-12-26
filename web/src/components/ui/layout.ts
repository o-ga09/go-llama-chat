import { styled } from "./styled";

export const AppShell = styled("div", "flex h-full");

export const MainPane = styled("main", "relative flex min-w-0 flex-1 flex-col");

export const PaneHeader = styled(
  "header",
  "flex h-14 shrink-0 items-center gap-3 border-b border-line px-4",
);

export const PaneTitle = styled("h1", "truncate text-base font-semibold");

export const IconButton = styled(
  "button",
  "inline-flex size-8 shrink-0 items-center justify-center rounded-md text-muted hover:bg-bubble hover:text-ink",
);

export const Alert = styled("p", "rounded-lg bg-danger-soft px-4 py-2.5 text-danger");
