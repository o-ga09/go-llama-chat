import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getProfile, type Profile } from "../api/profile";
import { queryKeys } from "./queryKeys";

export function useProfile() {
  return useQuery({ queryKey: queryKeys.profile, queryFn: getProfile, staleTime: Infinity });
}

/** プロフィールを変更するAPIはどれも変更後の全体を返すため、操作を受け取って1つにまとめる。 */
export function useUpdateProfile() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (update: () => Promise<Profile>) => update(),
    onSuccess: (profile) => queryClient.setQueryData(queryKeys.profile, profile),
  });
}
