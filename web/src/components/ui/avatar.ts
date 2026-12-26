import { styled } from "./styled";

const avatar =
  "inline-flex size-8 shrink-0 items-center justify-center overflow-hidden rounded-full";

export const AgentAvatar = styled("span", `${avatar} bg-accent-soft text-accent`);

export const ClaudeAvatar = styled("span", `${avatar} bg-remote-soft text-remote`);

export const UserAvatar = styled("span", `${avatar} bg-line text-muted`);

export const AvatarImage = styled("img", "size-full object-cover");
