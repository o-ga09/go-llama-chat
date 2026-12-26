import { useMutation, useQuery } from "@tanstack/react-query";
import { exportNote, getStorage } from "../api/storage";
import { queryKeys } from "./queryKeys";

export function useStorage() {
  return useQuery({ queryKey: queryKeys.storage, queryFn: getStorage, staleTime: Infinity });
}

export const useExportNote = () => useMutation({ mutationFn: exportNote });
