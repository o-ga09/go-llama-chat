import { jsonBody, requestJson } from "./client";

export type IconOwner = "user" | "agent";

/** アイコンは画像のURL。空文字なら画面の既定のアイコンを使う。 */
export type Profile = {
  user: { name: string; icon: string };
  agent: { icon: string };
  /** clientIdが空なら、Google連携は使えない。 */
  google: { clientId: string; linked: boolean };
};

export type GoogleAccount = { name: string; picture: string };

export const getProfile = () => requestJson<Profile>("/api/profile");

export const setIcon = (owner: IconOwner, icon: string) =>
  requestJson<Profile>(`/api/profile/icons/${owner}`, jsonBody("PUT", { icon }));

export const resetIcon = (owner: IconOwner) =>
  requestJson<Profile>(`/api/profile/icons/${owner}`, { method: "DELETE" });

export const linkGoogleAccount = (account: GoogleAccount) =>
  requestJson<Profile>("/api/profile/google", jsonBody("PUT", account));

export const unlinkGoogleAccount = () =>
  requestJson<Profile>("/api/profile/google", { method: "DELETE" });
