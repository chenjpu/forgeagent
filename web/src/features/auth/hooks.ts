import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { systemClient } from "../../lib/clients";
import { clearBasicAuth, hasBasicAuth, setBasicAuth } from "../../lib/auth";

export const overviewQueryKey = ["system", "overview"] as const;

/** Reads the control-plane overview (also used to validate Basic Auth). */
export function useOverview(options?: { enabled?: boolean }) {
  return useQuery({
    queryKey: overviewQueryKey,
    queryFn: () => systemClient.getOverview({}),
    retry: false,
    enabled: options?.enabled ?? true,
  });
}

export interface LoginInput {
  username: string;
  password: string;
}

/** Stores Basic Auth credentials and verifies them against SystemService. */
export function useLogin() {
  const queryClient = useQueryClient();
  return useMutation<Awaited<ReturnType<typeof systemClient.getOverview>>, Error, LoginInput>({
    mutationFn: async ({ username, password }) => {
      setBasicAuth(username, password);
      try {
        return await systemClient.getOverview({});
      } catch (error) {
        clearBasicAuth();
        throw error;
      }
    },
    onSuccess: (overview) => {
      // Seed the overview cache with the verified response so a previous 401
      // error from an earlier attempt cannot bounce the next route back to /login.
      queryClient.setQueryData(overviewQueryKey, overview);
    },
  });
}

/** Clears local credentials and all cached server state. */
export function useLogout() {
  const queryClient = useQueryClient();
  return useMutation<void, Error, void>({
    mutationFn: async () => {
      clearBasicAuth();
    },
    onSuccess: () => {
      queryClient.clear();
    },
  });
}

export function useHasCredentials(): boolean {
  return hasBasicAuth();
}
