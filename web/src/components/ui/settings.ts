import { styled } from "./styled";

export const Dialog = styled(
  "dialog",
  "m-auto w-full max-w-md rounded-2xl border border-line bg-canvas text-ink shadow-xl backdrop:bg-ink/30 max-sm:max-w-[calc(100%-2rem)]",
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

export const SettingsNote = styled("p", "text-xs text-muted");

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
