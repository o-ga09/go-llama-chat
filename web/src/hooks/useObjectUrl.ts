import { useMemo, useSyncExternalStore } from "react";

/** 購読している間だけ有効な、手元のファイルを指すURL。 */
function objectUrlStore(file: File | undefined) {
  let url: string | undefined;
  return {
    subscribe(notify: () => void) {
      if (!file) return () => {};
      const created = URL.createObjectURL(file);
      url = created;
      notify();
      return () => {
        URL.revokeObjectURL(created);
        url = undefined;
      };
    },
    getUrl: () => url,
  };
}

/** 手元のファイルを画面に表示するためのURL。使い終わると解放する。 */
export function useObjectUrl(file: File | undefined) {
  const store = useMemo(() => objectUrlStore(file), [file]);
  return useSyncExternalStore(store.subscribe, store.getUrl);
}
