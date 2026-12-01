// The Projects screen's /api calls (ADR 0012 §4), its queries, and the
// helpers that turn the editor's one-entry-per-line text into lists. The
// server still checks every entry.
import { useQuery } from "@tanstack/react-query";
import { ApiError, apiFetch, retryUnlessRefused } from "../api/client";
import type { Project, ProjectCoreBody, ProjectField, ProjectsResponse } from "../api/types";

/** projectsQueryKey is the cache key of GET /api/projects. */
export const projectsQueryKey = ["projects"] as const;

/**
 * projectQueryKey is the cache key of GET /api/projects/{id}, under the
 * list's key so one prefix covers the screen's queries.
 */
export function projectQueryKey(id: number) {
  return [...projectsQueryKey, "project", id] as const;
}

/** fetchProjects loads every project with the length of each list. */
export function fetchProjects(signal?: AbortSignal): Promise<ProjectsResponse> {
  return apiFetch<ProjectsResponse>("/api/projects", { signal });
}

/** getProject loads project id with all its lists. */
export function getProject(id: number, signal?: AbortSignal): Promise<Project> {
  return apiFetch<Project>(`/api/projects/${id}`, { signal });
}

/** createProject adds a project with POST /api/projects (any member). */
export function createProject(body: ProjectCoreBody): Promise<Project> {
  return apiFetch<Project>("/api/projects", { method: "POST", body: JSON.stringify(body) });
}

/** updateProject replaces project id's name, New Relic apps and resource groups (any member). */
export function updateProject(id: number, body: ProjectCoreBody): Promise<Project> {
  return apiFetch<Project>(`/api/projects/${id}`, { method: "PUT", body: JSON.stringify(body) });
}

/** setRepositories replaces project id's repositories (admins only). */
export function setRepositories(id: number, repositories: string[]): Promise<Project> {
  return apiFetch<Project>(`/api/projects/${id}/repositories`, {
    method: "PUT",
    body: JSON.stringify({ repositories }),
  });
}

/** setRecipients replaces project id's report recipients (admins only). */
export function setRecipients(id: number, recipients: string[]): Promise<Project> {
  return apiFetch<Project>(`/api/projects/${id}/recipients`, {
    method: "PUT",
    body: JSON.stringify({ recipients }),
  });
}

/** useProjects loads the project list. */
export function useProjects() {
  return useQuery({
    queryKey: projectsQueryKey,
    queryFn: ({ signal }) => fetchProjects(signal),
  });
}

/**
 * useProject loads project id; enabled is false when no project is chosen.
 * A form starts from it once and then follows only its own saves, so it is
 * not refetched when the network comes back: a failed refetch would swap the
 * form, and what was typed in it, for an error.
 */
export function useProject(id: number, enabled: boolean) {
  return useQuery({
    queryKey: projectQueryKey(id),
    queryFn: ({ signal }) => getProject(id, signal),
    enabled,
    retry: retryUnlessRefused,
    refetchOnReconnect: false,
  });
}

/** Selection is what ?project= chooses: nothing, the new-project form, or one id. */
export type Selection = { kind: "none" } | { kind: "new" } | { kind: "id"; id: number } | { kind: "invalid" };

/**
 * parseSelection reads ?project=: "new", or a positive decimal id written
 * without sign or leading zero, as the server accepts it. Anything else is
 * invalid and sends no request.
 */
export function parseSelection(value: string | null): Selection {
  if (value === null || value === "") {
    return { kind: "none" };
  }
  if (value === "new") {
    return { kind: "new" };
  }
  if (/^[1-9][0-9]*$/.test(value)) {
    const id = Number(value);
    if (Number.isSafeInteger(id)) {
      return { kind: "id", id };
    }
  }
  return { kind: "invalid" };
}

/**
 * toLines splits the editor's text into entries: one per line, trimmed, blank
 * lines dropped. Commas are kept, since a New Relic app name may hold one.
 */
export function toLines(text: string): string[] {
  return text
    .split(/\r\n|\r|\n/)
    .map((line) => line.trim())
    .filter((line) => line !== "");
}

/** fromLines is the editor's text for a list: one entry per line. */
export function fromLines(list: readonly string[]): string {
  return list.join("\n");
}

/** sameList reports whether a and b hold the same entries in the same order. */
export function sameList(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((v, i) => v === b[i]);
}

/** projectFields are the request members a project error can name. */
const projectFields: readonly string[] = [
  "name",
  "newrelic_apps",
  "resource_groups",
  "repositories",
  "recipients",
] satisfies ProjectField[];

/** errorField is the editor field err is about, when the server named one. */
export function errorField(err: unknown): ProjectField | null {
  if (err instanceof ApiError && err.field !== undefined && projectFields.includes(err.field)) {
    return err.field as ProjectField;
  }
  return null;
}
