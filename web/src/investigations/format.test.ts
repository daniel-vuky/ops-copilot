import { describe, expect, it } from "vitest";
import type { DeliveryState, InvestigationRunDetail, InvestigationRunSummary } from "../api/types";
import {
  budgetParts,
  deliveryNote,
  deliveryPill,
  displayTitle,
  failureSentence,
  findingLabel,
  formatClock,
  formatDuration,
  formatUsedTokens,
  investigationsPath,
  leftOutText,
  originText,
  readFilter,
  readRun,
  severityPill,
  sourceName,
  statePill,
  stepSourceLabel,
  stopText,
} from "./format";

/** run builds a run summary with over's fields. */
function run(over: Partial<InvestigationRunSummary>): InvestigationRunSummary {
  return {
    number: 1,
    origin: "alert",
    requested_by: null,
    state: "reported",
    end_reason: null,
    stopped_by: null,
    stop_requested_at: null,
    created_at: "2026-11-27T02:31:00Z",
    started_at: null,
    finished_at: null,
    ...over,
  };
}

describe("severityPill", () => {
  it("names the severity and its class", () => {
    expect(severityPill("high")).toEqual({ className: "sev sev-high", text: "High" });
    expect(severityPill("critical")).toEqual({ className: "sev sev-critical", text: "Critical" });
  });

  it("gives an unknown severity the plain badge", () => {
    expect(severityPill("odd")).toEqual({ className: "sev", text: "Odd" });
  });
});

describe("statePill", () => {
  it.each([
    ["queued", "pill p-info", "Queued"],
    ["investigating", "pill p-info", "Investigating"],
    ["reported", "pill p-success", "Reported"],
    ["failed", "pill p-danger", "Failed"],
    ["stopped", "pill p-neutral", "Stopped"],
    ["skipped", "pill p-neutral", "Skipped"],
    [null, "pill p-neutral", "No run"],
  ] as const)("for %s is %s %s", (state, className, text) => {
    expect(statePill(state)).toEqual({ className, text });
  });
});

describe("deliveryPill", () => {
  it.each([
    ["waiting", "pill p-neutral", "Waiting"],
    ["retrying", "pill p-warning", "Retrying · 2 failed"],
    ["sent", "pill p-success", "Sent"],
    ["failed", "pill p-danger", "Failed"],
    ["skipped", "pill p-neutral", "Not sent"],
    ["no_recipients", "pill p-neutral", "Not sent"],
    ["not_sent", "pill p-neutral", "Not sent"],
    ["not_configured", "pill p-neutral", "Not configured"],
    ["paused", "pill p-neutral", "paused"],
  ])("for %s is %s %s", (state, className, text) => {
    expect(deliveryPill({ state: state as DeliveryState, attempts: 2 })).toEqual({ className, text });
  });
});

describe("deliveryNote", () => {
  it("says when a waiting report is sent only while the run is open", () => {
    expect(deliveryNote("waiting", "queued")).toBe("when done");
    expect(deliveryNote("waiting", "investigating")).toBe("when done");
    expect(deliveryNote("waiting", "reported")).toBeNull();
    expect(deliveryNote("waiting", "failed")).toBeNull();
  });

  it.each([
    ["retrying", null],
    ["sent", null],
    ["failed", null],
    ["skipped", "no recipient may receive mail"],
    ["no_recipients", "the project has no recipients"],
    ["not_sent", null],
    ["not_configured", null],
  ] as const)("for %s is %s", (state, want) => {
    expect(deliveryNote(state, "investigating")).toBe(want);
  });
});

describe("leftOutText", () => {
  it.each([
    ["not_allowed", "not on the allowlist"],
    ["invalid", "refused"],
    ["refused", "refused"],
    ["550 5.1.1", "refused"],
  ])("for %s is %s", (reason, want) => {
    expect(leftOutText(reason)).toBe(want);
  });
});

describe("sourceName and displayTitle", () => {
  it("name the alert source", () => {
    expect(sourceName("newrelic")).toBe("New Relic");
    expect(sourceName("azure")).toBe("Azure Monitor");
  });

  it("stand in for an empty title only", () => {
    expect(displayTitle({ title: "", source: "azure" })).toBe("Alert from Azure Monitor");
    expect(displayTitle({ title: "", source: "newrelic" })).toBe("Alert from New Relic");
    expect(displayTitle({ title: "High error rate", source: "azure" })).toBe("High error rate");
  });
});

describe("stepSourceLabel", () => {
  it.each([
    ["docs", "Docs"],
    ["newrelic", "New Relic"],
    ["company", "Company MCP"],
    ["other", "Other"],
  ])("for %s is %s", (source, want) => {
    expect(stepSourceLabel(source)).toBe(want);
  });
});

describe("findingLabel", () => {
  it.each([
    ["queued", "Finding so far"],
    ["investigating", "Finding so far"],
    ["reported", "Finding"],
    ["failed", "Partial finding"],
    ["stopped", "Partial finding"],
    ["skipped", "Finding"],
  ] as const)("for %s is %s", (state, want) => {
    expect(findingLabel(state)).toBe(want);
  });
});

describe("failureSentence", () => {
  const spend: InvestigationRunDetail["spend"] = { tokens: 201412, turns: 30, running_ms: 600000 };

  it.each([
    ["failed", "budget_tokens", "Failed: token budget reached at 201k tokens."],
    ["failed", "budget_turns", "Failed: turn budget reached after 30 turns."],
    ["failed", "budget_time", "Failed: time budget reached after 10m 00s."],
    ["failed", "filter_failed", "Failed: a check for secrets failed, so no report was kept."],
    ["failed", "investigator_off", "Failed: the investigator is off or disabled on this server."],
    ["failed", "investigator_failed", "Failed: the investigator stopped with an error."],
    [
      "failed",
      "credential_expired",
      "Failed: the CLI credential expired. An admin must sign in to Claude again.",
    ],
    ["failed", null, "Failed."],
    ["failed", "something_new", "Failed."],
    ["skipped", "queue_full", "Not investigated: the queue was full."],
    ["skipped", "something_new", "Not investigated."],
    ["skipped", null, "Not investigated."],
    ["reported", null, null],
    ["stopped", null, null],
    ["queued", null, null],
    ["investigating", null, null],
  ] as const)("for %s with %s is %s", (state, end_reason, want) => {
    expect(failureSentence({ state, end_reason, spend })).toBe(want);
  });
});

describe("spend", () => {
  it.each([
    [0, "0"],
    [999, "999"],
    [1000, "1k"],
    [41250, "41k"],
    [41999, "41k"],
  ])("shows %d used tokens as %s", (n, want) => {
    expect(formatUsedTokens(n)).toBe(want);
  });

  it.each([
    [0, "0m 00s"],
    [7000, "0m 07s"],
    [7999, "0m 07s"],
    [192000, "3m 12s"],
    [600000, "10m 00s"],
  ])("shows %d ms as %s", (ms, want) => {
    expect(formatDuration(ms)).toBe(want);
  });

  it("is shown against the budget", () => {
    expect(
      budgetParts(
        { tokens: 41250, turns: 7, running_ms: 192000 },
        { tokens: 200000, turns: 30, minutes: 10 },
      ),
    ).toEqual({ tokens: "41k / 200k", tokensTitle: "41250", turns: "7 / 30", time: "3m 12s / 10m" });
  });
});

describe("formatClock", () => {
  it.each([
    ["2026-11-27T02:31:40Z", "Asia/Ho_Chi_Minh", "09:31:40"],
    ["2026-11-27T02:31:40Z", "Nowhere/Zone", "02:31:40"],
    ["2026-11-27T00:00:05Z", "UTC", "00:00:05"],
    ["bad", "UTC", "bad"],
  ])("shows %s in %s as %s", (iso, zone, want) => {
    expect(formatClock(iso, zone)).toBe(want);
  });
});

describe("originText", () => {
  it("says what started the run", () => {
    expect(originText(run({}))).toBe("From the alert");
    expect(originText(run({ origin: "rerun", requested_by: "mia@example.org" }))).toBe(
      "Run again by mia@example.org",
    );
  });
});

describe("stopText", () => {
  it("says who stopped the run, or asked to", () => {
    expect(stopText(run({ state: "stopped", stopped_by: "lan@example.org" }))).toBe(
      "Stopped by lan@example.org",
    );
    expect(stopText(run({ state: "failed", stopped_by: "lan@example.org" }))).toBe(
      "Stop asked by lan@example.org",
    );
    expect(stopText(run({ state: "stopped" }))).toBeNull();
    expect(stopText(run({}))).toBeNull();
  });
});

describe("readFilter", () => {
  it.each([
    ["filter=open", "open"],
    ["filter=failed", "failed"],
    ["filter=all", "all"],
    ["filter=OPEN", "all"],
    ["filter=bogus", "all"],
    ["", "all"],
  ])("reads %j as %s", (query, want) => {
    expect(readFilter(new URLSearchParams(query))).toBe(want);
  });
});

describe("readRun", () => {
  it.each([
    ["run=2", 2],
    ["run=0", null],
    ["run=02", null],
    ["run=abc", null],
    ["run=", null],
    ["", null],
  ])("reads %j as %s", (query, want) => {
    expect(readRun(new URLSearchParams(query))).toBe(want);
  });
});

describe("investigationsPath", () => {
  it.each([
    [42, "open", 2, "/investigations/42?filter=open&run=2"],
    [42, "all", null, "/investigations/42"],
    [42, "all", 2, "/investigations/42?run=2"],
    [null, "failed", null, "/investigations?filter=failed"],
    [null, "all", null, "/investigations"],
  ] as const)("%s %s %s", (id, filter, runNumber, want) => {
    expect(investigationsPath(id, filter, runNumber)).toBe(want);
  });
});
