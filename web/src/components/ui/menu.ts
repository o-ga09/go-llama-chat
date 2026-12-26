import { DropdownMenu } from "radix-ui";
import { styled } from "./styled";

export const MenuContent = styled(
  DropdownMenu.Content,
  "z-20 w-(--radix-dropdown-menu-trigger-width) rounded-xl border border-line bg-canvas p-1 shadow-lg",
);

export const MenuItem = styled(
  DropdownMenu.Item,
  "flex cursor-pointer items-center gap-3 rounded-lg px-3 py-2 outline-none select-none data-highlighted:bg-bubble",
);
