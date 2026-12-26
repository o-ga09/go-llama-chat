export const queryKeys = {
  model: ["model"],
  profile: ["profile"],
  sessionList: ["sessions"],
  claude: ["claude"],
  delegations: ["delegations"],
  session: (id: string) => ["session", id],
} as const;
