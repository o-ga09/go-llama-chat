import { PanelLeft } from "lucide-react";
import type { DelegationLogEntry } from "../api/claude";
import { IconButton, PaneHeader, PaneTitle } from "../components/ui/layout";
import {
  LogCell,
  LogHeadCell,
  LogLead,
  LogPage,
  LogScroll,
  LogSessionButton,
  LogShortCell,
  LogStatus,
  LogTable,
} from "../components/ui/log";
import { useDelegationLog } from "../hooks/useClaude";
import { formatDuration } from "../lib/duration";

const statuses: Record<DelegationLogEntry["status"], string> = {
  setup: "未設定",
  proposed: "確認中",
  running: "作業中",
  waiting: "許可待ち",
  done: "完了",
  failed: "失敗",
  stopped: "停止",
};

const dateTime = new Intl.DateTimeFormat("ja-JP", {
  month: "long",
  day: "numeric",
  hour: "numeric",
  minute: "2-digit",
});

type Props = {
  sidebarOpen: boolean;
  onOpenSidebar: () => void;
  onSelectSession: (id: string) => void;
};

/** Claudeに何を送り、どこへの接続を許したかの一覧。 */
export function DelegationLog({ sidebarOpen, onOpenSidebar, onSelectSession }: Props) {
  const { data: entries, error } = useDelegationLog();
  return (
    <>
      <PaneHeader>
        {!sidebarOpen && (
          <IconButton aria-label="サイドバーを開く" onClick={onOpenSidebar}>
            <PanelLeft size={18} />
          </IconButton>
        )}
        <PaneTitle>委任の記録</PaneTitle>
      </PaneHeader>
      <LogPage>
        <LogLead>
          {error?.message ??
            (entries?.length === 0
              ? "まだ記録はありません。"
              : "Claudeに何を送り、どこへ接続したかを残しています。")}
        </LogLead>
        {!!entries?.length && (
          <LogScroll>
            <LogTable>
              <thead>
                <tr>
                  {["日時", "会話", "送ったもの", "モデル", "接続先", "時間", "結果"].map(
                    (title) => (
                      <LogHeadCell key={title} scope="col">
                        {title}
                      </LogHeadCell>
                    ),
                  )}
                </tr>
              </thead>
              <tbody>
                {entries.map((entry) => (
                  <tr key={entry.id}>
                    <LogShortCell>{dateTime.format(new Date(entry.startedAt))}</LogShortCell>
                    <LogCell>
                      <LogSessionButton onClick={() => onSelectSession(entry.sessionId)}>
                        {entry.sessionTitle}
                      </LogSessionButton>
                    </LogCell>
                    <LogCell>{entry.sent?.join("、")}</LogCell>
                    <LogShortCell>{entry.model}</LogShortCell>
                    <LogCell>{entry.hosts?.join("、") || "なし"}</LogCell>
                    <LogShortCell>{formatDuration(entry.durationMs)}</LogShortCell>
                    <LogShortCell>
                      <LogStatus data-status={entry.status}>{statuses[entry.status]}</LogStatus>
                    </LogShortCell>
                  </tr>
                ))}
              </tbody>
            </LogTable>
          </LogScroll>
        )}
      </LogPage>
    </>
  );
}
