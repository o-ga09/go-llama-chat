import { AssistantRuntimeProvider } from "@assistant-ui/react";
import { PanelLeft } from "lucide-react";
import { type DragEvent, useState } from "react";
import {
  Alert,
  AppShell,
  IconButton,
  MainPane,
  PaneHeader,
  PaneTitle,
} from "../components/ui/layout";
import { ChatActionsContext, type SettingsTabName } from "../hooks/useChatActions";
import { useChatRuntime } from "../hooks/useChatRuntime";
import { useSessionList } from "../hooks/useSessions";
import { DelegationLog } from "./DelegationLog";
import { NoteExport } from "./NoteExport";
import { SettingsDialog } from "./SettingsDialog";
import { Sidebar } from "./Sidebar";
import { NewThread, Thread } from "./Thread";

const isWide = () => window.matchMedia("(min-width: 48rem)").matches;

/** 入力欄の外にファイルを落としたとき、ブラウザがそのファイルを開いて会話から離れるのを防ぐ。 */
function rejectFileDrop(event: DragEvent) {
  if (event.defaultPrevented || !event.dataTransfer.types.includes("Files")) return;
  event.preventDefault();
  event.dataTransfer.dropEffect = "none";
}

type OpenSettings = { tab: SettingsTabName; returnFocusTo?: HTMLElement | null };

export function ChatScreen() {
  const [sidebarOpen, setSidebarOpen] = useState(isWide);
  const [showLog, setShowLog] = useState(false);
  const [settings, setSettings] = useState<OpenSettings>();
  const sessionList = useSessionList();
  const { runtime, sessionId, selectSession, startNewChat, error, ...chat } = useChatRuntime();

  const sessions = sessionList.data ?? [];
  const title = sessions.find((s) => s.id === sessionId)?.title;
  const shownError = error ?? sessionList.error;
  const notice = shownError && <Alert role="alert">{shownError.message}</Alert>;
  const openSidebar = () => setSidebarOpen(true);

  const open = (view: { log?: boolean; sessionId: string | undefined }) => {
    setShowLog(!!view.log);
    if (view.log || view.sessionId) selectSession(view.sessionId);
    else startNewChat();
    if (!isWide()) setSidebarOpen(false); // 狭い画面では会話を覆っているため閉じる
  };

  return (
    <ChatActionsContext
      value={{
        ...chat,
        sessionId,
        openSettings: (tab, returnFocusTo) => setSettings({ tab, returnFocusTo }),
      }}
    >
      <AssistantRuntimeProvider runtime={runtime}>
        <AppShell onDragOver={rejectFileDrop}>
          {sidebarOpen && (
            <Sidebar
              sessions={sessions}
              selectedId={showLog ? undefined : sessionId}
              onSelect={(id) => open({ sessionId: id })}
              onOpenLog={() => open({ log: true, sessionId })}
              onClose={() => setSidebarOpen(false)}
            />
          )}
          <MainPane>
            {showLog ? (
              <DelegationLog
                sidebarOpen={sidebarOpen}
                onOpenSidebar={openSidebar}
                onSelectSession={(id) => open({ sessionId: id })}
              />
            ) : (
              <>
                {(sessionId || !sidebarOpen) && (
                  <PaneHeader>
                    {!sidebarOpen && (
                      <IconButton aria-label="サイドバーを開く" onClick={openSidebar}>
                        <PanelLeft size={18} />
                      </IconButton>
                    )}
                    {title && <PaneTitle>{title}</PaneTitle>}
                    {sessionId && <NoteExport key={sessionId} sessionId={sessionId} />}
                  </PaneHeader>
                )}
                {sessionId ? <Thread notice={notice} /> : <NewThread notice={notice} />}
              </>
            )}
          </MainPane>
        </AppShell>
        {settings && (
          <SettingsDialog
            initialTab={settings.tab}
            onClose={() => {
              setSettings(undefined);
              // 開いたときにフォーカスのあった要素は、メニューのようにもうないことがある。
              settings.returnFocusTo?.focus();
            }}
          />
        )}
      </AssistantRuntimeProvider>
    </ChatActionsContext>
  );
}
