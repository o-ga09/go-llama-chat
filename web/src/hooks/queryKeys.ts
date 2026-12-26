export const queryKeys = {
  model: ["model"],
  profile: ["profile"],
  sessionList: ["sessions"],
  claude: ["claude"],
  delegations: ["delegations"],
  repositories: ["repositories"],
  session: (id: string) => ["session", id],
} as const;
