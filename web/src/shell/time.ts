// Times of the shell and the dashboard, in DISPLAY_TZ (ADR 0031 decisions 16
// to 18). A zone the browser cannot use reads as UTC, as in formatDay.
import { formatDay } from "../knowledge/format";
import { formatDateTime } from "../settings/format";

/** sameDay reports whether two RFC 3339 times fall on one day in timeZone. */
function sameDay(a: string, b: string, timeZone: string): boolean {
  return formatDay(a, timeZone) === formatDay(b, timeZone);
}

/**
 * lastRunText shows when the scheduler last started a job: "HH:MM" on the
 * day of now in timeZone, else "DD Mon"; null when no job ever
 * ran or the time cannot be read.
 */
export function lastRunText(iso: string | null, now: Date, timeZone: string): string | null {
  if (iso === null || Number.isNaN(Date.parse(iso))) {
    return null;
  }
  // formatDateTime gives "DD Mon YYYY HH:MM".
  const [day, month, , clock] = formatDateTime(iso, timeZone).split(" ");
  return sameDay(iso, now.toISOString(), timeZone) ? clock : `${day} ${month}`;
}

/**
 * shortTime shows an RFC 3339 time as "HH:MM" when it is on the day of now
 * (RFC 3339) in timeZone, else as "DD Mon YYYY HH:MM".
 */
export function shortTime(iso: string, now: string, timeZone: string): string {
  const full = formatDateTime(iso, timeZone);
  return sameDay(iso, now, timeZone) ? full.slice(-"HH:MM".length) : full;
}

/**
 * timeZoneNote names timeZone and its offset at now, as "Asia/Ho_Chi_Minh ·
 * UTC+7"; "UTC" for UTC and for a zone the browser cannot use.
 */
export function timeZoneNote(timeZone: string, now: Date = new Date()): string {
  if (timeZone === "UTC") {
    return "UTC";
  }
  let parts: Intl.DateTimeFormatPart[];
  try {
    parts = new Intl.DateTimeFormat("en-US", {
      timeZone,
      timeZoneName: "shortOffset",
    }).formatToParts(now);
  } catch {
    return "UTC";
  }
  // "GMT+7", "GMT+5:30", or "GMT" alone at no offset.
  const offset = parts.find((p) => p.type === "timeZoneName")?.value.replace("GMT", "") ?? "";
  return `${timeZone} · UTC${offset === "" ? "+0" : offset}`;
}
