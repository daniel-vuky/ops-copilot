// The Investigations screen's /api calls (ADR 0027 decisions 3-5 and 16, ADR
// 0024 §9, ADR 0030 decision 6) and their queries. Every query sits under
// investigationsQueryKey, so invalidating that root after a stop, a rerun or
// a resend fetches them all again.
import {
  keepPreviousData,
  useInfiniteQuery,
  useQuery,
  type InfiniteData,
  type UseInfiniteQueryResult,
  type UseQueryResult,
} from "@tanstack/react-query";
import { ApiError, apiFetch, retryUnlessRefused } from "../api/client";
import type {
  InvestigationDetailResponse,
  InvestigationFilter,
  InvestigationRunAccepted,
  InvestigationsResponse,
  InvestigationStepResponse,
  InvestigationSummary,
} from "../api/types";
import { isOpen } from "./format";

/** investigationsQueryKey is the root of every key of the screen. */
export const investigationsQueryKey = ["investigations"] as const;

/** pollMs is how often the list and a detail are fetched again while something is open. */
export const pollMs = 5000;

/** listQueryKey is the cache key of the list for filter. */
export function listQueryKey(filter: InvestigationFilter): readonly unknown[] {
  return [...investigationsQueryKey, "list", filter];
}

/** detailRootKey is the root of the detail keys of investigation id, whichever run they show. */
export function detailRootKey(id: number): readonly unknown[] {
  return [...investigationsQueryKey, "detail", id];
}

/** detailQueryKey is the cache key of investigation id showing run (null: the latest). */
export function detailQueryKey(id: number, run: number | null): readonly unknown[] {
  return [...detailRootKey(id), run];
}

/** stepQueryKey is the cache key of a whole step, by its id: a new attempt reuses its seq (ADR 0027 decision 5). */
export function stepQueryKey(stepId: number): readonly unknown[] {
  return [...investigationsQueryKey, "step", stepId];
}

/** listPath is the list's path for filter from offset; the defaults, all and 0, are left out. */
export function listPath(filter: InvestigationFilter, offset: number): string {
  const params = new URLSearchParams();
  if (filter !== "all") {
    params.set("filter", filter);
  }
  if (offset > 0) {
    params.set("offset", String(offset));
  }
  const query = params.toString();
  return query === "" ? "/api/investigations" : `/api/investigations?${query}`;
}

/** detailPath is the path of investigation id showing run (null: the latest). */
export function detailPath(id: number, run: number | null): string {
  const path = `/api/investigations/${id}`;
  return run === null ? path : `${path}?run=${run}`;
}

/** stepPath is the path of step seq of run of investigation id. */
export function stepPath(id: number, run: number, seq: number): string {
  return `/api/investigations/${id}/runs/${run}/steps/${seq}`;
}

/**
 * nextOffset is the offset of the next page: the number of investigations
 * received, while it is under total; undefined when all are, or when a page
 * came back empty (the list shrank meanwhile).
 */
export function nextOffset(pages: InvestigationsResponse[]): number | undefined {
  const last = pages[pages.length - 1];
  if (last === undefined || last.investigations.length === 0) {
    return undefined;
  }
  const received = pages.reduce((n, p) => n + p.investigations.length, 0);
  return received < last.total ? received : undefined;
}

/**
 * listItems flattens pages. An investigation opened between two page reads
 * moves the rest down, so an id can come twice; its first place is kept.
 */
export function listItems(pages: InvestigationsResponse[]): InvestigationSummary[] {
  const seen = new Set<number>();
  const items: InvestigationSummary[] = [];
  for (const page of pages) {
    for (const item of page.investigations) {
      if (!seen.has(item.id)) {
        seen.add(item.id);
        items.push(item);
      }
    }
  }
  return items;
}

/** isRefused reports whether error is a 4xx, which fetching again does not change. */
function isRefused(error: unknown): boolean {
  return error instanceof ApiError && error.status >= 400 && error.status < 500;
}

/** listPollMs polls the list while an investigation is open, unless its last fetch answered a 4xx. */
export function listPollMs(
  data: InfiniteData<InvestigationsResponse> | undefined,
  error: unknown,
): number | false {
  const open = data?.pages[0]?.counts.open ?? 0;
  return open > 0 && !isRefused(error) ? pollMs : false;
}

/**
 * detailPollMs polls a detail while its latest run is open or a send of the
 * shown run's report is under way (ADR 0030 decision 10), unless its last
 * fetch answered a 4xx.
 */
export function detailPollMs(
  data: InvestigationDetailResponse | undefined,
  error: unknown,
): number | false {
  const sending =
    data?.run?.delivery.channels.some((c) => c.state === "waiting" || c.state === "retrying") ??
    false;
  return (isOpen(data?.investigation.state) || sending) && !isRefused(error) ? pollMs : false;
}

/**
 * useInvestigations loads the list for filter, page by page ("Show more" is
 * fetchNextPage). A new filter keeps the previous list on screen until its
 * own answer arrives.
 */
export function useInvestigations(
  filter: InvestigationFilter,
): UseInfiniteQueryResult<InfiniteData<InvestigationsResponse>> {
  return useInfiniteQuery<
    InvestigationsResponse,
    Error,
    InfiniteData<InvestigationsResponse>,
    readonly unknown[],
    number
  >({
    queryKey: listQueryKey(filter),
    queryFn: ({ pageParam, signal }) =>
      apiFetch<InvestigationsResponse>(listPath(filter, pageParam), { signal }),
    initialPageParam: 0,
    getNextPageParam: (_last, pages) => nextOffset(pages),
    retry: retryUnlessRefused,
    placeholderData: keepPreviousData,
    refetchInterval: (q) => listPollMs(q.state.data, q.state.error),
  });
}

/** useInvestigation loads investigation id showing run (null: the latest). */
export function useInvestigation(
  id: number,
  run: number | null,
  enabled: boolean,
): UseQueryResult<InvestigationDetailResponse> {
  return useQuery<InvestigationDetailResponse>({
    queryKey: detailQueryKey(id, run),
    queryFn: ({ signal }) =>
      apiFetch<InvestigationDetailResponse>(detailPath(id, run), { signal }),
    enabled,
    retry: retryUnlessRefused,
    refetchInterval: (q) => detailPollMs(q.state.data, q.state.error),
  });
}

/**
 * useInvestigationStep loads the whole texts of the step the caller knows as
 * stepId. The answer's step.id differs from stepId when a new attempt has
 * replaced the step; the caller drops it then. A finished step never
 * changes, so it is not fetched again when it is opened again.
 */
export function useInvestigationStep(
  id: number,
  run: number,
  seq: number,
  stepId: number,
  enabled: boolean,
): UseQueryResult<InvestigationStepResponse> {
  return useQuery<InvestigationStepResponse>({
    queryKey: stepQueryKey(stepId),
    queryFn: ({ signal }) =>
      apiFetch<InvestigationStepResponse>(stepPath(id, run, seq), { signal }),
    enabled,
    staleTime: Infinity,
    retry: retryUnlessRefused,
  });
}

/** stopRun stops run number of investigation id; it names the run, so it never stops a newer one. */
export function stopRun(id: number, number: number): Promise<InvestigationRunAccepted> {
  return apiFetch<InvestigationRunAccepted>(`/api/investigations/${id}/runs/${number}/stop`, {
    method: "POST",
  });
}

/** rerunInvestigation starts a new run of investigation id; the answer is skipped when the queue is full. */
export function rerunInvestigation(id: number): Promise<InvestigationRunAccepted> {
  return apiFetch<InvestigationRunAccepted>(`/api/investigations/${id}/runs`, { method: "POST" });
}

/** resendReport sends the report of run number of investigation id again; it names the run, so it never sends another report. */
export function resendReport(id: number, number: number): Promise<InvestigationRunAccepted> {
  return apiFetch<InvestigationRunAccepted>(`/api/investigations/${id}/runs/${number}/resend`, {
    method: "POST",
  });
}
