import { ChevronDown, Cloud, Cpu } from "lucide-react";
import { DropdownMenu } from "radix-ui";
import type { ChatTarget } from "../api/chat";
import { sendsWithoutAsking } from "../api/claude";
import {
  ClaudeMark,
  FixedTarget,
  LocalMark,
  TargetItem,
  TargetLabel,
  TargetMenu,
  TargetName,
  TargetNote,
  TargetText,
  TargetTrigger,
} from "../components/ui/target";
import { useChatActions } from "../hooks/useChatActions";
import { useClaude } from "../hooks/useClaude";
import { useModel } from "../hooks/useSessions";

export const LOCAL_NAME = "手元のモデル";
const CLAUDE_NOTE = "会話と添付をAnthropicに送ります";

/** 応答する相手を選ぶ。 */
export function TargetPicker() {
  const { target, setTarget } = useChatActions();
  const { data: model, isPending } = useModel();
  const claude = useClaude().data;
  const toClaude = target === "claude";
  if (isPending) return null; // 選べるかが分かるまで出さない
  if (model?.name === "") {
    return (
      <FixedTarget title={CLAUDE_NOTE}>
        <Cloud size={16} /> Claude
      </FixedTarget>
    );
  }
  return (
    <DropdownMenu.Root>
      <TargetTrigger data-target={target} aria-label={`宛先: ${toClaude ? "Claude" : LOCAL_NAME}`}>
        {toClaude ? <Cloud size={16} /> : <Cpu size={16} />}
        <TargetLabel>{toClaude ? "Claude" : LOCAL_NAME}</TargetLabel>
        <ChevronDown size={14} />
      </TargetTrigger>
      <DropdownMenu.Portal>
        <TargetMenu align="start" sideOffset={8}>
          <DropdownMenu.RadioGroup
            value={target}
            onValueChange={(value) => setTarget(value as ChatTarget)}
          >
            <TargetItem value="auto">
              <LocalMark>
                <Cpu size={18} />
              </LocalMark>
              <TargetText>
                <TargetName>{LOCAL_NAME}</TargetName>
                <TargetNote>
                  {claude && sendsWithoutAsking(claude)
                    ? "難しい依頼は、確認せずClaudeに送ります"
                    : model?.name}
                </TargetNote>
              </TargetText>
            </TargetItem>
            <TargetItem value="claude">
              <ClaudeMark>
                <Cloud size={18} />
              </ClaudeMark>
              <TargetText>
                <TargetName>Claude</TargetName>
                <TargetNote>{CLAUDE_NOTE}</TargetNote>
              </TargetText>
            </TargetItem>
          </DropdownMenu.RadioGroup>
        </TargetMenu>
      </DropdownMenu.Portal>
    </DropdownMenu.Root>
  );
}
