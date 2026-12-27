import { RadioGroup, Tabs } from "radix-ui";
import { styled } from "./styled";

export const Dialog = styled(
  "dialog",
  "m-auto w-full max-w-lg rounded-2xl border border-line bg-canvas text-ink shadow-xl backdrop:bg-ink/30 max-sm:max-w-[calc(100%-2rem)]",
);

/** 余白をdialogではなくこちらに持たせ、余白を押しても外側とは見なされないようにする。 */
export const DialogPanel = styled("div", "p-5");

export const DialogHeader = styled("div", "flex items-center justify-between");

export const DialogTitle = styled("h2", "text-base font-semibold");

export const SettingsList = styled("div", "mt-3 space-y-3");

export const SettingsGroup = styled(
  "div",
  "flex items-start gap-4 rounded-xl border border-line p-4",
);

/** 中のアイコンを、発言に付くものより大きく見せる。 */
export const IconPreview = styled("div", "[&>span]:size-14 [&_svg]:size-7");

export const SettingsBody = styled("div", "min-w-0 flex-1 space-y-2");

export const SettingsName = styled("p", "truncate font-semibold");

export const SettingsNote = styled("p", "text-xs text-pretty text-muted");

export const SettingsActions = styled("div", "flex flex-wrap items-center gap-2");

const action =
  "inline-flex h-8 cursor-pointer items-center rounded-md border border-line px-3 text-xs font-medium hover:bg-bubble";

export const ActionButton = styled("button", action);

/** 中のinputを隠し、ラベル全体をボタンとして見せる。 */
export const FileButton = styled(
  "label",
  `${action} has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-accent [&>input]:sr-only`,
);

/** Googleが描画するボタンの高さを確保し、読み込み時のずれを防ぐ。 */
export const GoogleButtonSlot = styled("div", "min-h-8");

export const SettingsTabs = styled(
  Tabs.List,
  "flex gap-3 border-b border-line whitespace-nowrap sm:gap-5",
);

export const SettingsTab = styled(
  Tabs.Trigger,
  "-mb-px min-h-11 border-b-2 border-transparent text-muted hover:text-ink data-[state=active]:border-ink data-[state=active]:font-semibold data-[state=active]:text-ink",
);

export const ClaudeSections = styled("div", "space-y-6 pt-5");

/** 左に説明、右に操作を置く1行。狭ければ折り返す。 */
export const SettingRow = styled("div", "flex flex-wrap items-center gap-x-4 gap-y-2");

export const SettingText = styled("div", "min-w-0 flex-[1_1_15rem] space-y-0.5");

export const SettingTitle = styled("h3", "font-semibold");

/** 説明の下に、幅いっぱいに置く入力欄とボタン。 */
export const CodeForm = styled("form", "flex w-full flex-wrap gap-2");

export const CodeInput = styled(
  "input",
  "min-h-11 min-w-0 flex-[1_1_12rem] rounded-[10px] border border-line bg-canvas px-3 font-mono outline-none placeholder:font-sans placeholder:text-muted focus:border-accent",
);

export const DownloadProgress = styled("progress", "h-2 w-32 accent-accent");

export const ModeOptions = styled(RadioGroup.Root, "flex flex-col");

export const ModeOption = styled("label", "flex min-h-12 cursor-pointer items-center gap-3");

export const ModeRadio = styled(
  RadioGroup.Item,
  "flex size-4 shrink-0 items-center justify-center rounded-full border border-muted data-[state=checked]:border-ink",
);

export const ModeDot = styled(RadioGroup.Indicator, "size-2 rounded-full bg-ink");

export const ModeText = styled("span", "flex flex-col");

export const ModeNote = styled(
  "span",
  "text-xs leading-4 text-muted data-[remote=true]:text-remote",
);

export const Select = styled(
  "select",
  "min-h-11 rounded-[10px] border border-line bg-canvas px-3 hover:bg-sidebar",
);

export const TextLink = styled("a", "text-accent underline underline-offset-2");
