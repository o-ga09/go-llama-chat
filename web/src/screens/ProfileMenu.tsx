import { ChevronsUpDown, Settings } from "lucide-react";
import { DropdownMenu } from "radix-ui";
import { useRef, useState } from "react";
import { MenuContent, MenuItem } from "../components/ui/menu";
import { ProfileButton, ProfileName, SidebarFooter } from "../components/ui/sidebar";
import { useProfile } from "../hooks/useProfile";
import { DEFAULT_USER_NAME, UserIcon } from "./Avatar";
import { SettingsDialog } from "./SettingsDialog";

/** サイドバー下部のユーザー。押すとメニューが開く。 */
export function ProfileMenu() {
  const name = useProfile().data?.user.name || DEFAULT_USER_NAME;
  const trigger = useRef<HTMLButtonElement>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);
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
            <MenuItem onSelect={() => setSettingsOpen(true)}>
              <Settings size={16} /> 設定
            </MenuItem>
          </MenuContent>
        </DropdownMenu.Portal>
      </DropdownMenu.Root>
      {settingsOpen && (
        <SettingsDialog
          onClose={() => {
            setSettingsOpen(false);
            // 開いた時にフォーカスのあったメニュー項目はもうないため、ボタンに戻す。
            trigger.current?.focus();
          }}
        />
      )}
    </SidebarFooter>
  );
}
