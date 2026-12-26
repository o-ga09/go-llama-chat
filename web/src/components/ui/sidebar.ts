import { styled } from "./styled";

export const SidebarRoot = styled(
  "aside",
  "flex w-64 shrink-0 flex-col border-r border-line bg-sidebar max-md:fixed max-md:inset-y-0 max-md:left-0 max-md:z-10 max-md:shadow-xl",
);

export const SidebarHeader = styled(
  "div",
  "flex h-14 shrink-0 items-center justify-between pr-3 pl-4",
);

export const Brand = styled("p", "flex items-center gap-2 font-semibold");

export const NewChatButton = styled(
  "button",
  "mx-2 flex shrink-0 items-center gap-3 rounded-md px-3 py-2.5 font-medium text-accent hover:bg-accent-soft",
);

export const SidebarScroll = styled("div", "min-h-0 flex-1 overflow-y-auto px-2 pb-4");

export const SessionSection = styled("section", "mt-5");

export const SectionTitle = styled(
  "h2",
  "flex items-center gap-1.5 px-3 pb-1.5 text-xs text-muted",
);

export const SectionEmpty = styled("p", "px-3 py-1.5 text-xs text-muted");

export const SessionItems = styled("ul", "space-y-0.5");

export const SessionItem = styled(
  "li",
  "group relative rounded-md hover:bg-bubble has-aria-[current=true]:bg-accent-soft",
);

export const SessionButton = styled(
  "button",
  "flex w-full items-center gap-3 rounded-md py-2 pr-10 pl-3 text-left [&>svg]:shrink-0",
);

export const SessionText = styled("span", "min-w-0");

export const SessionTitle = styled(
  "span",
  "block truncate group-has-aria-[current=true]:font-semibold",
);

export const SessionTime = styled("time", "block text-xs text-muted");

/** 普段は隠し、行へのホバーかキーボード操作で現れる。ホバーできない端末では常に見せる。 */
export const PinButton = styled(
  "button",
  "absolute top-1/2 right-2 inline-flex size-7 -translate-y-1/2 items-center justify-center rounded-md text-muted opacity-0 group-hover:opacity-100 hover:text-ink focus-visible:opacity-100 pointer-coarse:opacity-100",
);

export const SidebarFooter = styled("div", "shrink-0 border-t border-line p-2");

export const ProfileButton = styled(
  "button",
  "flex w-full items-center gap-3 rounded-lg px-2 py-1.5 text-left hover:bg-bubble data-[state=open]:bg-bubble [&>svg]:shrink-0 [&>svg]:text-muted",
);

export const ProfileName = styled("span", "min-w-0 flex-1 truncate font-medium");
