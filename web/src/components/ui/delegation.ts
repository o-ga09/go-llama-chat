import { styled } from "./styled";

/** 任せるかの確認や作業の経過など、応答の中に置く枠。 */
export const Card = styled("section", "overflow-hidden rounded-2xl border border-line");

export const CardBody = styled("div", "space-y-4 p-5");

export const CardTitle = styled("h2", "text-base font-semibold");

export const CardNote = styled("p", "text-xs leading-5 text-pretty text-muted");

export const Reason = styled("p", "leading-6 text-pretty");

export const Author = styled("p", "leading-6 font-semibold");

export const AuthorModel = styled("span", "font-normal text-muted");

export const SentFieldset = styled("fieldset", "flex flex-col");

/** 外部に送ることを、ほかと違う色で知らせる。 */
export const SentLegend = styled("legend", "pb-1 text-xs font-semibold text-remote");

export const CheckLabel = styled(
  "label",
  "flex min-h-9 cursor-pointer items-center gap-2.5 has-disabled:cursor-default [&>input]:size-4 [&>input]:shrink-0 [&>input]:accent-ink",
);

export const CheckText = styled("span", "min-w-0 wrap-anywhere");

export const Actions = styled("div", "flex flex-wrap gap-2");

const button =
  "inline-flex min-h-11 items-center justify-center rounded-[10px] disabled:cursor-default disabled:opacity-50";

export const PrimaryButton = styled(
  "button",
  `${button} bg-ink px-5 font-semibold text-canvas hover:bg-accent`,
);

export const SecondaryButton = styled(
  "button",
  `${button} border border-line bg-canvas px-4 font-medium hover:bg-bubble`,
);

export const TextButton = styled(
  "button",
  "inline-flex min-h-11 shrink-0 items-center rounded-md px-2 font-medium text-accent hover:underline",
);

export const CardHeader = styled("div", "flex min-h-12 items-center gap-2 pr-2 pl-4");

export const CardHeading = styled("h2", "min-w-0 flex-1 font-semibold");

export const Elapsed = styled("span", "text-muted tabular-nums");

export const StepList = styled("ol", "space-y-2.5 px-4 pt-1 pb-3.5");

export const StepItem = styled("li", "flex gap-2.5 text-muted aria-[current=step]:text-ink");

export const StepIcon = styled("span", "inline-flex size-5 shrink-0 items-center justify-center");

export const StepSpinner = styled(
  "span",
  "size-3.5 animate-spin rounded-full border-2 border-remote border-t-transparent motion-reduce:animate-none motion-reduce:border-t-remote",
);

export const StepPaused = styled("span", "text-remote");

export const StepFailedMark = styled("span", "text-danger");

export const StepText = styled("span", "flex min-w-0 flex-col gap-0.5 wrap-anywhere");

export const StepCode = styled(
  "code",
  "max-h-32 overflow-y-auto font-mono text-xs leading-5 whitespace-pre-wrap text-muted",
);

export const AccessPanel = styled(
  "div",
  "space-y-3 border-t border-remote-line bg-remote-soft p-4",
);

export const AccessTitle = styled("h3", "font-semibold text-pretty");

export const AccessHosts = styled("p", "text-xs leading-5 wrap-anywhere text-remote");

export const FileRow = styled(
  "div",
  "flex min-h-14 items-center gap-3 border-t border-line py-1 pr-3 pl-4",
);

export const FileInfo = styled("div", "flex min-w-0 flex-1 flex-col");

export const WorkspaceLink = styled(
  "a",
  "font-medium wrap-anywhere underline underline-offset-3 hover:text-accent",
);

export const ExpiredName = styled("span", "wrap-anywhere text-muted");

export const FileNote = styled("span", "text-xs wrap-anywhere text-muted");

export const SavedMark = styled(
  "span",
  "inline-flex shrink-0 items-center gap-1.5 px-1.5 font-medium text-accent",
);

export const FilesFooter = styled("p", "border-t border-line px-4 py-2.5 text-xs text-muted");
