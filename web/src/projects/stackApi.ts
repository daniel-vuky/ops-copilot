// The declared stack's /api calls (ADR 0016 §14) and its query. Every route
// answers the whole stack, so a write's answer replaces the cached one. The
// server checks every file and entry.
import { useQuery } from "@tanstack/react-query";
import { apiFetch, retryUnlessRefused } from "../api/client";
import type { Stack, StackPackageBody } from "../api/types";
import { projectsQueryKey } from "./api";

/**
 * stackQueryKey is the cache key of GET /api/projects/{id}/stack, under the
 * projects key so one prefix covers the screen's queries.
 */
export function stackQueryKey(id: number) {
  return [...projectsQueryKey, "stack", id] as const;
}

/** stackPath is the path of project id's stack. */
function stackPath(id: number): string {
  return `/api/projects/${id}/stack`;
}

/** fetchStack loads project id's stack: its files and its hand entries. */
export function fetchStack(id: number, signal?: AbortSignal): Promise<Stack> {
  return apiFetch<Stack>(stackPath(id), { signal });
}

/**
 * uploadStackFile sends file as the multipart part file. The server takes
 * the file name to choose the parser, and replaces a file of the same name.
 */
export function uploadStackFile(id: number, file: File): Promise<Stack> {
  const body = new FormData();
  body.append("file", file, file.name);
  return apiFetch<Stack>(`${stackPath(id)}/files`, { method: "POST", body });
}

/** removeStackFile removes file fileId and its packages from project id's stack. */
export function removeStackFile(id: number, fileId: number): Promise<Stack> {
  return apiFetch<Stack>(`${stackPath(id)}/files/${fileId}`, { method: "DELETE" });
}

/** addStackPackage adds one hand entry to project id's stack. */
export function addStackPackage(id: number, body: StackPackageBody): Promise<Stack> {
  return apiFetch<Stack>(`${stackPath(id)}/packages`, {
    method: "POST",
    body: JSON.stringify(body),
  });
}

/** removeStackPackage removes hand entry packageId from project id's stack. */
export function removeStackPackage(id: number, packageId: number): Promise<Stack> {
  return apiFetch<Stack>(`${stackPath(id)}/packages/${packageId}`, { method: "DELETE" });
}

/** useStack loads project id's stack; enabled is false when the project has none to show. */
export function useStack(id: number, enabled: boolean) {
  return useQuery({
    queryKey: stackQueryKey(id),
    queryFn: ({ signal }) => fetchStack(id, signal),
    enabled,
    retry: retryUnlessRefused,
  });
}
