import { jsonBody, requestJson } from "./client";

export type Message = {
  id: string;
  role: "user" | "assistant";
  content: string;
  createdAt: string;
};

export type SessionSummary = {
  id: string;
  title: string;
  pinned: boolean;
  createdAt: string;
  updatedAt: string;
};

export type Session = SessionSummary & { messages: Message[] };

export type Model = { name: string };

export const getModel = () => requestJson<Model>("/api/model");

export const listSessions = () => requestJson<SessionSummary[]>("/api/sessions");

export const getSession = (id: string) =>
  requestJson<Session>(`/api/sessions/${encodeURIComponent(id)}`);

export const createSession = () => requestJson<Session>("/api/sessions", { method: "POST" });

export const setSessionPinned = (id: string, pinned: boolean) =>
  requestJson<SessionSummary>(
    `/api/sessions/${encodeURIComponent(id)}`,
    jsonBody("PATCH", { pinned }),
  );
