// The dashboard's one query (ADR 0031 decisions 4 and 14).
import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import { apiFetch } from "../api/client";
import { pollEvery, whileVisible, withDeadline } from "../api/poll";
import type { DashboardResponse } from "../api/types";
import { dashboardPollMs } from "./format";

/** dashboardQueryKey is the cache key of GET /api/dashboard. */
export const dashboardQueryKey = ["dashboard"] as const;

/**
 * useDashboard polls GET /api/dashboard while the dashboard shows and the tab
 * is visible, faster while something is open (dashboardPollMs). The other
 * options are those of useStatus, for the same reasons. The pace follows this
 * route's own fetches only.
 */
export function useDashboard(): UseQueryResult<DashboardResponse> {
  return useQuery<DashboardResponse>({
    queryKey: dashboardQueryKey,
    queryFn: ({ signal }) =>
      apiFetch<DashboardResponse>("/api/dashboard", { signal: withDeadline(signal) }),
    enabled: whileVisible,
    retry: false,
    networkMode: "always",
    refetchInterval: (q) => pollEvery(dashboardPollMs(q.state.data), q.state.error),
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: (q) =>
      pollEvery(dashboardPollMs(q.state.data), q.state.error) === false ? false : "always",
    refetchOnReconnect: false,
  });
}
