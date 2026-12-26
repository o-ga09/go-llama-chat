import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState } from "react";
import { ChatScreen } from "./screens/ChatScreen";

export function App() {
  const [queryClient] = useState(
    // 相手はローカルのサーバーなので、待って再試行するよりすぐに失敗を見せる。
    () => new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  );
  return (
    <QueryClientProvider client={queryClient}>
      <ChatScreen />
    </QueryClientProvider>
  );
}
