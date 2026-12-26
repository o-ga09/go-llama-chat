import { CirclePlus, Cpu, History, MessageCircle, PanelLeft, Pin, PinOff } from "lucide-react";
import { type ReactNode, useId } from "react";
import type { SessionSummary } from "../api/sessions";
import { IconButton } from "../components/ui/layout";
import {
  Brand,
  NewChatButton,
  PinButton,
  SectionEmpty,
  SectionTitle,
  SessionButton,
  SessionItem,
  SessionItems,
  SessionSection,
  SessionText,
  SessionTime,
  SessionTitle,
  SidebarHeader,
  SidebarRoot,
  SidebarScroll,
} from "../components/ui/sidebar";
import { usePinSession } from "../hooks/useSessions";
import { relativeTime } from "../lib/relativeTime";
import { ProfileMenu } from "./ProfileMenu";

type Props = {
  sessions: SessionSummary[];
  selectedId: string | undefined;
  onSelect: (id: string | undefined) => void;
  onOpenLog: () => void;
  onClose: () => void;
};

export function Sidebar({ sessions, selectedId, onSelect, onOpenLog, onClose }: Props) {
  const list = { selectedId, onSelect };
  return (
    <SidebarRoot>
      <SidebarHeader>
        <Brand>
          <Cpu size={20} /> go-llama-chat
        </Brand>
        <IconButton aria-label="サイドバーを閉じる" onClick={onClose}>
          <PanelLeft size={18} />
        </IconButton>
      </SidebarHeader>
      <NewChatButton onClick={() => onSelect(undefined)}>
        <CirclePlus size={18} /> 新しいチャット
      </NewChatButton>
      <SidebarScroll>
        <SessionGroup
          {...list}
          icon={<Pin size={12} />}
          title="ピン留め"
          empty="ピン留めした会話はありません"
          sessions={sessions.filter((s) => s.pinned)}
        />
        <SessionGroup
          {...list}
          icon={<History size={12} />}
          title="最近の更新"
          empty="会話はまだありません"
          sessions={sessions.filter((s) => !s.pinned)}
        />
      </SidebarScroll>
      <ProfileMenu onOpenLog={onOpenLog} />
    </SidebarRoot>
  );
}

type SessionGroupProps = Pick<Props, "sessions" | "selectedId" | "onSelect"> & {
  icon: ReactNode;
  title: string;
  empty: string;
};

function SessionGroup({ icon, title, empty, sessions, selectedId, onSelect }: SessionGroupProps) {
  const titleId = useId();
  const pinSession = usePinSession();
  return (
    <SessionSection aria-labelledby={titleId}>
      <SectionTitle id={titleId}>
        {icon} {title}
      </SectionTitle>
      {sessions.length === 0 && <SectionEmpty>{empty}</SectionEmpty>}
      <SessionItems>
        {sessions.map((session) => (
          <SessionItem key={session.id}>
            <SessionButton
              aria-current={session.id === selectedId}
              onClick={() => onSelect(session.id)}
            >
              <MessageCircle size={16} />
              <SessionText>
                <SessionTitle>{session.title}</SessionTitle>
                <SessionTime dateTime={session.updatedAt}>
                  {relativeTime(session.updatedAt)}
                </SessionTime>
              </SessionText>
            </SessionButton>
            <PinButton
              aria-label={session.pinned ? "ピン留めを外す" : "ピン留めする"}
              onClick={() => pinSession.mutate({ id: session.id, pinned: !session.pinned })}
            >
              {session.pinned ? <PinOff size={14} /> : <Pin size={14} />}
            </PinButton>
          </SessionItem>
        ))}
      </SessionItems>
    </SessionSection>
  );
}
