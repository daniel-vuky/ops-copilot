// The document library's /api calls (ADR 0008, ADR 0010), its queries and the
// checks the client makes before sending a file. The server still decides
// every upload.
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { ApiError, apiFetch } from "../api/client";
import type {
  DocumentJSON,
  DocumentResponse,
  DocumentsResponse,
  DocumentUsage,
  SearchResponse,
  TextCursor,
  TextResponse,
} from "../api/types";
import { formatMB } from "./format";

/** documentsQueryKey is the cache key of GET /api/documents. */
export const documentsQueryKey = ["documents"] as const;

/**
 * searchQueryKey is the cache key of the search for q. It sits under the
 * list's key, so the refresh after an upload, replace or delete runs the
 * shown search again too.
 */
export function searchQueryKey(q: string) {
  return [...searchesQueryKey, q] as const;
}

/** searchesQueryKey is the prefix of every search's cache key. */
export const searchesQueryKey = [...documentsQueryKey, "search"] as const;

/** pollMs is how often the list is fetched again while a document is extracting or indexing. */
export const pollMs = 2000;

/** The extensions the server accepts (ADR 0008 §6), lower case, without the dot. */
const extensions = new Set(["md", "markdown", "pdf", "docx", "drawio"]);

/** accept is the accept attribute of every file input of the screen. */
export const accept = ".md,.markdown,.pdf,.docx,.drawio";

/** fetchDocuments loads the live documents, the usage and the display zone. */
export function fetchDocuments(): Promise<DocumentsResponse> {
  return apiFetch<DocumentsResponse>("/api/documents");
}

/**
 * pollInterval is the list's refetch interval: pollMs while a document is
 * extracting or extracted (indexing, ADR 0010 §5), so the list shows it
 * reach a final state.
 */
export function pollInterval(data: DocumentsResponse | undefined): number | false {
  return data?.documents.some((d) => d.state === "extracting" || d.state === "extracted")
    ? pollMs
    : false;
}

/** useDocuments loads the document list and polls it while extraction or indexing runs. */
export function useDocuments() {
  return useQuery({
    queryKey: documentsQueryKey,
    queryFn: fetchDocuments,
    refetchInterval: (query) => pollInterval(query.state.data),
  });
}

/**
 * searchDocuments runs a keyword search of the indexed documents (ADR 0010
 * §4). q goes in one encoded parameter; the server reads it as words only.
 */
export function searchDocuments(q: string, signal?: AbortSignal): Promise<SearchResponse> {
  return apiFetch<SearchResponse>(`/api/documents/search?q=${encodeURIComponent(q)}`, { signal });
}

/**
 * useSearch runs the search for q. A blank q sends nothing: the server would
 * answer no hits (ADR 0010 §4).
 */
export function useSearch(q: string) {
  return useQuery({
    queryKey: searchQueryKey(q),
    queryFn: ({ signal }) => searchDocuments(q, signal),
    enabled: q.trim() !== "",
  });
}

/** getDocument loads document id, live or deleted. */
export function getDocument(id: number, signal?: AbortSignal): Promise<DocumentResponse> {
  return apiFetch<DocumentResponse>(`/api/documents/${id}`, { signal });
}

/**
 * getDocumentText reads the next part of document id's text from the cursor
 * (ADR 0010 §7); without one it starts at the first stored page.
 */
export function getDocumentText(
  id: number,
  from?: TextCursor,
  signal?: AbortSignal,
): Promise<TextResponse> {
  let path = `/api/documents/${id}/text`;
  if (from !== undefined) {
    const params = new URLSearchParams({ page: String(from.page), offset: String(from.offset) });
    path += `?${params.toString()}`;
  }
  return apiFetch<TextResponse>(path, { signal });
}

/**
 * retryUnlessRefused retries a failed read once, but never a 4xx: a missing
 * document or a refused position does not change on a second try.
 */
function retryUnlessRefused(failures: number, err: unknown): boolean {
  if (err instanceof ApiError && err.status >= 400 && err.status < 500) {
    return false;
  }
  return failures < 1;
}

/**
 * documentQueryKey is the cache key of GET /api/documents/{id} (ADR 0010 §7),
 * under the list's key so sign-out removes it with the rest (ADR 0001 §13).
 */
export function documentQueryKey(id: number) {
  return [...documentsQueryKey, "document", id] as const;
}

/**
 * documentTextQueryKey is the cache key of document id's text read from the
 * cursor from (none: the first stored page, ADR 0010 §7). Each start is its
 * own list of parts.
 */
export function documentTextQueryKey(id: number, from: TextCursor | undefined) {
  return [...documentsQueryKey, "text", id, from?.page ?? null, from?.offset ?? null] as const;
}

/**
 * documentPollInterval is the document query's refetch interval: pollMs
 * while a live document is extracting or extracted (indexing, ADR 0010 §5),
 * so the page shows it reach a final state and its text once it has some.
 */
export function documentPollInterval(data: DocumentResponse | undefined): number | false {
  const doc = data?.document;
  if (doc === undefined || doc.deleted_at !== undefined) {
    return false;
  }
  return doc.state === "extracting" || doc.state === "extracted" ? pollMs : false;
}

/**
 * useDocument loads document id, live or deleted (ADR 0010 §7), and polls it
 * while it is extracting or indexing. enabled is false for an id that cannot
 * exist.
 */
export function useDocument(id: number, enabled: boolean) {
  return useQuery({
    queryKey: documentQueryKey(id),
    queryFn: ({ signal }) => getDocument(id, signal),
    enabled,
    retry: retryUnlessRefused,
    refetchInterval: (query) => documentPollInterval(query.state.data),
  });
}

/**
 * useDocumentText reads document id's text from the cursor from, one part of
 * at most the server's budget at a time (ADR 0010 §7). TanStack Query owns
 * every request, so a pending "Show more" (fetchNextPage) is cancelled with
 * the page. Nothing refetches while it is mounted (the parts read so far can
 * be megabytes), and it is dropped once unmounted, so coming back reads only
 * the first part again.
 */
export function useDocumentText(id: number, from: TextCursor | undefined, enabled: boolean) {
  return useInfiniteQuery({
    queryKey: documentTextQueryKey(id, from),
    queryFn: ({ pageParam, signal }) => getDocumentText(id, pageParam, signal),
    initialPageParam: from,
    getNextPageParam: (last) => last.next ?? undefined,
    enabled,
    retry: retryUnlessRefused,
    gcTime: 0,
    staleTime: Infinity,
    refetchOnReconnect: false,
  });
}

/** fileBody is the multipart body of an upload: one part named file. */
function fileBody(file: File): FormData {
  const body = new FormData();
  body.append("file", file, file.name);
  return body;
}

/** uploadDocument adds file to the library with POST /api/documents. */
export function uploadDocument(file: File): Promise<DocumentJSON> {
  return apiFetch<DocumentJSON>("/api/documents", { method: "POST", body: fileBody(file) });
}

/** replaceDocument replaces the file of document id, which keeps its number. */
export function replaceDocument(id: number, file: File): Promise<DocumentJSON> {
  return apiFetch<DocumentJSON>(`/api/documents/${id}/file`, {
    method: "PUT",
    body: fileBody(file),
  });
}

/** deleteDocument deletes document id. */
export function deleteDocument(id: number): Promise<void> {
  return apiFetch<void>(`/api/documents/${id}`, { method: "DELETE" });
}

/** hasAcceptedExtension reports whether name ends in an extension the server accepts. */
function hasAcceptedExtension(name: string): boolean {
  const dot = name.lastIndexOf(".");
  if (dot < 0) {
    return false;
  }
  // ASCII-only lower case, as the server compares (ADR 0008 §6).
  const ext = name.slice(dot + 1).replace(/[A-Z]/g, (c) => c.toLowerCase());
  return extensions.has(ext);
}

/** Refusal is why the client will not send a file; kind names the check that failed. */
export type Refusal = { kind: "type" | "size" | "quota"; message: string };

/**
 * checkFile returns why file cannot be sent, or null. It checks the extension
 * always, and, once usage is known, the file limit and the library limit. The
 * room left is limit − used, plus the replaced document's size on a replace;
 * no room left refuses even an empty file, as the server does.
 */
export function checkFile(
  file: File,
  usage: DocumentUsage | undefined,
  replacing?: DocumentJSON,
): Refusal | null {
  if (!hasAcceptedExtension(file.name)) {
    return { kind: "type", message: "only Markdown, PDF, DOCX and draw.io files can be added" };
  }
  if (usage === undefined) {
    return null;
  }
  if (file.size > usage.max_file_bytes) {
    return {
      kind: "size",
      message: `larger than the ${formatMB(usage.max_file_bytes)} MB limit for one file`,
    };
  }
  const left = usage.limit_bytes - usage.used_bytes + (replacing?.size_bytes ?? 0);
  if (left <= 0 || file.size > left) {
    return {
      kind: "quota",
      message: `would take the library over its ${formatMB(usage.limit_bytes)} MB limit`,
    };
  }
  return null;
}
