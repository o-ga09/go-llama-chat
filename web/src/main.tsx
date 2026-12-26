import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import "./styles.css";

// pnpm dev:mock のときだけ、Goのサーバーの代わりにブラウザ内のモックが応答する。
if (import.meta.env.MODE === "mock") {
  const { startMockApi } = await import("./mocks/browser");
  await startMockApi();
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
