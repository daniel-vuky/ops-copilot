// Display helpers for the CVE screens (ADR 0020 decisions 18–19, ADR 0018
// decision 11). Times are shown in DISPLAY_TZ (ADR 0001 §2). The only links
// to other sites are built here, from a constant and an id or slug that
// matches its pattern; everything from OSV or the feed is shown as text.
import type {
  CveFinding,
  CveListState,
  CveNotScanned,
  CveScan,
  CveStack,
  CveZeroWireMark,
  CveZeroWireState,
} from "../api/types";
import { formatDay } from "../knowledge/format";
import { formatDateTime } from "../settings/format";

export { formatDateTime, formatDay };

/** osvBase is where an advisory's page lives (ADR 0020 decision 18). */
const osvBase = "https://osv.dev/vulnerability/";

/** advisoryIdPattern is the id pattern of ADR 0020 decision 6. */
const advisoryIdPattern = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/;

/** zeroWireBase is where a Zero Wire briefing lives (ADR 0018 decision 11). */
const zeroWireBase = "https://radar.cloudflare.com/zero-wire/";

/** slugPattern is the slug pattern of ADR 0018 decision 6. */
const slugPattern = /^[a-z0-9][a-z0-9-]{0,127}$/;

/** osvLink is the OSV page of advisory id, or null when id does not match the pattern. */
export function osvLink(id: string): string | null {
  return advisoryIdPattern.test(id) ? osvBase + id : null;
}

/** zeroWireLink is the page of briefing slug, or null when slug does not match the pattern. */
export function zeroWireLink(slug: string): string | null {
  return slugPattern.test(slug) ? zeroWireBase + slug : null;
}

/**
 * zeroWireTooltip is the chip's tooltip: the briefing's title and its review
 * date, the UTC date the server sent (not shifted to DISPLAY_TZ).
 */
export function zeroWireTooltip(mark: CveZeroWireMark): string {
  const day = /^\d{4}-\d{2}-\d{2}$/.test(mark.reviewed_on)
    ? formatDay(`${mark.reviewed_on}T00:00:00Z`, "UTC")
    : mark.reviewed_on;
  return `Cloudflare Zero Wire briefing: ${mark.title} · reviewed ${day}`;
}

/** Pill is the class and text of a pill. */
export type Pill = { className: string; text: string };

/**
 * scanPill is the header's pill (ADR 0020 decision 18): Scanning while a
 * scan is active, else Scan failed when the newest scan failed, else Not
 * scanned yet when none completed, else Scanned.
 */
export function scanPill(scan: CveScan): Pill {
  if (scan.active) {
    return { className: "pill p-info", text: "Scanning" };
  }
  if (scan.failed_at !== null) {
    return { className: "pill p-danger", text: "Scan failed" };
  }
  if (scan.last_at === null) {
    return { className: "pill p-neutral", text: "Not scanned yet" };
  }
  return { className: "pill p-success", text: "Scanned" };
}

/** zeroWireHeader is the Zero Wire part of the header line (ADR 0018 decision 11). */
export function zeroWireHeader(zw: CveZeroWireState, timeZone: string): string {
  if (!zw.enabled) {
    return "Zero Wire off";
  }
  if (zw.fetched_at === null) {
    return "Zero Wire not fetched yet";
  }
  return `Zero Wire ${formatDateTime(zw.fetched_at, timeZone)}`;
}

/** stateLabel is a finding's state pill: New, Open, Ignored or Resolved. */
export function stateLabel(f: Pick<CveFinding, "state" | "new">): Pill {
  switch (f.state) {
    case "open":
      return f.new ? { className: "pill p-warning", text: "New" } : { className: "pill p-info", text: "Open" };
    case "ignored":
      return { className: "pill p-neutral", text: "Ignored" };
    case "resolved":
      return { className: "pill p-success", text: "Resolved" };
    default:
      return { className: "pill p-neutral", text: String(f.state) };
  }
}

/** sourceLabel names where a finding's version came from: a stack file or a hand entry. */
export function sourceLabel(source: string): string {
  return source === "by_hand" ? "entered by hand" : source;
}

/** severities are the bands, most severe first. */
export const severities = ["critical", "high", "medium", "low"] as const;

/** severityClass is the class of a band's badge; an unknown band gets the plain badge. */
export function severityClass(severity: string): string {
  return (severities as readonly string[]).includes(severity) ? `sev sev-${severity}` : "sev";
}

/** parseProjectId reads a project id from the route: a canonical positive decimal, or null. */
export function parseProjectId(s: string | undefined): number | null {
  if (s === undefined || !/^[1-9][0-9]*$/.test(s)) {
    return null;
  }
  const n = Number(s);
  return Number.isSafeInteger(n) ? n : null;
}

/** ListFilter is what the query string of the CVE page holds. */
export type ListFilter = { state: CveListState; zeroWire: boolean };

/**
 * readListFilter reads ?state= (new or ignored; anything else is open, the
 * default) and ?zero_wire=1. Nothing else from the address is sent.
 */
export function readListFilter(params: URLSearchParams): ListFilter {
  const s = params.get("state");
  const state: CveListState = s === "new" || s === "ignored" ? s : "open";
  return { state, zeroWire: params.get("zero_wire") === "1" };
}

/**
 * cvePagePath is the SPA path of the CVE page for project (null: all
 * projects) and filter; the defaults are left out of the query string.
 */
export function cvePagePath(project: number | null, filter: ListFilter): string {
  const params = new URLSearchParams();
  if (filter.state !== "open") {
    params.set("state", filter.state);
  }
  if (filter.zeroWire) {
    params.set("zero_wire", "1");
  }
  const path = project === null ? "/cve" : `/cve/projects/${project}`;
  const query = params.toString();
  return query === "" ? path : `${path}?${query}`;
}

/** joinNames joins names as "a", "a and b" or "a, b and c". */
function joinNames(names: string[]): string {
  if (names.length <= 1) {
    return names.join("");
  }
  return `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}

/**
 * groupsText names entries project by project, in the server's order:
 * "nginx and php on atlas-storefront; redis on nova-payments".
 */
function groupsText(entries: CveNotScanned[]): string {
  const groups: { project: string; projectId: number; names: string[] }[] = [];
  for (const e of entries) {
    const last = groups[groups.length - 1];
    if (last !== undefined && last.projectId === e.project_id) {
      last.names.push(e.name);
    } else {
      groups.push({ project: e.project, projectId: e.project_id, names: [e.name] });
    }
  }
  return groups.map((g) => `${joinNames(g.names)} on ${g.project}`).join("; ");
}

/** NotScannedNote is the note above the tiles: its bold title and its sentences. */
export type NotScannedNote = { title: string; lines: string[] };

/**
 * notScannedNote names the stack entries no scan queries and why (ADR 0001
 * §11, ADR 0020 decision 18): Other entries are outside OSV's ecosystems,
 * the rest have no version. The server lists at most 50; the rest are
 * counted. null when every entry is scanned.
 */
export function notScannedNote(stack: CveStack): NotScannedNote | null {
  const total = stack.not_scanned_total;
  if (total <= 0) {
    return null;
  }
  const title = total === 1 ? "1 entry is not scanned." : `${total} entries are not scanned.`;
  const lines: string[] = [];
  const other = stack.not_scanned.filter((e) => e.reason === "other");
  const noVersion = stack.not_scanned.filter((e) => e.reason !== "other");
  if (other.length > 0) {
    lines.push(`Outside the ecosystems OSV covers (npm, Packagist, Go, PyPI): ${groupsText(other)}.`);
  }
  if (noVersion.length > 0) {
    lines.push(`No version to check: ${groupsText(noVersion)}.`);
  }
  const more = total - stack.not_scanned.length;
  if (more > 0) {
    lines.push(more === 1 ? "And 1 more is not listed here." : `And ${more} more are not listed here.`);
  }
  lines.push("They stay listed in Projects for reference.");
  return { title, lines };
}
