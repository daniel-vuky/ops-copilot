import { QueryClient } from "@tanstack/react-query";

/** queryClient is the one TanStack Query cache of the SPA (ADR 0001 §13). */
export const queryClient = new QueryClient({
  defaultOptions: {
    queries: { retry: 1, refetchOnWindowFocus: false },
  },
});

/** meQueryKey is the cache key of GET /api/me, the signed-in person. */
export const meQueryKey = ["me"] as const;
