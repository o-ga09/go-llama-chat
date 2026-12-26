import { Cloud, Cpu, User } from "lucide-react";
import { type ReactNode, useState } from "react";
import { AgentAvatar, AvatarImage, ClaudeAvatar, UserAvatar } from "../components/ui/avatar";
import { useProfile } from "../hooks/useProfile";

export const DEFAULT_USER_NAME = "ユーザー";
export const AGENT_NAME = "エージェント";

export function UserIcon() {
  const user = useProfile().data?.user;
  return (
    <UserAvatar role="img" aria-label={user?.name || DEFAULT_USER_NAME}>
      <Icon src={user?.icon} fallback={<User size={18} />} />
    </UserAvatar>
  );
}

export function AgentIcon() {
  return (
    <AgentAvatar role="img" aria-label={AGENT_NAME}>
      <Icon src={useProfile().data?.agent.icon} fallback={<Cpu size={18} />} />
    </AgentAvatar>
  );
}

export function ClaudeIcon() {
  return (
    <ClaudeAvatar role="img" aria-label="Claude">
      <Cloud size={18} />
    </ClaudeAvatar>
  );
}

/** 画像が未設定か、オフラインなどで表示できなければfallbackを出す。 */
function Icon({ src, fallback }: { src: string | undefined; fallback: ReactNode }) {
  const [failedSrc, setFailedSrc] = useState<string>();
  if (!src || src === failedSrc) return fallback;
  return (
    // Googleの画像は、参照元が送られると拒否されることがある。
    <AvatarImage src={src} alt="" referrerPolicy="no-referrer" onError={() => setFailedSrc(src)} />
  );
}
