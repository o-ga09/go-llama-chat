import { createContext, use } from "react";
import type { ChatTarget, DelegationAnswer } from "../api/chat";

export type SettingsTabName = "profile" | "claude";

type ChatActions = {
  sessionId: string | undefined;
  target: ChatTarget;
  setTarget: (target: ChatTarget) => void;
  answerDelegation: (messageId: string, answer: DelegationAnswer) => void;
  openSettings: (tab: SettingsTabName, returnFocusTo?: HTMLElement | null) => void;
};

export const ChatActionsContext = createContext<ChatActions | undefined>(undefined);

/** 発言や入力欄から、会話の状態と画面全体の操作を使う。 */
export function useChatActions(): ChatActions {
  const actions = use(ChatActionsContext);
  if (!actions) throw new Error("ChatActionsContextの外では使えません");
  return actions;
}
