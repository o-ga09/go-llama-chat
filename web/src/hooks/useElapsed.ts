import { useEffect, useState } from "react";

/** 作業中は1秒ごとに進む経過時間。startedAtがなければ0を返す。 */
export function useElapsed(startedAt: string | undefined, running: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!running) return;
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [running]);
  return startedAt ? now - new Date(startedAt).getTime() : 0;
}
