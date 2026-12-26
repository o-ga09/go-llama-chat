import { Check, Pause, X } from "lucide-react";
import { type ReactNode, useState } from "react";
import { isReady, workspaceFileUrl } from "../api/claude";
import {
  type AccessRequest,
  type Attachment,
  type Delegation,
  type DelegationFile,
  type DelegationRepository,
  type DelegationStep,
  isWorking,
} from "../api/sessions";
import {
  AccessHosts,
  AccessPanel,
  AccessTitle,
  Actions,
  Card,
  CardBody,
  CardHeader,
  CardHeading,
  CardNote,
  CardTitle,
  CheckLabel,
  CheckText,
  Elapsed,
  ExpiredName,
  FileInfo,
  FileNote,
  FileRow,
  FilesFooter,
  PrimaryButton,
  Reason,
  SavedMark,
  SecondaryButton,
  SentFieldset,
  SentLegend,
  StepCode,
  StepFailedMark,
  StepIcon,
  StepItem,
  StepList,
  StepPaused,
  StepSpinner,
  StepText,
  TextButton,
  WorkspaceLink,
} from "../components/ui/delegation";
import { Alert } from "../components/ui/layout";
import { useChatActions } from "../hooks/useChatActions";
import { useAnswerAccess, useClaude, useImportRepository, useSaveFiles } from "../hooks/useClaude";
import { useElapsed } from "../hooks/useElapsed";
import { useStorage } from "../hooks/useStorage";
import { useClaudeOnly } from "../hooks/useSessions";
import { formatDuration } from "../lib/duration";
import { formatFileSize } from "../lib/fileSize";

type OfferProps = {
  messageId: string;
  delegation: Delegation;
  /** 依頼した発言の添付。 */
  attachments: Attachment[];
  /** 依頼より前に会話があるか。 */
  hasHistory: boolean;
  /** 続きを話した後は、もう返事ができない。 */
  answerable: boolean;
};

/** Claudeに任せるかの確認。準備ができていなければ、設定を案内する。 */
export function DelegationOffer({ delegation, answerable, ...props }: OfferProps) {
  const { data: claude, error } = useClaude();
  return (
    <>
      {delegation.reason && <Reason>{delegation.reason}</Reason>}
      {!answerable && <CardNote>Claudeには任せませんでした。</CardNote>}
      {answerable && error && <Alert role="alert">{error.message}</Alert>}
      {answerable &&
        claude &&
        (isReady(claude) ? <Proposal {...props} /> : <SetupGuide {...props} />)}
    </>
  );
}

function DeclineButton({ messageId }: { messageId: string }) {
  const { answerDelegation } = useChatActions();
  if (useClaudeOnly()) return null;
  return (
    <SecondaryButton onClick={() => answerDelegation(messageId, { action: "decline" })}>
      手元のモデルで答える
    </SecondaryButton>
  );
}

function SetupGuide({ messageId }: { messageId: string }) {
  const { openSettings } = useChatActions();
  return (
    <Card aria-label="Claudeの設定の案内">
      <CardBody>
        <CardTitle>設定すると、Claudeに任せられます</CardTitle>
        <CardNote>作業環境のダウンロードと、Claudeへのログインが必要です。</CardNote>
        <Actions>
          <PrimaryButton onClick={(event) => openSettings("claude", event.currentTarget)}>
            設定を開く
          </PrimaryButton>
          <DeclineButton messageId={messageId} />
        </Actions>
      </CardBody>
    </Card>
  );
}

function Proposal({
  messageId,
  attachments,
  hasHistory,
}: Pick<OfferProps, "messageId" | "attachments" | "hasHistory">) {
  const { answerDelegation } = useChatActions();
  const [history, setHistory] = useState(true);
  const [excluded, setExcluded] = useState<string[]>([]);
  const start = () =>
    answerDelegation(messageId, {
      action: "start",
      history: hasHistory && history,
      attachments: attachments.map(({ id }) => id).filter((id) => !excluded.includes(id)),
    });
  return (
    <Card aria-label="Claudeへの委任の確認">
      <CardBody>
        <CardTitle>Claudeに任せますか？</CardTitle>
        <SentFieldset>
          <SentLegend>Anthropicに送るもの</SentLegend>
          <CheckLabel>
            <input type="checkbox" checked disabled />
            <CheckText>このメッセージ</CheckText>
          </CheckLabel>
          {hasHistory && (
            <CheckLabel>
              <input
                type="checkbox"
                checked={history}
                onChange={(event) => setHistory(event.target.checked)}
              />
              <CheckText>これまでの会話</CheckText>
            </CheckLabel>
          )}
          {attachments.map(({ id, name }) => (
            <CheckLabel key={id}>
              <input
                type="checkbox"
                checked={!excluded.includes(id)}
                onChange={(event) =>
                  setExcluded(
                    event.target.checked ? excluded.filter((e) => e !== id) : [...excluded, id],
                  )
                }
              />
              <CheckText>{name} の中身</CheckText>
            </CheckLabel>
          ))}
        </SentFieldset>
        <CardNote>
          隔離したLinuxの中で作業します。Vaultやこのパソコンのほかのファイルは見えません。
        </CardNote>
        <Actions>
          <PrimaryButton onClick={start}>Claudeに任せる</PrimaryButton>
          <DeclineButton messageId={messageId} />
        </Actions>
      </CardBody>
    </Card>
  );
}

const headings: Record<Delegation["status"], string> = {
  setup: "",
  proposed: "",
  running: "作業中",
  waiting: "許可待ち",
  done: "完了",
  failed: "途中で止まりました",
  stopped: "停止",
};

/** 作業の経過。終わったら、手順は折りたたむ。 */
export function DelegationProgress({ delegation }: { delegation: Delegation }) {
  const { status, steps = [], access, startedAt, durationMs = 0 } = delegation;
  const { stopping } = useChatActions();
  const active = isWorking(delegation);
  const elapsed = useElapsed(startedAt, active);
  const [opened, setOpened] = useState(false);
  const showSteps = opened || status !== "done";
  if (status === "done" && steps.length === 0) return null; // 起動も作業もせずに答えた
  const toggleLabel =
    status === "done"
      ? opened
        ? "閉じる"
        : "経過を見る"
      : opened
        ? "コマンドを隠す"
        : "コマンドを見る";
  return (
    <Card aria-label="作業の経過">
      <CardHeader>
        <CardHeading aria-live="polite">
          {active && stopping ? "停止しています" : headings[status]}
        </CardHeading>
        <Elapsed>{formatDuration(active ? elapsed : durationMs)}</Elapsed>
        <TextButton aria-expanded={opened} onClick={() => setOpened(!opened)}>
          {toggleLabel}
        </TextButton>
      </CardHeader>
      {showSteps && steps.length > 0 && (
        <StepList>
          {steps.map((step) => (
            <Step key={step.id} step={step} waiting={status === "waiting"} showCode={opened} />
          ))}
        </StepList>
      )}
      {access && <AccessQuestion key={access.id} access={access} />}
    </Card>
  );
}

type StepProps = { step: DelegationStep; waiting: boolean; showCode: boolean };

function Step({ step, waiting, showCode }: StepProps) {
  const running = step.status === "running";
  return (
    <StepItem aria-current={running ? "step" : undefined}>
      <StepIcon>{stepIcon(step.status, waiting)}</StepIcon>
      <StepText>
        {step.label}
        {showCode && step.code && <StepCode>{step.code}</StepCode>}
      </StepText>
    </StepItem>
  );
}

function stepIcon(status: DelegationStep["status"], waiting: boolean): ReactNode {
  if (status === "done") return <Check size={16} role="img" aria-label="完了" />;
  if (status === "failed") {
    return (
      <StepFailedMark>
        <X size={16} role="img" aria-label="できませんでした" />
      </StepFailedMark>
    );
  }
  if (waiting) {
    return (
      <StepPaused>
        <Pause size={16} fill="currentColor" role="img" aria-label="許可待ち" />
      </StepPaused>
    );
  }
  return <StepSpinner role="img" aria-label="実行中" />;
}

const accessTitle = ({ kind, label }: AccessRequest) => {
  if (kind === "mcp") return `「${label}」のツールの使用を許可しますか？`;
  if (kind === "github-write") return "GitHubへの書き込みを許可しますか？";
  return `${label}への接続を許可しますか？`;
};

function AccessQuestion({ access }: { access: AccessRequest }) {
  const { sessionId = "" } = useChatActions();
  const [remember, setRemember] = useState(false);
  const { mutate: answer, isPending, error } = useAnswerAccess();
  return (
    <AccessPanel role="group" aria-label="許可の確認">
      <AccessTitle>{accessTitle(access)}</AccessTitle>
      {access.detail && <StepCode>{access.detail}</StepCode>}
      <AccessHosts>
        {access.hosts.length > 0 && `${access.hosts.join("、")}。`}
        返事があるまで作業は止まっています。
      </AccessHosts>
      <CheckLabel>
        <input
          type="checkbox"
          checked={remember}
          onChange={(event) => setRemember(event.target.checked)}
        />
        <CheckText>次からは確認しない</CheckText>
      </CheckLabel>
      {error && <Alert role="alert">{error.message}</Alert>}
      <Actions>
        <PrimaryButton
          disabled={isPending}
          onClick={() => answer({ sessionId, id: access.id, allow: true, remember })}
        >
          許可する
        </PrimaryButton>
        <SecondaryButton
          disabled={isPending}
          onClick={() => answer({ sessionId, id: access.id, allow: false, remember: false })}
        >
          許可せずに続ける
        </SecondaryButton>
      </Actions>
    </AccessPanel>
  );
}

type OutcomeProps = { messageId: string; delegation: Delegation; answerable: boolean };

/** 途中で終わった作業の理由と、その後の選択肢。 */
export function DelegationOutcome({ messageId, delegation, answerable }: OutcomeProps) {
  const { answerDelegation } = useChatActions();
  const { status, error } = delegation;
  if (status !== "failed" && status !== "stopped") return null;
  return (
    <>
      {error && <Alert role="alert">{error}</Alert>}
      {answerable && (
        <Actions>
          <PrimaryButton onClick={() => answerDelegation(messageId, { action: "resume" })}>
            続きから再開
          </PrimaryButton>
          <DeclineButton messageId={messageId} />
        </Actions>
      )}
    </>
  );
}

export function DelegationFiles({
  messageId,
  files,
}: {
  messageId: string;
  files: DelegationFile[];
}) {
  const { sessionId = "" } = useChatActions();
  const { mutate: save, isPending, error } = useSaveFiles();
  const storageName = useStorage().data?.name ?? "Vault";
  const unsaved = files.filter((f) => !f.savedPath && !f.expired).map((f) => f.path);
  const disappears = files.some((f) => unsaved.includes(f.path) && !f.storedPath);
  const savePaths = (paths: string[]) => save({ sessionId, messageId, paths });
  return (
    <Card aria-label="作ったファイル">
      <CardHeader>
        <CardHeading>作ったファイル</CardHeading>
        {unsaved.length > 0 && (
          <TextButton disabled={isPending} onClick={() => savePaths(unsaved)}>
            すべて{storageName}に保存
          </TextButton>
        )}
      </CardHeader>
      {files.map((file) => (
        <FileRow key={file.path}>
          <FileInfo>
            {file.expired ? (
              <ExpiredName>{file.path}</ExpiredName>
            ) : (
              <WorkspaceLink
                href={workspaceFileUrl(sessionId, file.path)}
                target="_blank"
                rel="noreferrer"
              >
                {file.path}
              </WorkspaceLink>
            )}
            <FileNote>{fileNote(file)}</FileNote>
          </FileInfo>
          {file.savedPath && (
            <SavedMark>
              <Check size={16} /> 保存済み
            </SavedMark>
          )}
          {!file.savedPath && !file.expired && (
            <SecondaryButton
              aria-label={`${file.path}を${storageName}に保存`}
              disabled={isPending}
              onClick={() => savePaths([file.path])}
            >
              保存
            </SecondaryButton>
          )}
        </FileRow>
      ))}
      {error && <Alert role="alert">{error.message}</Alert>}
      {disappears && <FilesFooter>保存しないファイルは、アプリを終了すると消えます。</FilesFooter>}
    </Card>
  );
}

function fileNote({ size, savedPath, expired }: DelegationFile): string {
  if (savedPath) return savedPath;
  return expired ? "保存しなかったため、消えました" : formatFileSize(size);
}

type RepositoryProps = { messageId: string; repository: DelegationRepository };

/** 作業したブランチと、手元への取り込み。 */
export function RepositoryChanges({ messageId, repository }: RepositoryProps) {
  const { sessionId = "" } = useChatActions();
  const { mutate: importBranches, isPending, error } = useImportRepository();
  const { name, branch, commits, uncommitted, importable, imported } = repository;
  if (commits === 0 && uncommitted === 0) return null;
  return (
    <Card aria-label="リポジトリの変更">
      <CardHeader>
        <CardHeading>{name}</CardHeading>
        {imported ? (
          <SavedMark>
            <Check size={16} /> 取り込み済み
          </SavedMark>
        ) : (
          importable && (
            <TextButton
              disabled={isPending}
              onClick={() => importBranches({ sessionId, messageId })}
            >
              手元に取り込む
            </TextButton>
          )
        )}
      </CardHeader>
      <FilesFooter>
        {branch} に{commits}件のコミット
        {uncommitted > 0 && `、コミットしていない変更が${uncommitted}件`}
        {imported && `。手元の ${imported.join("、")} に入れました`}
      </FilesFooter>
      {error && <Alert role="alert">{error.message}</Alert>}
    </Card>
  );
}
