import { useId, useState } from "react";
import type { AccessKind } from "../api/sessions";
import {
  type Claude,
  type ClaudeMode,
  type ClaudeSettings as Settings,
  type LoginMethod,
  logoutClaude,
  prepareClaude,
  submitLoginCode,
  updateClaudeSettings,
} from "../api/claude";
import { Actions, PrimaryButton, SecondaryButton } from "../components/ui/delegation";
import { Alert } from "../components/ui/layout";
import {
  ClaudeSections,
  CodeForm,
  CodeInput,
  DownloadProgress,
  ModeDot,
  ModeNote,
  ModeOption,
  ModeOptions,
  ModeRadio,
  ModeText,
  Select,
  SettingRow,
  SettingsNote,
  SettingText,
  SettingTitle,
  TextLink,
} from "../components/ui/settings";
import { CheckLabel, CheckText } from "../components/ui/delegation";
import { useClaude, useLoginClaude, useUpdateClaude } from "../hooks/useClaude";
import { useClaudeOnly } from "../hooks/useSessions";

export function ClaudeSettings() {
  const { data: claude, error: loadError } = useClaude();
  const { mutate: update, error: updateError } = useUpdateClaude();
  const claudeOnly = useClaudeOnly();
  const error = updateError ?? loadError;
  const change = (changes: Partial<Settings>) =>
    claude && update(() => updateClaudeSettings({ ...claude.settings, ...changes }));
  return (
    <ClaudeSections>
      {error && <Alert role="alert">{error.message}</Alert>}
      {claude && (
        <>
          <EnvironmentRow
            environment={claude.environment}
            onPrepare={() => update(prepareClaude)}
          />
          {claude.environment.state === "ready" && (
            <AccountRow account={claude.account} onLogout={() => update(logoutClaude)} />
          )}
          <ModeSection mode={claude.settings.mode} onChange={(mode) => change({ mode })} />
          {!claudeOnly && (
            <CheckLabel>
              <input
                type="checkbox"
                checked={claude.settings.suggest}
                onChange={(event) => change({ suggest: event.target.checked })}
              />
              <CheckText>
                手元のモデルでは難しいとき、Claudeに任せる
                <SettingsNote>外すと、宛先でClaudeを選んだときだけ使います</SettingsNote>
              </CheckText>
            </CheckLabel>
          )}
          <ModelRow model={claude.settings.model} onChange={(model) => change({ model })} />
          {claude.settings.mode === "manual" && (
            <AllowedHosts
              groups={claude.allowedHosts}
              onRemove={(id) =>
                change({ allowedHosts: claude.settings.allowedHosts.filter((h) => h !== id) })
              }
            />
          )}
        </>
      )}
    </ClaudeSections>
  );
}

const megabytes = (bytes = 0) => Math.round(bytes / 1024 / 1024);

type EnvironmentRowProps = { environment: Claude["environment"]; onPrepare: () => void };

function EnvironmentRow({ environment, onPrepare }: EnvironmentRowProps) {
  const { state, version, hostClaude, loadedBytes = 0, totalBytes = 0, failed } = environment;
  const downloading = totalBytes > 0 && loadedBytes < totalBytes;
  const note = {
    empty: hostClaude
      ? "Linuxと道具を入れます。約300MBです。Claude Codeは、入っているものを使います。"
      : "Linux、道具、Claude Codeを入れます。450〜610MBほどです。",
    preparing: downloading
      ? `${megabytes(loadedBytes)} / ${megabytes(totalBytes)}MB`
      : "準備しています…",
    ready: hostClaude
      ? "準備できています。入っているClaude Codeを使います。"
      : `準備できています。Claude Code ${version}`,
  }[state];
  return (
    <SettingRow>
      <SettingText>
        <SettingTitle>作業環境</SettingTitle>
        <SettingsNote>{note}</SettingsNote>
        {failed && (
          <Alert role="alert">
            ダウンロードできませんでした。通信を確かめて、もう一度お試しください。
          </Alert>
        )}
      </SettingText>
      {state === "empty" && <PrimaryButton onClick={onPrepare}>ダウンロード</PrimaryButton>}
      {state === "preparing" && (
        <DownloadProgress
          aria-label="準備の進み具合"
          {...(downloading && { max: totalBytes, value: loadedBytes })}
        />
      )}
      {state === "ready" && !hostClaude && (
        <SecondaryButton onClick={onPrepare}>更新を確認</SecondaryButton>
      )}
    </SettingRow>
  );
}

type AccountRowProps = { account: Claude["account"]; onLogout: () => void };

/**
 * Claude Codeの /login と同じく、ブラウザで認証する。
 * サーバーが別のパソコンにあると認証の結果が届かないため、表示されたコードを貼り付けてもらう。
 */
function AccountRow({ account, onLogout }: AccountRowProps) {
  const { mutateAsync: login, isPending, error: loginError } = useLoginClaude();
  const code = useUpdateClaude();
  const [page, setPage] = useState<string>();
  const error = loginError ?? code.error;

  const start = async (method: LoginMethod) => {
    code.reset();
    // 応答を待ってから開くとポップアップとして止められるため、先に空のタブを開いておく。
    const tab = window.open("", "_blank");
    if (tab) {
      tab.opener = null;
      // Claude CodeがURLを出すまで、数秒かかる。
      tab.document.body.textContent = "ログイン画面を準備しています…";
    }
    try {
      const { url } = await login(method);
      setPage(url);
      if (tab) tab.location.href = url;
    } catch {
      tab?.close(); // 理由はerrorとして表示する
    }
  };

  if (account.loggedIn) {
    return (
      <SettingRow>
        <SettingText>
          <SettingTitle>アカウント</SettingTitle>
          <SettingsNote>
            {[account.email ?? "ログインしています", account.plan].filter(Boolean).join("、")}
          </SettingsNote>
        </SettingText>
        <SecondaryButton onClick={onLogout}>ログアウト</SecondaryButton>
      </SettingRow>
    );
  }
  return (
    <SettingRow>
      <SettingText>
        <SettingTitle>アカウント</SettingTitle>
        {account.pending ? (
          <SettingsNote>
            {account.needsCode
              ? "開いたページで認証し、表示されたコードを貼り付けてください。"
              : "ブラウザでの認証を待っています。"}
            {page && (
              <TextLink href={page} target="_blank" rel="noreferrer">
                開かないときはこちら
              </TextLink>
            )}
          </SettingsNote>
        ) : (
          <SettingsNote>Claude Codeの /login と同じ画面がブラウザで開きます</SettingsNote>
        )}
        {error && <Alert role="alert">{error.message}</Alert>}
      </SettingText>
      <Actions>
        {account.pending ? (
          <SecondaryButton disabled={isPending} onClick={() => start("claudeai")}>
            やり直す
          </SecondaryButton>
        ) : (
          <PrimaryButton disabled={isPending} onClick={() => start("claudeai")}>
            Claudeにログイン
          </PrimaryButton>
        )}
        {!account.pending && (
          <SecondaryButton disabled={isPending} onClick={() => start("console")}>
            APIの従量課金を使う
          </SecondaryButton>
        )}
      </Actions>
      {account.needsCode && (
        <LoginCodeForm
          key={page} // やり直したら、前のコードを消す
          disabled={code.isPending || isPending}
          onSubmit={(value) => code.mutate(() => submitLoginCode(value))}
        />
      )}
    </SettingRow>
  );
}

type LoginCodeFormProps = { disabled: boolean; onSubmit: (code: string) => void };

function LoginCodeForm({ disabled, onSubmit }: LoginCodeFormProps) {
  const [code, setCode] = useState("");
  return (
    <CodeForm
      onSubmit={(event) => {
        event.preventDefault();
        onSubmit(code.trim());
      }}
    >
      <CodeInput
        aria-label="ログインのコード"
        placeholder="コードを貼り付け"
        autoComplete="off"
        spellCheck={false}
        value={code}
        onChange={(event) => setCode(event.target.value)}
      />
      <PrimaryButton type="submit" disabled={disabled || !code.trim()}>
        ログインを完了
      </PrimaryButton>
    </CodeForm>
  );
}

type ModeChoice = {
  value: ClaudeMode;
  name: string;
  note: string;
  /** 手元のモデルがないときの説明。 */
  claudeOnlyNote?: string;
  remote?: boolean;
};

const modes: ModeChoice[] = [
  {
    value: "manual",
    name: "確認する",
    note: "任せる前と、新しい相手に接続する前に尋ねます",
    claudeOnlyNote: "新しい相手に接続する前に尋ねます",
  },
  {
    value: "auto",
    name: "Auto",
    note: "尋ねずに送ります。危険な操作はClaude Codeが自動で判定して止めます",
    remote: true,
  },
  {
    value: "bypassPermissions",
    name: "Bypass Permissions",
    note: "尋ねずに送ります。自動の判定もしません",
    remote: true,
  },
];

type ModeSectionProps = { mode: ClaudeMode; onChange: (mode: ClaudeMode) => void };

function ModeSection({ mode, onChange }: ModeSectionProps) {
  const id = useId();
  const claudeOnly = useClaudeOnly();
  return (
    <div>
      <SettingTitle id={id}>確認の仕方</SettingTitle>
      <ModeOptions
        aria-labelledby={id}
        value={mode}
        onValueChange={(value) => onChange(value as ClaudeMode)}
      >
        {modes.map(({ value, name, note, claudeOnlyNote, remote }) => (
          <ModeOption key={value}>
            <ModeRadio value={value} aria-label={name}>
              <ModeDot />
            </ModeRadio>
            <ModeText>
              {name}
              <ModeNote data-remote={!!remote}>{(claudeOnly && claudeOnlyNote) || note}</ModeNote>
            </ModeText>
          </ModeOption>
        ))}
      </ModeOptions>
    </div>
  );
}

function ModelRow({ model, onChange }: { model: string; onChange: (model: string) => void }) {
  return (
    <SettingRow>
      <SettingText>
        <SettingTitle>モデル</SettingTitle>
      </SettingText>
      <Select
        aria-label="Claudeのモデル"
        value={model}
        onChange={(event) => onChange(event.target.value)}
      >
        <option value="">Claude Codeの既定</option>
        <option value="opus">Opus</option>
        <option value="sonnet">Sonnet</option>
        <option value="haiku">Haiku</option>
      </Select>
    </SettingRow>
  );
}

const kindNotes: Partial<Record<AccessKind | "host", string>> = {
  mcp: "ツールの使用",
  "github-write": "書き込み",
};

type AllowedHostsProps = { groups: Claude["allowedHosts"]; onRemove: (id: string) => void };

function AllowedHosts({ groups, onRemove }: AllowedHostsProps) {
  return (
    <div>
      <SettingTitle>確認せずに許可するもの</SettingTitle>
      <SettingsNote>
        Claudeとの通信は、いつも許可しています。
        {groups.length === 0 && "ほかは、そのつど確認します。"}
      </SettingsNote>
      {groups.map(({ id, kind, label, hosts }) => (
        <SettingRow key={id}>
          <SettingText>
            {label}
            <SettingsNote>{kindNotes[kind ?? "host"] ?? hosts.join("、")}</SettingsNote>
          </SettingText>
          <SecondaryButton aria-label={`${label}の許可を取り消す`} onClick={() => onRemove(id)}>
            取り消す
          </SecondaryButton>
        </SettingRow>
      ))}
    </div>
  );
}
