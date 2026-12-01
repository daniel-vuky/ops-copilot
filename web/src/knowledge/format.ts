// Display helpers for the Knowledge screen. Sizes use binary units (MB =
// 2^20 bytes, as DOCUMENT_MAX_FILE_MB does); days are shown in DISPLAY_TZ
// (ADR 0001 §2) with a fixed English month list, whatever the browser locale.
import type { DocumentState, DocumentType, SearchHit } from "../api/types";

const KB = 1024;
const MB = 1024 * 1024;

/** The month names of formatDay, January first. */
const months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

/** dayParts reads day, month and year of t in timeZone; it throws for an unknown zone. */
function dayParts(t: Date, timeZone: string): Record<string, string> {
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone,
    year: "numeric",
    month: "numeric",
    day: "2-digit",
  }).formatToParts(t);
  return Object.fromEntries(parts.map((p) => [p.type, p.value]));
}

/**
 * formatDay shows an RFC 3339 time as "DD Mon YYYY" in timeZone, for example
 * "30 Nov 2026". An unknown zone falls back to UTC; a time that cannot be
 * read is returned as it came.
 */
export function formatDay(iso: string, timeZone: string): string {
  const t = new Date(iso);
  if (Number.isNaN(t.getTime())) {
    return iso;
  }
  let parts: Record<string, string>;
  try {
    parts = dayParts(t, timeZone);
  } catch {
    parts = dayParts(t, "UTC");
  }
  const month = months[Number(parts.month) - 1] ?? parts.month;
  return `${parts.day} ${month} ${parts.year}`;
}

/** oneDecimal shows v with one decimal, without a trailing ".0". */
function oneDecimal(v: number): string {
  return String(Math.round(v * 10) / 10);
}

/**
 * formatMB shows bytes as a number of MB for the usage line: one decimal
 * under 10 MB, whole numbers above. A non-zero size never shows as 0.
 */
export function formatMB(bytes: number): string {
  if (bytes <= 0) {
    return "0";
  }
  const v = bytes / MB;
  if (v < 9.95) {
    return Math.round(v * 10) === 0 ? "0.1" : oneDecimal(v);
  }
  return String(Math.round(v));
}

/** formatSize shows a file size as "512 B", "18 KB" or "1.4 MB". */
export function formatSize(bytes: number): string {
  if (bytes < KB) {
    return `${bytes} B`;
  }
  const kb = Math.round(bytes / KB);
  if (kb < KB) {
    return `${kb} KB`;
  }
  const v = bytes / MB;
  return `${v < 9.95 ? oneDecimal(v) : String(Math.round(v))} MB`;
}

/** typeLabel names a document type as the design does. */
export function typeLabel(type: DocumentType): string {
  switch (type) {
    case "markdown":
      return "Markdown";
    case "pdf":
      return "PDF";
    case "docx":
      return "DOCX";
    case "drawio":
      return "draw.io";
    default:
      return String(type);
  }
}

/**
 * stateLabel names a document state for its pill. extracted is shown as
 * "Indexing": it is the step before indexed (ADR 0010 §5).
 */
export function stateLabel(state: DocumentState): string {
  switch (state) {
    case "extracting":
      return "Extracting";
    case "extracted":
      return "Indexing";
    case "indexed":
      return "Indexed";
    case "no_text":
      return "No text";
    case "failed":
      return "Failed";
    default:
      return String(state);
  }
}

/** statePill is the pill class of a document state: info while work runs, success once indexed. */
export function statePill(state: DocumentState): string {
  switch (state) {
    case "extracting":
    case "extracted":
      return "pill p-info";
    case "indexed":
      return "pill p-success";
    case "no_text":
      return "pill p-warning";
    case "failed":
      return "pill p-danger";
    default:
      return "pill p-neutral";
  }
}

/**
 * hitLabel names where a search hit is: "name · page “title”" for a titled
 * draw.io page, "name · section" for a hit in a section, else
 * "name · page N".
 */
export function hitLabel(hit: SearchHit): string {
  if (hit.type === "drawio" && hit.section !== "") {
    return `${hit.name} · page “${hit.section}”`;
  }
  if (hit.section !== "") {
    return `${hit.name} · ${hit.section}`;
  }
  return `${hit.name} · page ${hit.page}`;
}

/**
 * documentPath is the SPA path of document id's page, which starts at its
 * first stored page (ADR 0010 §7).
 */
export function documentPath(id: number): string {
  return `/knowledge/documents/${id}`;
}

/** hitPath is the SPA path of a hit's document, starting at the chunk's page and start (ADR 0010 §7). */
export function hitPath(hit: SearchHit): string {
  const params = new URLSearchParams({ page: String(hit.page), offset: String(hit.start) });
  return `${documentPath(hit.document_id)}?${params.toString()}`;
}

/**
 * formatScore shows a search score with one decimal, as "11.4". A small
 * library gives tiny bm25 scores such as 2.6e-06, so a score under 0.1 shows
 * as "<0.1" rather than a misleading "0.0".
 */
export function formatScore(score: number): string {
  return score >= 0.1 ? score.toFixed(1) : "<0.1";
}
