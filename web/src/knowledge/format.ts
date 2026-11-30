// Display helpers for the Knowledge screen. Sizes use binary units (MB =
// 2^20 bytes, as DOCUMENT_MAX_FILE_MB does); days are shown in DISPLAY_TZ
// (ADR 0001 §2) with a fixed English month list, whatever the browser locale.
import type { DocumentState, DocumentType } from "../api/types";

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

/** stateLabel names a document state for its pill. */
export function stateLabel(state: DocumentState): string {
  switch (state) {
    case "extracting":
      return "Extracting";
    case "extracted":
      return "Extracted";
    case "no_text":
      return "No text";
    case "failed":
      return "Failed";
    default:
      return String(state);
  }
}

/** statePill is the pill class of a document state. */
export function statePill(state: DocumentState): string {
  switch (state) {
    case "extracting":
      return "pill p-info";
    case "extracted":
      return "pill p-success";
    case "no_text":
      return "pill p-warning";
    case "failed":
      return "pill p-danger";
    default:
      return "pill p-neutral";
  }
}
