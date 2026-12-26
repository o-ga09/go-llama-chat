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
import { useChatRuntime } from "../hooks/useChatRuntime";
import { useSessionList } from "../hooks/useSessions";
import { Sidebar } from "./Sidebar";
import { NewThread, Thread } from "./Thread";

const isWide = () => window.matchMedia("(min-width: 48rem)").matches;

/** 入力欄の外にファイルを落としたとき、ブラウザがそのファイルを開いて会話から離れるのを防ぐ。 */
function rejectFileDrop(event: DragEvent) {
  if (event.defaultPrevented || !event.dataTransfer.types.includes("Files")) return;
  event.preventDefault();
  event.dataTransfer.dropEffect = "none";
}

export function ChatScreen() {
  const [sidebarOpen, setSidebarOpen] = useState(isWide);
  const sessionList = useSessionList();
  const { runtime, sessionId, selectSession, error } = useChatRuntime();

  const sessions = sessionList.data ?? [];
  const title = sessions.find((s) => s.id === sessionId)?.title;
  const shownError = error ?? sessionList.error;
  const notice = shownError && <Alert role="alert">{shownError.message}</Alert>;

  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AppShell onDragOver={rejectFileDrop}>
        {sidebarOpen && (
          <Sidebar
            sessions={sessions}
            selectedId={sessionId}
            onSelect={(id) => {
              selectSession(id);
              if (!isWide()) setSidebarOpen(false); // 狭い画面では会話を覆っているため閉じる
            }}
            onClose={() => setSidebarOpen(false)}
          />
        )}
        <MainPane>
          {(sessionId || !sidebarOpen) && (
            <PaneHeader>
              {!sidebarOpen && (
                <IconButton aria-label="サイドバーを開く" onClick={() => setSidebarOpen(true)}>
                  <PanelLeft size={18} />
                </IconButton>
              )}
              {title && <PaneTitle>{title}</PaneTitle>}
            </PaneHeader>
          )}
          {sessionId ? <Thread notice={notice} /> : <NewThread notice={notice} />}
        </MainPane>
      </AppShell>
    </AssistantRuntimeProvider>
  );
}
