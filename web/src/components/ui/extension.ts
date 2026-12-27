import { styled } from "./styled";

export const Extensions = styled("div", "space-y-6 pt-5");

export const Notice = styled("p", "rounded-lg bg-accent-soft px-4 py-2.5 empty:sr-only");

export const ExtensionList = styled("ul", "mt-2");

export const ExtensionItem = styled("li", "border-t border-line py-3");

export const CopiedItem = styled(
  "li",
  "flex flex-wrap items-baseline gap-x-2 border-t border-line py-2.5 data-[overridden=true]:text-muted",
);

export const ExtensionTitle = styled("p", "flex flex-wrap items-baseline gap-x-2");

export const ExtensionName = styled("span", "font-semibold wrap-anywhere");

export const CopiedName = styled("span", "wrap-anywhere");

export const ExtensionKindName = styled("span", "text-xs text-muted");

export const ExtensionNote = styled("p", "text-xs text-pretty wrap-anywhere");

export const EmptyNote = styled("p", "mt-2 border-t border-line py-4 text-pretty text-muted");

export const DeletePanel = styled("div", "space-y-3 rounded-[10px] bg-danger-soft p-4");

export const DangerButton = styled(
  "button",
  "inline-flex min-h-11 items-center justify-center rounded-[10px] bg-danger px-5 font-semibold text-canvas hover:bg-ink disabled:cursor-default disabled:opacity-50",
);

export const FormHeader = styled("div", "-ml-2 flex items-center gap-2");

export const FormTitle = styled("h2", "text-base font-semibold outline-none");

export const ExtensionForm = styled("form", "space-y-5 pt-3");

/** 中のinputを隠し、ラベル全体をボタンとして見せる。 */
export const FilePicker = styled(
  "label",
  "inline-flex min-h-11 cursor-pointer items-center rounded-[10px] border border-line bg-canvas px-4 font-medium hover:bg-bubble has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-accent has-disabled:cursor-default has-disabled:opacity-50 [&>input]:sr-only",
);

export const KindFieldset = styled("fieldset", "");

export const KindLegend = styled("legend", "font-semibold");

export const KindOptions = styled("div", "flex flex-wrap gap-x-6");

export const KindOption = styled(
  "label",
  "flex min-h-11 cursor-pointer items-center gap-2 [&>input]:size-4 [&>input]:accent-ink",
);

export const Field = styled("div", "flex flex-col gap-1.5");

export const FieldLabel = styled("label", "font-semibold");

const input =
  "w-full rounded-[10px] border border-line bg-canvas px-3 outline-none placeholder:text-muted focus:border-accent aria-invalid:border-danger";

export const TextInput = styled("input", `${input} min-h-11`);

export const TextArea = styled("textarea", `${input} resize-y py-2.5 leading-6`);

export const CodeArea = styled(
  "textarea",
  `${input} resize-y py-2.5 font-mono text-[13px] leading-5 placeholder:font-sans`,
);

export const FieldError = styled("p", "text-xs text-danger");

export const AttachedFiles = styled("ul", "mt-1");

export const AttachedFile = styled("li", "flex min-h-11 items-center gap-3 border-b border-line");

export const AttachedPath = styled("span", "min-w-0 flex-1 font-mono text-[13px] wrap-anywhere");

export const AttachedSize = styled("span", "shrink-0 text-xs text-muted");
