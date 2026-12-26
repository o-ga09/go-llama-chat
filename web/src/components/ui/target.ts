import { DropdownMenu } from "radix-ui";
import { styled } from "./styled";

export const TargetTrigger = styled(
  DropdownMenu.Trigger,
  "inline-flex min-h-9 shrink-0 items-center gap-2 rounded-full bg-bubble px-3 font-medium hover:bg-line data-[target=claude]:bg-remote-soft data-[target=claude]:text-remote pointer-coarse:min-h-11 [&>svg]:shrink-0",
);

/** 相手が1つしかなく、選べないとき。 */
export const FixedTarget = styled(
  "span",
  "inline-flex min-h-9 shrink-0 items-center gap-2 px-2 font-medium text-remote [&>svg]:shrink-0",
);

export const TargetLabel = styled("span", "truncate");

export const TargetMenu = styled(
  DropdownMenu.Content,
  "z-20 w-72 rounded-xl border border-line bg-canvas p-1 shadow-lg",
);

export const TargetItem = styled(
  DropdownMenu.RadioItem,
  "flex min-h-14 cursor-pointer items-center gap-3 rounded-lg px-3 py-2 outline-none select-none data-highlighted:bg-bubble data-[state=checked]:bg-bubble [&>svg]:shrink-0",
);

export const TargetText = styled("span", "flex min-w-0 flex-col");

export const TargetName = styled("span", "font-semibold");

export const TargetNote = styled("span", "truncate text-xs text-muted");

export const LocalMark = styled("span", "text-accent");

export const ClaudeMark = styled("span", "text-remote");
