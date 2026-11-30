// The document library's /api calls (ADR 0008), its query and the checks the
// client makes before sending a file. The server still decides every upload.
import { useQuery } from "@tanstack/react-query";
import { apiFetch } from "../api/client";
import type { DocumentJSON, DocumentsResponse, DocumentUsage } from "../api/types";
import { formatMB } from "./format";

/** documentsQueryKey is the cache key of GET /api/documents. */
export const documentsQueryKey = ["documents"] as const;

/** pollMs is how often the list is fetched again while a document is extracting. */
export const pollMs = 2000;

/** The extensions the server accepts (ADR 0008 §6), lower case, without the dot. */
const extensions = new Set(["md", "markdown", "pdf", "docx", "drawio"]);

/** accept is the accept attribute of every file input of the screen. */
export const accept = ".md,.markdown,.pdf,.docx,.drawio";

/** fetchDocuments loads the live documents, the usage and the display zone. */
export function fetchDocuments(): Promise<DocumentsResponse> {
  return apiFetch<DocumentsResponse>("/api/documents");
}

/** pollInterval is the list's refetch interval: pollMs while a document is extracting. */
export function pollInterval(data: DocumentsResponse | undefined): number | false {
  return data?.documents.some((d) => d.state === "extracting") ? pollMs : false;
}

/** useDocuments loads the document list and polls it while extraction runs. */
export function useDocuments() {
  return useQuery({
    queryKey: documentsQueryKey,
    queryFn: fetchDocuments,
    refetchInterval: (query) => pollInterval(query.state.data),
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
