export const queryKeys = {
  model: ["model"],
  profile: ["profile"],
  sessionList: ["sessions"],
  session: (id: string) => ["session", id],
} as const;
