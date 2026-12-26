import { Popover } from "radix-ui";
import { styled } from "./styled";

export const RepositoryTrigger = styled(
  Popover.Trigger,
  "inline-flex min-h-9 min-w-0 items-center gap-2 rounded-full px-3 text-muted hover:bg-bubble hover:text-ink pointer-coarse:min-h-11 [&>svg]:shrink-0",
);

/** 最初に任せた後は、変えられない。 */
export const RepositoryFixed = styled(
  "span",
  "inline-flex min-h-9 min-w-0 items-center gap-2 px-3 text-muted [&>svg]:shrink-0",
);

export const RepositoryLabel = styled("span", "truncate");

export const RepositoryPanel = styled(
  Popover.Content,
  "z-20 w-80 max-w-[calc(100vw-2rem)] rounded-xl border border-line bg-canvas p-1 shadow-lg",
);

export const RepositorySearch = styled(
  "input",
  "mb-1 min-h-11 w-full rounded-lg border border-line px-3 outline-none placeholder:text-muted focus:border-accent",
);

export const RepositoryList = styled("ul", "max-h-72 overflow-y-auto");

export const RepositoryOption = styled(
  "button",
  "flex min-h-12 w-full flex-col justify-center rounded-lg px-3 py-1.5 text-left hover:bg-bubble aria-pressed:bg-bubble",
);

export const RepositoryName = styled("span", "truncate font-medium");

export const RepositoryPath = styled("span", "truncate text-xs text-muted");

export const RepositoryEmpty = styled("p", "px-3 py-3 text-xs text-muted");
