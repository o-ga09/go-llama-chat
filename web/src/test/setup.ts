import { File } from "node:buffer";
import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterAll, afterEach, beforeAll, expect, vi } from "vitest";
import { server } from "./server";

// ハンドラーのないリクエストは、画面がエラーとして処理してしまうと気づけないため、
// 記録しておき、テストの終わりに失敗させる。
const unhandledRequests: string[] = [];

beforeAll(() =>
  server.listen({
    async onUnhandledFrame({ frame, defaults }) {
      unhandledRequests.push(await frame.getUnhandledMessage());
      defaults.error();
    },
  }),
);
afterEach(() => {
  cleanup();
  server.resetHandlers();
  expect(unhandledRequests.splice(0)).toEqual([]);
});
afterAll(() => server.close());

// jsdomに未実装のAPIのうち、assistant-uiと画面が使うもの。
vi.stubGlobal(
  "ResizeObserver",
  class {
    observe() {}
    unobserve() {}
    disconnect() {}
  },
);
// jsdomのFileをfetchの本文にすると、Vitestが中身を取り出せずに失敗する。
vi.stubGlobal("File", File);
Element.prototype.scrollTo = () => {};
URL.createObjectURL = () => "blob:test";
URL.revokeObjectURL = () => {};
HTMLDialogElement.prototype.showModal = function () {
  this.open = true;
};
HTMLDialogElement.prototype.close = function () {
  this.open = false;
  this.dispatchEvent(new Event("close"));
};
window.matchMedia = (query: string) =>
  ({
    matches: true,
    media: query,
    addEventListener() {},
    removeEventListener() {},
  }) as unknown as MediaQueryList;
