// Display helpers for the dashboard (ADR 0031 decisions 9, 14 and 18): the
// refresh pace, the merged activity, the New CVEs figure, the note of an
// alert row, the budget bars and the pills of the inputs and outputs.
import type {
  ChannelState,
  CveSeverity,
  DashboardAlert,
  DashboardFinding,
  DashboardResponse,
  DashboardWebhook,
} from "../api/types";
import { severities } from "../cve/format";
import type { Pill } from "../investigations/format";

/** idlePollMs is the pace while nothing is open. */
const idlePollMs = 15_000;

/** openPollMs is the pace while a run, a scan or a send is under way. */
const openPollMs = 5_000;

/** activityRows is how many rows All shows. */
const activityRows = 20;

/**
 * dashboardPollMs is the pace of GET /api/dashboard after the answer data
 * (undefined: none yet), before a failure slows or stops it (pollEvery).
 */
export function dashboardPollMs(
  data: Pick<DashboardResponse, "runs" | "cves" | "channels"> | undefined,
): number {
  const open =
    data !== undefined &&
    (data.runs.investigating > 0 ||
      data.runs.queued > 0 ||
      data.cves.scan.active ||
      data.channels.some((c) => c.state === "retrying"));
  return open ? openPollMs : idlePollMs;
}

/** ActivityRow is one row of Recent activity. */
export type ActivityRow =
  | { kind: "alert"; at: string; alert: DashboardAlert }
  | { kind: "finding"; at: string; finding: DashboardFinding };

/** alertRows are the rows of alerts. */
export function alertRows(alerts: DashboardAlert[]): ActivityRow[] {
  return alerts.map((alert) => ({ kind: "alert", at: alert.at, alert }));
}

/** findingRows are the rows of findings. */
export function findingRows(findings: DashboardFinding[]): ActivityRow[] {
  return findings.map((finding) => ({ kind: "finding", at: finding.at, finding }));
}

/**
 * mergeActivity is the newest 20 of both lists. Rows with the same time keep
 * the server's order, alerts before findings: the sort is stable.
 */
export function mergeActivity(
  alerts: DashboardAlert[],
  findings: DashboardFinding[],
): ActivityRow[] {
  return [...alertRows(alerts), ...findingRows(findings)]
    .sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
    .slice(0, activityRows);
}

/** NewCveFigure is what the New CVEs figure shows. */
export type NewCveFigure = {
  /** count is that of band, the most severe one with New findings; 0 when there is none. */
  count: number;
  band: CveSeverity | null;
  /** others are the other bands that have any, most severe first. */
  others: { band: CveSeverity; count: number }[];
  /** urgent tints the card red: band is high or critical. */
  urgent: boolean;
};

/** newCveFigure reads the figure from the New findings by severity. */
export function newCveFigure(counts: Record<CveSeverity, number>): NewCveFigure {
  const [first, ...others] = severities
    .map((band) => ({ band, count: counts[band] }))
    .filter((b) => b.count > 0);
  if (first === undefined) {
    return { count: 0, band: null, others: [], urgent: false };
  }
  return { ...first, others, urgent: first.band === "critical" || first.band === "high" };
}

/** shortReason is the note of a failed or skipped run; null for a reason this build does not know. */
function shortReason(endReason: string | null): string | null {
  switch (endReason) {
    case "queue_full":
      return "Queue was full";
    case "budget_tokens":
      return "Token budget reached";
    case "budget_turns":
      return "Turn budget reached";
    case "budget_time":
      return "Time budget reached";
    case "filter_failed":
      return "Secret filter failed";
    case "investigator_off":
      return "Investigator off or disabled";
    case "investigator_failed":
      return "Investigator failed";
    case "credential_expired":
      return "Credential expired";
    default:
      return null;
  }
}

/**
 * alertNote is the note under an alert row's pill, or null. An event attached
 * to an investigation names it and nothing else.
 */
export function alertNote(
  a: Pick<
    DashboardAlert,
    "first" | "investigation_id" | "state" | "end_reason" | "turns" | "has_fix"
  >,
  budgetTurns: number,
): string | null {
  if (!a.first) {
    return `Attached to #${a.investigation_id}`;
  }
  switch (a.state) {
    case "investigating":
      return `Turn ${a.turns} of ${budgetTurns}`;
    case "queued":
      return "Waiting to start";
    case "failed":
    case "skipped":
      return shortReason(a.end_reason);
    default:
      return a.has_fix ? "Fix suggested" : null;
  }
}

/** budgetPercent is how much of limit is used, in whole percent, at most 100. */
export function budgetPercent(used: number, limit: number): number {
  return used >= limit ? 100 : Math.round((used / limit) * 100);
}

/** webhookPill says whether a source is set and has called. */
export function webhookPill(w: Pick<DashboardWebhook, "state" | "last_accepted_at">): Pill {
  if (w.state !== "set") {
    return { className: "pill p-neutral", text: "Not set" };
  }
  if (w.last_accepted_at === null) {
    return { className: "pill p-neutral", text: "No calls yet" };
  }
  return { className: "pill p-success", text: "Receiving" };
}

/**
 * osvScan is the daily scan's pill, by the precedence of ADR 0020 decision
 * 18, and the time beside it: the failed scan's own when it failed, else the
 * latest finished one's.
 */
export function osvScan(scan: DashboardResponse["cves"]["scan"]): { pill: Pill; at: string | null } {
  if (scan.active) {
    return { pill: { className: "pill p-info", text: "Scanning" }, at: scan.last_at };
  }
  if (scan.failed_at !== null) {
    return { pill: { className: "pill p-danger", text: "Failed" }, at: scan.failed_at };
  }
  if (scan.last_at === null) {
    return { pill: { className: "pill p-neutral", text: "Not scanned yet" }, at: null };
  }
  return { pill: { className: "pill p-success", text: "Done" }, at: scan.last_at };
}

/** channelPill is the pill of a channel's latest send. */
export function channelPill(state: ChannelState): Pill {
  switch (state) {
    case "working":
      return { className: "pill p-success", text: "Sent" };
    case "retrying":
      return { className: "pill p-warning", text: "Retrying" };
    case "failed":
      return { className: "pill p-danger", text: "Failed" };
    case "none":
      return { className: "pill p-neutral", text: "No sends yet" };
    case "not_configured":
      return { className: "pill p-neutral", text: "Not configured" };
    default:
      return { className: "pill p-neutral", text: String(state) };
  }
}
