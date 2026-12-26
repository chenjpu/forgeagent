import { keepPreviousData } from "@tanstack/react-query";

/** Polling intervals for live control-plane views. */
export const POLL_FAST_MS = 5_000;
export const POLL_MEDIUM_MS = 10_000;
export const POLL_SLOW_MS = 30_000;

/**
 * Adds SWR-style polling to a TanStack Query: stale data stays visible while
 * the next response is fetched (no loading flicker), polling pauses in
 * background tabs, and mutations still invalidate queries immediately.
 */
export function pollQuery(intervalMs: number) {
  return {
    refetchInterval: intervalMs,
    refetchIntervalInBackground: false,
    placeholderData: keepPreviousData,
  };
}
