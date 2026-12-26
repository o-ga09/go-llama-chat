import { styled } from "./styled";

export const AppShell = styled("div", "flex h-full");

export const MainPane = styled("main", "flex min-w-0 flex-1 flex-col");

export const PaneHeader = styled(
  "header",
  "flex h-14 shrink-0 items-center gap-3 border-b border-line px-4",
);

export const PaneTitle = styled("h1", "truncate text-base font-semibold");

/** 見出しの右端に置く操作と、その結果。 */
export const HeaderTools = styled("div", "ml-auto flex min-w-0 items-center gap-2");

export const HeaderNote = styled("p", "truncate text-sm text-muted");

/** 狭い画面では、題名を押しつぶすので出さない。 */
export const HeaderNoteDetail = styled("span", "hidden md:inline");

export const HeaderNoteError = styled("p", "truncate text-sm text-danger");

export const IconButton = styled(
  "button",
  "inline-flex size-8 shrink-0 items-center justify-center rounded-md text-muted hover:bg-bubble hover:text-ink",
);

export const Alert = styled("p", "rounded-lg bg-danger-soft px-4 py-2.5 text-danger");
