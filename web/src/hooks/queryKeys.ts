export const queryKeys = {
  model: ["model"],
  storage: ["storage"],
  profile: ["profile"],
  sessionList: ["sessions"],
  claude: ["claude"],
  extensions: ["extensions"],
  delegations: ["delegations"],
  repositories: ["repositories"],
  commands: (path = "", github = "") => ["commands", path, github],
  session: (id: string) => ["session", id],
} as const;
