import { create } from "@bufbuild/protobuf";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { MeResponseSchema, type MeResponse } from "../../gen/forgeagent/v1/auth_pb";
import { authClient, systemClient } from "../../lib/clients";
import { clearToken, hasToken, setToken } from "../../lib/auth";
import { isUnauthenticated } from "../../lib/errors";
import { POLL_FAST_MS, pollQuery } from "../../lib/polling";

export const overviewQueryKey = ["system", "overview"] as const;
export const authQueryKey = ["auth", "me"] as const;

/** Reads the control-plane overview. */
export function useOverview(options?: { enabled?: boolean }) {
  return useQuery({
    queryKey: overviewQueryKey,
    queryFn: () => systemClient.getOverview({}),
    retry: false,
    enabled: options?.enabled ?? true,
    ...pollQuery(POLL_FAST_MS),
  });
}

async function fetchMe(): Promise<MeResponse | null> {
  try {
    return await authClient.me({});
  } catch (error) {
    if (isUnauthenticated(error)) {
      clearToken();
      return null;
    }
    throw error;
  }
}

/** Reads the current logged-in principal through AuthService.Me. */
export function useMe(options?: { enabled?: boolean }) {
  return useQuery({
    queryKey: authQueryKey,
    queryFn: fetchMe,
    retry: false,
    enabled: options?.enabled ?? hasToken(),
  });
}

export interface LoginInput {
  username: string;
  password: string;
}

/** Logs in through AuthService.Login and stores the returned bearer session token. */
export function useLogin() {
  const queryClient = useQueryClient();
  return useMutation<MeResponse, Error, LoginInput>({
    mutationFn: async ({ username, password }) => {
      const res = await authClient.login({ username, password });
      if (!res.token) {
        throw new Error("login response missing token");
      }
      setToken(res.token);
      return create(MeResponseSchema, { user: res.user });
    },
    onSuccess: (me) => {
      queryClient.setQueryData(authQueryKey, me);
      queryClient.removeQueries({ queryKey: overviewQueryKey });
    },
  });
}

/** Revokes the current session, clears local token and cached server state. */
export function useLogout() {
  const queryClient = useQueryClient();
  return useMutation<void, Error, void>({
    mutationFn: async () => {
      try {
        await authClient.logout({});
      } catch {
        // The local token is cleared even if the session already expired.
      }
      clearToken();
    },
    onSuccess: () => {
      queryClient.clear();
    },
  });
}

export function useHasToken(): boolean {
  return hasToken();
}
