export const queryKeys = {
  model: ["model"],
  sessionList: ["sessions"],
  session: (id: string) => ["session", id],
} as const;
