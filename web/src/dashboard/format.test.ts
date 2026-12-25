import { describe, expect, it } from "vitest";
import type {
  ChannelState,
  DashboardAlert,
  DashboardFinding,
  DashboardResponse,
  InvestigationRunState,
} from "../api/types";
import {
  alertNote,
  budgetPercent,
  channelPill,
  dashboardPollMs,
  mergeActivity,
  newCveFigure,
  osvScan,
  webhookPill,
} from "./format";

/** What dashboardPollMs reads, with nothing open. */
type Pace = Parameters<typeof dashboardPollMs>[0];

/** An answer with nothing open. */
function idle(): NonNullable<Pace> {
  return {
    runs: { investigating: 0, queued: 0, limit: 2, current: [] },
    cves: {
      new: { critical: 0, high: 0, medium: 0, low: 0 },
      scan: { last_at: null, failed_at: null, active: false },
    },
    channels: [
      { channel: "email", state: "working", failed_attempts: 0, last_at: null },
      { channel: "chat", state: "failed", failed_attempts: 4, last_at: null },
    ],
  };
}

/** An alert event of a first, reported alert, with over in place of its members. */
function alert(over: Partial<DashboardAlert> = {}): DashboardAlert {
  return {
    event_id: 1,
    at: "2026-11-27T02:31:00Z",
    severity: "high",
    investigation_id: 42,
    title: "Error rate above 5%",
    source: "newrelic",
    project_id: 3,
    project: "storefront",
    first: true,
    state: "reported",
    end_reason: null,
    turns: 7,
    has_fix: false,
    ...over,
  };
}

/** A new finding, with over in place of its members. */
function finding(over: Partial<DashboardFinding> = {}): DashboardFinding {
  return {
    finding_id: 1,
    at: "2026-11-27T01:10:00Z",
    severity: "high",
    advisory_id: "CVE-2026-31842",
    package: "guzzlehttp/guzzle",
    installed: "7.8.1",
    fixed: "7.9.2",
    source: "composer.lock",
    project_id: 3,
    project: "storefront",
    state: "open",
    new: true,
    ...over,
  };
}

describe("dashboardPollMs", () => {
  it("is 15 seconds before the first answer and while nothing is open", () => {
    expect(dashboardPollMs(undefined)).toBe(15_000);
    expect(dashboardPollMs(idle())).toBe(15_000);
  });

  const open: [string, (d: Pick<DashboardResponse, "runs" | "cves" | "channels">) => void][] = [
    ["a run is investigating", (d) => (d.runs.investigating = 1)],
    ["a run is queued", (d) => (d.runs.queued = 1)],
    ["a scan is active", (d) => (d.cves.scan.active = true)],
    ["a channel is retrying", (d) => (d.channels[1].state = "retrying")],
  ];
  it.each(open)("is 5 seconds while %s", (_name, change) => {
    const d = idle();
    change(d);
    expect(dashboardPollMs(d)).toBe(5_000);
  });
});

describe("mergeActivity", () => {
  /** The rows as "a<event id>" and "f<finding id>". */
  function ids(alerts: DashboardAlert[], findings: DashboardFinding[]) {
    return mergeActivity(alerts, findings).map((r) =>
      r.kind === "alert" ? `a${r.alert.event_id}` : `f${r.finding.finding_id}`,
    );
  }

  it("orders by time, alerts first at the same time, each list in the server's order", () => {
    const scan = "2026-11-27T02:00:00Z";
    expect(
      ids(
        [
          alert({ event_id: 9, at: "2026-11-27T02:31:00Z" }),
          // The same moment as the scan, written with a fraction.
          alert({ event_id: 4, at: "2026-11-27T02:00:00.000Z" }),
          alert({ event_id: 7, at: scan }),
          alert({ event_id: 2, at: "2026-11-26T15:14:00Z" }),
        ],
        [
          finding({ finding_id: 30, at: scan }),
          finding({ finding_id: 12, at: scan }),
          finding({ finding_id: 5, at: "2026-11-26T23:00:00Z" }),
        ],
      ),
    ).toEqual(["a9", "a4", "a7", "f30", "f12", "f5", "a2"]);
  });

  it("keeps the newest 20", () => {
    const at = (minute: number) => `2026-11-27T02:${String(minute).padStart(2, "0")}:00Z`;
    const alerts = Array.from({ length: 20 }, (_, i) => alert({ event_id: i, at: at(59 - 2 * i) }));
    const findings = Array.from({ length: 20 }, (_, i) =>
      finding({ finding_id: i, at: at(58 - 2 * i) }),
    );
    const got = ids(alerts, findings);
    expect(got).toHaveLength(20);
    expect(got.slice(0, 3)).toEqual(["a0", "f0", "a1"]);
    expect(got[19]).toBe("f9");
  });

  it("is empty for no alert and no finding", () => {
    expect(mergeActivity([], [])).toEqual([]);
  });
});

describe("newCveFigure", () => {
  const none = { critical: 0, high: 0, medium: 0, low: 0 };

  it("is 0 alone when nothing is new", () => {
    expect(newCveFigure(none)).toEqual({ count: 0, band: null, others: [], urgent: false });
  });

  it("is not urgent for low findings only", () => {
    expect(newCveFigure({ ...none, low: 3 })).toEqual({
      count: 3,
      band: "low",
      others: [],
      urgent: false,
    });
  });

  it("names the other bands that have any after the most severe one", () => {
    expect(newCveFigure({ ...none, high: 2, medium: 1 })).toEqual({
      count: 2,
      band: "high",
      others: [{ band: "medium", count: 1 }],
      urgent: true,
    });
  });

  it("puts critical first", () => {
    expect(newCveFigure({ critical: 1, high: 4, medium: 0, low: 2 })).toEqual({
      count: 1,
      band: "critical",
      others: [
        { band: "high", count: 4 },
        { band: "low", count: 2 },
      ],
      urgent: true,
    });
  });
});

describe("alertNote", () => {
  it.each<[InvestigationRunState | null, string | null]>([
    ["investigating", "Turn 7 of 30"],
    ["queued", "Waiting to start"],
    ["reported", null],
    ["stopped", null],
    [null, null],
  ])("of a first row in state %s is %s", (state, note) => {
    expect(alertNote(alert({ state }), 30)).toBe(note);
  });

  it.each(["reported", "stopped"] as const)("says that a %s run suggests a fix", (state) => {
    expect(alertNote(alert({ state, has_fix: true }), 30)).toBe("Fix suggested");
  });

  it.each([
    ["skipped", "queue_full", "Queue was full"],
    ["failed", "budget_tokens", "Token budget reached"],
    ["failed", "budget_turns", "Turn budget reached"],
    ["failed", "budget_time", "Time budget reached"],
    ["failed", "filter_failed", "Secret filter failed"],
    ["failed", "investigator_off", "Investigator off or disabled"],
    ["failed", "investigator_failed", "Investigator failed"],
    ["failed", "credential_expired", "Credential expired"],
  ] as const)("of a %s run with %s is %s", (state, end_reason, note) => {
    expect(alertNote(alert({ state, end_reason }), 30)).toBe(note);
  });

  it.each([null, "a_reason_this_build_does_not_know"])("is null for the reason %s", (end_reason) => {
    expect(alertNote(alert({ state: "failed", end_reason }), 30)).toBeNull();
  });

  it.each<InvestigationRunState | null>(["investigating", "reported", "failed", null])(
    "of an attached row in state %s names only the investigation",
    (state) => {
      const a = alert({ first: false, state, end_reason: "budget_time", has_fix: true });
      expect(alertNote(a, 30)).toBe("Attached to #42");
    },
  );
});

describe("budgetPercent", () => {
  it.each([
    [0, 200_000, 0],
    [41_200, 200_000, 21],
    [200_000, 200_000, 100],
    [260_000, 200_000, 100],
  ])("of %i against %i is %i", (used, limit, percent) => {
    expect(budgetPercent(used, limit)).toBe(percent);
  });
});

describe("the inputs and outputs", () => {
  const at = "2026-11-27T02:31:00Z";

  it.each([
    ["set", at, "Receiving", "p-success"],
    ["set", null, "No calls yet", "p-neutral"],
    ["not_set", null, "Not set", "p-neutral"],
  ] as const)("a webhook that is %s with last call %s reads %s", (state, last, text, cls) => {
    expect(webhookPill({ state, last_accepted_at: last })).toEqual({
      className: `pill ${cls}`,
      text,
    });
  });

  const failed = "2026-11-27T01:00:00Z";
  it.each([
    [{ active: true, failed_at: failed, last_at: at }, "Scanning", "p-info", at],
    [{ active: true, failed_at: null, last_at: null }, "Scanning", "p-info", null],
    [{ active: false, failed_at: failed, last_at: at }, "Failed", "p-danger", failed],
    [{ active: false, failed_at: failed, last_at: null }, "Failed", "p-danger", failed],
    [{ active: false, failed_at: null, last_at: null }, "Not scanned yet", "p-neutral", null],
    [{ active: false, failed_at: null, last_at: at }, "Done", "p-success", at],
  ])("the scan %o reads %s", (scan, text, cls, time) => {
    expect(osvScan(scan)).toEqual({ pill: { className: `pill ${cls}`, text }, at: time });
  });

  it.each<[ChannelState, string, string]>([
    ["working", "Sent", "p-success"],
    ["retrying", "Retrying", "p-warning"],
    ["failed", "Failed", "p-danger"],
    ["none", "No sends yet", "p-neutral"],
    ["not_configured", "Not configured", "p-neutral"],
  ])("a channel in state %s reads %s", (state, text, cls) => {
    expect(channelPill(state)).toEqual({ className: `pill ${cls}`, text });
  });
});
