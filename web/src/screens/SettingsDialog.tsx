import { X } from "lucide-react";
import { Tabs } from "radix-ui";
import { type ReactNode, useEffect, useRef } from "react";
import {
  type IconOwner,
  linkGoogleAccount,
  resetIcon,
  setIcon,
  unlinkGoogleAccount,
} from "../api/profile";
import { Alert, IconButton } from "../components/ui/layout";
import {
  ActionButton,
  Dialog,
  DialogHeader,
  DialogPanel,
  DialogTitle,
  FileButton,
  GoogleButtonSlot,
  IconPreview,
  SettingsActions,
  SettingsBody,
  SettingsGroup,
  SettingsList,
  SettingsName,
  SettingsNote,
  SettingsTab,
  SettingsTabs,
} from "../components/ui/settings";
import type { SettingsTabName } from "../hooks/useChatActions";
import { useProfile, useUpdateProfile } from "../hooks/useProfile";
import { type GoogleAccount, renderGoogleButton } from "../lib/google";
import { toIconDataUrl } from "../lib/toIconDataUrl";
import { ClaudeSettings } from "./ClaudeSettings";
import { AGENT_NAME, AgentIcon, DEFAULT_USER_NAME, UserIcon } from "./Avatar";

type Props = { initialTab: SettingsTabName; onClose: () => void };

export function SettingsDialog({ initialTab, onClose }: Props) {
  const dialog = useRef<HTMLDialogElement>(null);
  const pressedOutside = useRef(false);

  useEffect(() => {
    dialog.current?.showModal();
  }, []);

  return (
    <Dialog
      ref={dialog}
      aria-label="設定"
      onClose={onClose}
      // dialog自身がイベントを受け取るのは、外側（::backdrop）を押したとき。
      // 内側で押し始めて外側で離したときは閉じないよう、押し始めた場所も見る。
      onMouseDown={(event) => {
        pressedOutside.current = event.target === event.currentTarget;
      }}
      onClick={(event) => {
        if (pressedOutside.current && event.target === event.currentTarget) dialog.current?.close();
      }}
    >
      <DialogPanel>
        <DialogHeader>
          <DialogTitle>設定</DialogTitle>
          <IconButton aria-label="設定を閉じる" onClick={() => dialog.current?.close()}>
            <X size={18} />
          </IconButton>
        </DialogHeader>
        <Tabs.Root defaultValue={initialTab}>
          <SettingsTabs aria-label="設定の種類">
            <SettingsTab value="profile">名前とアイコン</SettingsTab>
            <SettingsTab value="claude">Claudeへの委任</SettingsTab>
          </SettingsTabs>
          <Tabs.Content value="profile">
            <ProfileSettings />
          </Tabs.Content>
          <Tabs.Content value="claude">
            <ClaudeSettings />
          </Tabs.Content>
        </Tabs.Root>
      </DialogPanel>
    </Dialog>
  );
}

function ProfileSettings() {
  const profile = useProfile();
  const { mutate: update, error } = useUpdateProfile();
  const { user, agent, google } = profile.data ?? {};
  const chooseIcon = (owner: IconOwner) => (file: File) =>
    update(async () => setIcon(owner, await toIconDataUrl(file)));
  const shownError = error ?? profile.error;
  return (
    <SettingsList>
      {shownError && <Alert role="alert">{shownError.message}</Alert>}
      <SettingsGroup role="group" aria-label={DEFAULT_USER_NAME}>
        <IconPreview>
          <UserIcon />
        </IconPreview>
        <SettingsBody>
          <SettingsName>{user?.name || DEFAULT_USER_NAME}</SettingsName>
          {google?.linked ? (
            <>
              <SettingsNote>Googleアカウントの名前とアイコンを使っています</SettingsNote>
              <ActionButton onClick={() => update(unlinkGoogleAccount)}>連携を解除</ActionButton>
            </>
          ) : (
            <IconActions
              customized={!!user?.icon}
              onChoose={chooseIcon("user")}
              onReset={() => update(() => resetIcon("user"))}
            >
              {google?.clientId && (
                <GoogleButton
                  clientId={google.clientId}
                  onAccount={(account) => update(() => linkGoogleAccount(account))}
                />
              )}
            </IconActions>
          )}
        </SettingsBody>
      </SettingsGroup>
      <SettingsGroup role="group" aria-label={AGENT_NAME}>
        <IconPreview>
          <AgentIcon />
        </IconPreview>
        <SettingsBody>
          <SettingsName>{AGENT_NAME}</SettingsName>
          <IconActions
            customized={!!agent?.icon}
            onChoose={chooseIcon("agent")}
            onReset={() => update(() => resetIcon("agent"))}
          />
        </SettingsBody>
      </SettingsGroup>
    </SettingsList>
  );
}

type IconActionsProps = {
  customized: boolean;
  onChoose: (file: File) => void;
  onReset: () => void;
  children?: ReactNode;
};

function IconActions({ customized, onChoose, onReset, children }: IconActionsProps) {
  return (
    <SettingsActions>
      <FileButton>
        画像を選ぶ
        <input
          type="file"
          accept="image/*"
          onChange={(event) => {
            const file = event.target.files?.[0];
            event.target.value = ""; // 同じファイルを選び直しても反応させる
            if (file) onChoose(file);
          }}
        />
      </FileButton>
      {customized && <ActionButton onClick={onReset}>元に戻す</ActionButton>}
      {children}
    </SettingsActions>
  );
}

type GoogleButtonProps = {
  clientId: string;
  onAccount: (account: GoogleAccount) => void;
};

function GoogleButton({ clientId, onAccount }: GoogleButtonProps) {
  const slot = useRef<HTMLDivElement>(null);
  const latestOnAccount = useRef(onAccount);
  useEffect(() => {
    latestOnAccount.current = onAccount;
  });
  useEffect(() => {
    // 読み込めないときは何も表示しない。画像の設定は、Googleにつながらなくても使える。
    renderGoogleButton(slot.current!, clientId, (account) =>
      latestOnAccount.current(account),
    ).catch(console.error);
  }, [clientId]);
  return <GoogleButtonSlot ref={slot} />;
}
