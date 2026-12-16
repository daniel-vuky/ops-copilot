// The CVE screens' /api calls (ADR 0020 decision 16, ADR 0018 decision 10)
// and their queries. Every query sits under cveQueryKey, and every write
// invalidates that root, so the list, a finding's page and the Projects
// counts all follow an ignore, a reopen or "Scan now".
import {
  keepPreviousData,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
  type InfiniteData,
} from "@tanstack/react-query";
import { apiFetch, retryUnlessRefused } from "../api/client";
import type {
  CveFindingChange,
  CveFindingResponse,
  CveFindingsResponse,
  CveListState,
  CveProjectsResponse,
} from "../api/types";

/** cveQueryKey is the root of every CVE query's key. */
export const cveQueryKey = ["cve"] as const;

/** scanPollMs is how often the list is fetched again while a scan is queued or running. */
export const scanPollMs = 5000;

/** CveFilter is what the list asks for: a state, one project or all (null), and the Zero Wire filter. */
export type CveFilter = { state: CveListState; project: number | null; zeroWire: boolean };

/** findingsQueryKey is the cache key of the list for filter. */
export function findingsQueryKey(filter: CveFilter) {
  return [...cveQueryKey, "findings", filter.state, filter.project, filter.zeroWire] as const;
}

/** findingQueryKey is the cache key of GET /api/cve/findings/{id}. */
export function findingQueryKey(id: number) {
  return [...cveQueryKey, "finding", id] as const;
}

/** cveProjectsQueryKey is the cache key of GET /api/cve/projects. */
export const cveProjectsQueryKey = [...cveQueryKey, "projects"] as const;

/**
 * findingsPath is the list's path for filter from offset. The defaults
 * (state open, all projects, no Zero Wire filter, offset 0) are left out;
 * the server reads each parameter at most once.
 */
export function findingsPath(filter: CveFilter, offset: number): string {
  const params = new URLSearchParams();
  if (filter.state !== "open") {
    params.set("state", filter.state);
  }
  if (filter.project !== null) {
    params.set("project", String(filter.project));
  }
  if (filter.zeroWire) {
    params.set("zero_wire", "1");
  }
  if (offset > 0) {
    params.set("offset", String(offset));
  }
  const query = params.toString();
  return query === "" ? "/api/cve/findings" : `/api/cve/findings?${query}`;
}

/** fetchFindings loads one page (at most 200) of the list for filter from offset. */
export function fetchFindings(
  filter: CveFilter,
  offset: number,
  signal?: AbortSignal,
): Promise<CveFindingsResponse> {
  return apiFetch<CveFindingsResponse>(findingsPath(filter, offset), { signal });
}

/**
 * nextOffset is the offset of the next page: the number of findings shown,
 * while fewer than total are shown; undefined when all are shown, or when a
 * page came back empty (the list shrank meanwhile).
 */
export function nextOffset(pages: CveFindingsResponse[]): number | undefined {
  const last = pages[pages.length - 1];
  if (last === undefined || last.findings.length === 0) {
    return undefined;
  }
  const shown = pages.reduce((n, p) => n + p.findings.length, 0);
  return shown < last.total ? shown : undefined;
}

/** findingsPollInterval polls the list every scanPollMs while its first page says a scan is active. */
export function findingsPollInterval(
  data: Pick<InfiniteData<CveFindingsResponse>, "pages"> | undefined,
): number | false {
  return data?.pages[0]?.scan.active === true ? scanPollMs : false;
}

/**
 * useCveFindings loads the list for filter, page by page ("Show more" is
 * fetchNextPage), and polls it while a scan is active. Only the first page
 * holds stack and tiles. A new filter keeps the previous list on screen
 * until its own answer arrives.
 */
export function useCveFindings(filter: CveFilter, enabled = true) {
  return useInfiniteQuery({
    queryKey: findingsQueryKey(filter),
    queryFn: ({ pageParam, signal }) => fetchFindings(filter, pageParam, signal),
    initialPageParam: 0,
    getNextPageParam: (_last, pages) => nextOffset(pages),
    enabled,
    retry: retryUnlessRefused,
    placeholderData: keepPreviousData,
    refetchInterval: (query) => findingsPollInterval(query.state.data),
  });
}

/** getFinding loads finding id with the Zero Wire state. */
export function getFinding(id: number, signal?: AbortSignal): Promise<CveFindingResponse> {
  return apiFetch<CveFindingResponse>(`/api/cve/findings/${id}`, { signal });
}

/** useCveFinding loads finding id; enabled is false for an id that cannot exist. */
export function useCveFinding(id: number, enabled = true) {
  return useQuery({
    queryKey: findingQueryKey(id),
    queryFn: ({ signal }) => getFinding(id, signal),
    enabled,
    retry: retryUnlessRefused,
  });
}

/** ignoreFinding ignores finding id with reason; the server trims and checks it. */
export function ignoreFinding(id: number, reason: string): Promise<CveFindingChange> {
  return apiFetch<CveFindingChange>(`/api/cve/findings/${id}/ignore`, {
    method: "POST",
    body: JSON.stringify({ reason }),
  });
}

/** reopenFinding reopens ignored finding id. */
export function reopenFinding(id: number): Promise<CveFindingChange> {
  return apiFetch<CveFindingChange>(`/api/cve/findings/${id}/reopen`, { method: "POST" });
}

/** scanNow queues a scan; it answers 409 duplicate while one is queued or running. */
export function scanNow(): Promise<void> {
  return apiFetch<void>("/api/cve/scan", { method: "POST" });
}

/** fetchCveProjects loads the open and new counts of each project with an open finding. */
export function fetchCveProjects(signal?: AbortSignal): Promise<CveProjectsResponse> {
  return apiFetch<CveProjectsResponse>("/api/cve/projects", { signal });
}

/** useCveProjects loads the per-project counts. */
export function useCveProjects() {
  return useQuery({
    queryKey: cveProjectsQueryKey,
    queryFn: ({ signal }) => fetchCveProjects(signal),
    retry: retryUnlessRefused,
  });
}

/** useInvalidateCve returns a function that refetches every CVE query. */
function useInvalidateCve() {
  const queryClient = useQueryClient();
  return () => queryClient.invalidateQueries({ queryKey: cveQueryKey });
}

/** IgnoreVars are the arguments of an ignore. */
export type IgnoreVars = { id: number; reason: string };

/** useIgnoreFinding ignores a finding; every CVE query is refetched once it settles. */
export function useIgnoreFinding() {
  const invalidate = useInvalidateCve();
  return useMutation({
    mutationFn: ({ id, reason }: IgnoreVars) => ignoreFinding(id, reason),
    onSettled: () => invalidate(),
  });
}

/** useReopenFinding reopens a finding; every CVE query is refetched once it settles. */
export function useReopenFinding() {
  const invalidate = useInvalidateCve();
  return useMutation({
    mutationFn: (id: number) => reopenFinding(id),
    onSettled: () => invalidate(),
  });
}

/**
 * useScanNow queues a scan; every CVE query is refetched once it settles, so
 * the header shows the scan (also after a 409: one is already active).
 */
export function useScanNow() {
  const invalidate = useInvalidateCve();
  return useMutation({
    mutationFn: () => scanNow(),
    onSettled: () => invalidate(),
  });
}
