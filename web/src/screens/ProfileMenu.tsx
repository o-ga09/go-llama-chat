import { ChevronsUpDown, Cloud, Settings } from "lucide-react";
import { DropdownMenu } from "radix-ui";
import { useRef } from "react";
import { MenuContent, MenuItem } from "../components/ui/menu";
import { ProfileButton, ProfileName, SidebarFooter } from "../components/ui/sidebar";
import { useChatActions } from "../hooks/useChatActions";
import { useProfile } from "../hooks/useProfile";
import { DEFAULT_USER_NAME, UserIcon } from "./Avatar";

/** サイドバー下部のユーザー。押すとメニューが開く。 */
export function ProfileMenu({ onOpenLog }: { onOpenLog: () => void }) {
  const name = useProfile().data?.user.name || DEFAULT_USER_NAME;
  const trigger = useRef<HTMLButtonElement>(null);
  const { openSettings } = useChatActions();
  return (
    <SidebarFooter>
      <DropdownMenu.Root>
        <DropdownMenu.Trigger asChild>
          <ProfileButton ref={trigger} aria-label={`${name}のメニュー`}>
            <UserIcon />
            <ProfileName>{name}</ProfileName>
            <ChevronsUpDown size={16} />
          </ProfileButton>
        </DropdownMenu.Trigger>
        <DropdownMenu.Portal>
          <MenuContent side="top" sideOffset={8}>
            <MenuItem onSelect={onOpenLog}>
              <Cloud size={16} /> 委任の記録
            </MenuItem>
            <MenuItem onSelect={() => openSettings("profile", trigger.current)}>
              <Settings size={16} /> 設定
            </MenuItem>
          </MenuContent>
        </DropdownMenu.Portal>
      </DropdownMenu.Root>
    </SidebarFooter>
  );
}
