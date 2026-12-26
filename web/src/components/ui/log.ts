import { styled } from "./styled";

export const LogPage = styled("div", "min-h-0 flex-1 overflow-y-auto px-4 pt-6 pb-12 md:px-8");

export const LogLead = styled("p", "pb-6 text-muted");

/** 狭い画面では、表の中だけを横にスクロールさせる。 */
export const LogScroll = styled("div", "overflow-x-auto");

export const LogTable = styled("table", "w-full min-w-220 border-collapse text-left");

export const LogHeadCell = styled(
  "th",
  "border-b border-line pr-4 pb-2.5 text-xs font-normal text-muted",
);

export const LogCell = styled("td", "border-b border-line py-3.5 pr-4 align-top wrap-anywhere");

export const LogShortCell = styled(
  "td",
  "border-b border-line py-3.5 pr-4 align-top whitespace-nowrap tabular-nums",
);

export const LogSessionButton = styled(
  "button",
  "text-left font-medium text-accent underline underline-offset-3",
);

export const LogStatus = styled("span", "font-medium data-[status=failed]:text-danger");
