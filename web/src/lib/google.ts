import type { GoogleAccount } from "../api/profile";

export type { GoogleAccount };

type CredentialResponse = { credential: string };

type GoogleId = {
  initialize(options: {
    client_id: string;
    callback: (response: CredentialResponse) => void;
  }): void;
  renderButton(parent: HTMLElement, options: { size: string; locale: string }): void;
};

declare global {
  interface Window {
    google?: { accounts: { id: GoogleId } };
  }
}

// https://developers.google.com/identity/gsi/web/reference/js-reference
const SCRIPT_URL = "https://accounts.google.com/gsi/client";

let ready: Promise<GoogleId> | undefined;
let handleAccount: (account: GoogleAccount) => void = () => {};

/** Googleのログインボタンを表示し、選ばれたアカウントの名前と画像を渡す。 */
export async function renderGoogleButton(
  parent: HTMLElement,
  clientId: string,
  onAccount: (account: GoogleAccount) => void,
) {
  handleAccount = onAccount;
  // initializeはページで1回だけ呼ぶ決まりのため、ハンドラーだけを差し替えられるようにする。
  ready ??= loadGoogleId().then((id) => {
    id.initialize({
      client_id: clientId,
      callback: ({ credential }) => handleAccount(accountFromIdToken(credential)),
    });
    return id;
  });
  try {
    const id = await ready;
    id.renderButton(parent, { size: "medium", locale: "ja" });
  } catch (error) {
    ready = undefined; // 次に開いたときに読み込み直す
    throw error;
  }
}

/** 表示にしか使わないため、署名は検証しない。 */
export function accountFromIdToken(idToken: string): GoogleAccount {
  const encoded = idToken.split(".")[1]!.replaceAll("-", "+").replaceAll("_", "/");
  const bytes = Uint8Array.from(atob(encoded), (char) => char.charCodeAt(0));
  const { name = "", picture = "" } = JSON.parse(new TextDecoder().decode(bytes));
  return { name, picture };
}

function loadGoogleId(): Promise<GoogleId> {
  if (window.google) return Promise.resolve(window.google.accounts.id);
  if (location.protocol === "http:") {
    // httpのlocalhostでは、このReferrer-Policyが必要とされている。
    // https://developers.google.com/identity/gsi/web/guides/get-google-api-clientid
    const referrer = document.createElement("meta");
    referrer.name = "referrer";
    referrer.content = "no-referrer-when-downgrade";
    document.head.append(referrer);
  }
  return new Promise((resolve, reject) => {
    const script = document.createElement("script");
    script.src = SCRIPT_URL;
    script.onload = () => resolve(window.google!.accounts.id);
    script.onerror = () => {
      script.remove();
      reject(new Error("Googleに接続できませんでした"));
    };
    document.head.append(script);
  });
}
