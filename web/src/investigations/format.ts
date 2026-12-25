// Display helpers for the Investigations screen (ADR 0027 decisions 8 and
// 10-17, ADR 0030 decision 8): the labels, the fixed sentence of each end
// reason, the spend against the budget, the delivery of a report, and the
// screen's addresses.
import type {
  DeliveryChannel,
  DeliveryState,
  InvestigationDetailResponse,
  InvestigationFilter,
  InvestigationRunDetail,
  InvestigationRunState,
  InvestigationRunSummary,
  InvestigationSummary,
} from "../api/types";
import { parsePathId, severityClass } from "../cve/format";
import { formatTokens } from "../settings/format";

/** Pill is the class and text of a pill. */
export type Pill = { className: string; text: string };

/** severityPill is a severity's badge; an unknown severity gets the plain badge. */
export function severityPill(severity: string): Pill {
  return {
    className: severityClass(severity),
    text: severity.charAt(0).toUpperCase() + severity.slice(1),
  };
}

/** statePill is the pill of a run's state; null is an investigation with no run. */
export function statePill(state: InvestigationRunState | null): Pill {
  switch (state) {
    case "queued":
      return { className: "pill p-info", text: "Queued" };
    case "investigating":
      return { className: "pill p-info", text: "Investigating" };
    case "reported":
      return { className: "pill p-success", text: "Reported" };
    case "failed":
      return { className: "pill p-danger", text: "Failed" };
    case "stopped":
      return { className: "pill p-neutral", text: "Stopped" };
    case "skipped":
      return { className: "pill p-neutral", text: "Skipped" };
    case null:
      return { className: "pill p-neutral", text: "No run" };
    default:
      return { className: "pill p-neutral", text: String(state) };
  }
}

/** isOpen reports whether a run in state has not ended; null is an investigation with no run. */
export function isOpen(state: InvestigationRunState | null | undefined): boolean {
  return state === "queued" || state === "investigating";
}

/** deliveryPill is the pill of a report's delivery on a channel (ADR 0030 decision 8). */
export function deliveryPill(c: Pick<DeliveryChannel, "state" | "attempts">): Pill {
  switch (c.state) {
    case "waiting":
      return { className: "pill p-neutral", text: "Waiting" };
    case "retrying":
      return { className: "pill p-warning", text: `Retrying · ${c.attempts} failed` };
    case "sent":
      return { className: "pill p-success", text: "Sent" };
    case "failed":
      return { className: "pill p-danger", text: "Failed" };
    case "skipped":
    case "no_recipients":
    case "not_sent":
      return { className: "pill p-neutral", text: "Not sent" };
    case "not_configured":
      return { className: "pill p-neutral", text: "Not configured" };
    default:
      return { className: "pill p-neutral", text: String(c.state) };
  }
}

/**
 * deliveryNote says when a waiting report is sent, or why one was not, or is
 * null. A final run's waiting report is already on its way, so it has none.
 */
export function deliveryNote(state: DeliveryState, run: InvestigationRunState): string | null {
  switch (state) {
    case "waiting":
      return isOpen(run) ? "when done" : null;
    case "skipped":
      return "no recipient may receive mail";
    case "no_recipients":
      return "the project has no recipients";
    default:
      return null;
  }
}

/** leftOutText says why a send left a recipient out; the server's reasons other than the allowlist are refusals. */
export function leftOutText(reason: string): string {
  return reason === "not_allowed" ? "not on the allowlist" : "refused";
}

/** sourceName names the alert source of an investigation. */
export function sourceName(source: string): string {
  switch (source) {
    case "newrelic":
      return "New Relic";
    case "azure":
      return "Azure Monitor";
    default:
      return source;
  }
}

/** displayTitle is the title, or "Alert from <source>" when it is empty (ADR 0027 decision 11). */
export function displayTitle(s: Pick<InvestigationSummary, "title" | "source">): string {
  return s.title === "" ? `Alert from ${sourceName(s.source)}` : s.title;
}

/** stepSourceLabel names where a step's tool reads from. */
export function stepSourceLabel(source: string): string {
  switch (source) {
    case "docs":
      return "Docs";
    case "newrelic":
      return "New Relic";
    case "company":
      return "Company MCP";
    default:
      return "Other";
  }
}

/** findingLabel is the finding's heading for a run in state (ADR 0027 decision 8). */
export function findingLabel(state: InvestigationRunState): string {
  switch (state) {
    case "queued":
    case "investigating":
      return "Finding so far";
    case "failed":
    case "stopped":
      return "Partial finding";
    default:
      return "Finding";
  }
}

/**
 * failureSentence says why a failed or skipped run gave no full report, or is
 * null for any other run. A budget sentence states what the run spent, never
 * a limit, since the limits shown are today's settings (ADR 0027 decision 14).
 */
export function failureSentence(
  run: Pick<InvestigationRunDetail, "state" | "end_reason" | "spend">,
): string | null {
  if (run.state === "skipped") {
    return run.end_reason === "queue_full"
      ? "Not investigated: the queue was full."
      : "Not investigated.";
  }
  if (run.state !== "failed") {
    return null;
  }
  switch (run.end_reason) {
    case "budget_tokens":
      return `Failed: token budget reached at ${formatUsedTokens(run.spend.tokens)} tokens.`;
    case "budget_turns":
      return `Failed: turn budget reached after ${run.spend.turns} turns.`;
    case "budget_time":
      return `Failed: time budget reached after ${formatDuration(run.spend.running_ms)}.`;
    case "filter_failed":
      // The alert is checked before the run starts, the report after it.
      return "Failed: a check for secrets failed, so no report was kept.";
    case "investigator_off":
      return "Failed: the investigator is off or disabled on this server.";
    case "investigator_failed":
      return "Failed: the investigator stopped with an error.";
    case "credential_expired":
      return "Failed: the CLI credential expired. An admin must sign in to Claude again.";
    default:
      return "Failed.";
  }
}

/** formatUsedTokens shows spent tokens: exact under 1,000, else whole thousands rounded down. */
export function formatUsedTokens(n: number): string {
  return n < 1000 ? String(n) : `${Math.floor(n / 1000)}k`;
}

/** formatDuration shows ms as minutes and seconds, for example "3m 12s". */
export function formatDuration(ms: number): string {
  const seconds = Math.floor(ms / 1000);
  return `${Math.floor(seconds / 60)}m ${String(seconds % 60).padStart(2, "0")}s`;
}

/** budgetParts is the "Budget used" row; tokensTitle is the exact token count, for the tooltip. */
export function budgetParts(
  spend: InvestigationRunDetail["spend"],
  budget: InvestigationDetailResponse["budget"],
): { tokens: string; tokensTitle: string; turns: string; time: string } {
  return {
    tokens: `${formatUsedTokens(spend.tokens)} / ${formatTokens(budget.tokens)}`,
    tokensTitle: String(spend.tokens),
    turns: `${spend.turns} / ${budget.turns}`,
    time: `${formatDuration(spend.running_ms)} / ${budget.minutes}m`,
  };
}

/** clockText is the 24-hour time of t in timeZone; it throws for an unknown zone. */
function clockText(t: Date, timeZone: string): string {
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone,
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
  }).formatToParts(t);
  const part = Object.fromEntries(parts.map((p) => [p.type, p.value]));
  return `${part.hour}:${part.minute}:${part.second}`;
}

/**
 * formatClock shows an RFC 3339 time as "HH:MM:SS" in timeZone. An unknown
 * zone falls back to UTC; a time that cannot be read is returned as it came.
 */
export function formatClock(iso: string, timeZone: string): string {
  const t = new Date(iso);
  if (Number.isNaN(t.getTime())) {
    return iso;
  }
  try {
    return clockText(t, timeZone);
  } catch {
    return clockText(t, "UTC");
  }
}

/** originText says what started a run. The server sets requested_by on every rerun. */
export function originText(run: InvestigationRunSummary): string {
  return run.origin === "rerun" ? `Run again by ${run.requested_by ?? "unknown"}` : "From the alert";
}

/**
 * stopText says who stopped the run, or who asked to when the run ended
 * otherwise; null when nobody did (ADR 0027 decision 13).
 */
export function stopText(run: InvestigationRunSummary): string | null {
  if (run.stopped_by === null) {
    return null;
  }
  return run.state === "stopped" ? `Stopped by ${run.stopped_by}` : `Stop asked by ${run.stopped_by}`;
}

/** readFilter reads ?filter=; anything but open and failed is all, the default. */
export function readFilter(params: URLSearchParams): InvestigationFilter {
  const filter = params.get("filter");
  return filter === "open" || filter === "failed" ? filter : "all";
}

/** readRun reads ?run=; anything but a canonical positive decimal is null, the latest run. */
export function readRun(params: URLSearchParams): number | null {
  return parsePathId(params.get("run") ?? undefined);
}

/**
 * investigationsPath is the SPA path of investigation id (null: none shown)
 * with the list's filter and the shown run; the defaults, all and the latest
 * run, are left out (ADR 0027 decision 10).
 */
export function investigationsPath(
  id: number | null,
  filter: InvestigationFilter,
  run: number | null,
): string {
  const params = new URLSearchParams();
  if (filter !== "all") {
    params.set("filter", filter);
  }
  if (run !== null) {
    params.set("run", String(run));
  }
  const path = id === null ? "/investigations" : `/investigations/${id}`;
  const query = params.toString();
  return query === "" ? path : `${path}?${query}`;
}
