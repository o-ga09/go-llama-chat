import { styled } from "./styled";

const avatar =
  "inline-flex size-8 shrink-0 items-center justify-center overflow-hidden rounded-full";

export const AgentAvatar = styled("span", `${avatar} bg-accent-soft text-accent`);

export const UserAvatar = styled("span", `${avatar} bg-bubble text-muted`);

export const AvatarImage = styled("img", "size-full object-cover");
