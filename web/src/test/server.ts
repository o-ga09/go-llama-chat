import { setupServer } from "msw/node";

/** 全テストで共有するMSWのサーバー。ハンドラーは各テストで server.use() により登録する。 */
export const server = setupServer();
