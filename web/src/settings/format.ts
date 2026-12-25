// Display helpers for the Settings screen. Times are shown in DISPLAY_TZ
// (ADR 0001 §2), with the day as the Knowledge screen shows it.
import type { NotifyChannel } from "../api/types";
import { formatDay } from "../knowledge/format";

/** clockParts reads the 24-hour hour and minute of t in timeZone; it throws for an unknown zone. */
function clockParts(t: Date, timeZone: string): Record<string, string> {
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone,
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
  }).formatToParts(t);
  return Object.fromEntries(parts.map((p) => [p.type, p.value]));
}

/**
 * formatDateTime shows an RFC 3339 time as "DD Mon YYYY HH:MM" in timeZone,
 * for example "27 Nov 2026 09:31". An unknown zone falls back to UTC; a time
 * that cannot be read is returned as it came.
 */
export function formatDateTime(iso: string, timeZone: string): string {
  const t = new Date(iso);
  if (Number.isNaN(t.getTime())) {
    return iso;
  }
  let zone = timeZone;
  let clock: Record<string, string>;
  try {
    clock = clockParts(t, zone);
  } catch {
    zone = "UTC";
    clock = clockParts(t, zone);
  }
  return `${formatDay(iso, zone)} ${clock.hour}:${clock.minute}`;
}

/** THIN_SPACE (U+2009) separates thousands in a token count. */
const THIN_SPACE = "\u2009";

/**
 * formatTokens shows a token count for the Budget per run row (ADR 0024
 * decision 15): "Nk" when a multiple of 1,000, for example "200k", else the
 * number with a thin space between thousands, for example "150 500".
 */
export function formatTokens(tokens: number): string {
  if (tokens !== 0 && tokens % 1000 === 0) {
    return `${tokens / 1000}k`;
  }
  return String(tokens).replace(/\B(?=(\d{3})+(?!\d))/g, THIN_SPACE);
}

/** channelLabel names a channel as the design does. */
export function channelLabel(channel: NotifyChannel): string {
  switch (channel) {
    case "email":
      return "Email (SMTP)";
    case "chat":
      return "Google Chat";
    default:
      return String(channel);
  }
}
