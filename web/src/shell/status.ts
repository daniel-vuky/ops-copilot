// The shell's one query: the server's live state for the Sidebar and the
// Topbar (ADR 0031 decisions 3 and 14).
import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import { apiFetch } from "../api/client";
import { pollEvery, whileVisible, withDeadline } from "../api/poll";
import type { StatusResponse } from "../api/types";

/** statusQueryKey is the cache key of GET /api/status. */
export const statusQueryKey = ["status"] as const;

/** statusPollMs is how often the state is fetched while the tab is visible. */
export const statusPollMs = 15_000;

/**
 * useStatus polls GET /api/status while the tab is visible, and at once when
 * it is shown again; a 4xx stops both. A page opened in a hidden tab sends
 * its first fetch when it is shown (whileVisible). networkMode "always" sends
 * the fetch even when the browser says it is offline: the default would pause
 * it, and the shell would go on showing the last good state.
 */
export function useStatus(): UseQueryResult<StatusResponse> {
  return useQuery<StatusResponse>({
    queryKey: statusQueryKey,
    queryFn: ({ signal }) =>
      apiFetch<StatusResponse>("/api/status", { signal: withDeadline(signal) }),
    enabled: whileVisible,
    retry: false,
    networkMode: "always",
    refetchInterval: (q) => pollEvery(statusPollMs, q.state.error),
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: (q) =>
      pollEvery(statusPollMs, q.state.error) === false ? false : "always",
    refetchOnReconnect: false,
  });
}
