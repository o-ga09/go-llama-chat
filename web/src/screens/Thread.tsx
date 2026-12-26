import { ThreadPrimitive } from "@assistant-ui/react";
import { ArrowDown } from "lucide-react";
import type { ReactNode } from "react";
import {
  Welcome,
  WelcomeComposer,
  WelcomeHeading,
  WelcomeLead,
  WelcomeTitle,
} from "../components/ui/composer";
import {
  MessageColumn,
  ScrollToBottomButton,
  ThreadFooter,
  ThreadRoot,
  ThreadViewport,
} from "../components/ui/thread";
import { useClaudeOnly } from "../hooks/useSessions";
import { Composer } from "./Composer";
import { AssistantMessage, UserMessage } from "./Message";

type Props = {
  /** 入力欄の直前に出す通知。 */
  notice: ReactNode;
};

export function NewThread({ notice }: Props) {
  const claudeOnly = useClaudeOnly();
  return (
    <ThreadRoot>
      <Welcome>
        <WelcomeHeading>
          <WelcomeTitle>go-llama-chat</WelcomeTitle>
          <WelcomeLead>
            {claudeOnly ? "Claudeと会話する" : "ローカルで動くモデルと会話する"}
          </WelcomeLead>
        </WelcomeHeading>
        <WelcomeComposer>
          {notice}
          <Composer placeholder="何について話しましょうか？" />
        </WelcomeComposer>
      </Welcome>
    </ThreadRoot>
  );
}

export function Thread({ notice }: Props) {
  return (
    <ThreadRoot>
      <ThreadViewport>
        <MessageColumn>
          <ThreadPrimitive.Messages>
            {({ message }) => (message.role === "user" ? <UserMessage /> : <AssistantMessage />)}
          </ThreadPrimitive.Messages>
        </MessageColumn>
      </ThreadViewport>
      <ThreadFooter>
        <ScrollToBottomButton>
          <ArrowDown size={16} /> 最新へ
        </ScrollToBottomButton>
        {notice}
        <Composer placeholder="メッセージを入力" />
      </ThreadFooter>
    </ThreadRoot>
  );
}
