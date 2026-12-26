import { QueryClient } from "@tanstack/react-query";

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      // SWR-style behavior: polling is configured per-query, plus revalidate
      // when the tab regains focus or the network reconnects (only if stale).
      refetchOnWindowFocus: true,
      refetchOnReconnect: true,
      retry: false,
      staleTime: 5_000,
    },
  },
});
