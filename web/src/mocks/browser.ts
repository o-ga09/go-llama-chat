import { network } from "virtual:msw";
import { autoReply } from "./autoReply";
import { FakeApi } from "./fakeApi";
import { autoDelegate, sampleCommands, sampleDelegations } from "./fakeClaude";
import { sampleExtensions } from "./fakeExtensions";
import { sampleSessions } from "./sampleSessions";

/** ブラウザ内でAPIを再現する。データはメモリ上にあり、再読み込みで初期状態に戻る。 */
export async function startMockApi() {
  const api = new FakeApi({
    sessions: sampleSessions(),
    delegations: sampleDelegations(),
    repositories: ["go-llama-sample", "dotfiles"].map((name) => ({
      name,
      path: `/Users/me/src/${name}`,
    })),
    commands: { commands: sampleCommands(), ready: true },
    extensions: sampleExtensions(),
    onChat: autoReply,
    onDelegate: autoDelegate,
  });
  network.configure({
    handlers: api.handlers,
    // MSWはログ用に応答を複製し、その間は画面側の停止がモックに届かない。ログを切って複製させない。
    context: { quiet: true },
  });
  await network.enable();
}
