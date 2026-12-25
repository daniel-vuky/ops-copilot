import { onlineManager, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DashboardAlert, DashboardFinding, DashboardResponse } from "../api/types";
import { queryClient } from "../app/queryClient";
import { apiError, json, mockFetch, never, type FetchHandler } from "../test/fetch";
import { DashboardPage } from "./DashboardPage";

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  onlineManager.setOnline(true);
  vi.useRealTimers();
});

/** The first alert of the design. */
const alert42: DashboardAlert = {
  event_id: 88,
  at: "2026-11-27T02:31:00Z",
  severity: "high",
  investigation_id: 42,
  title: "Error rate above 5% for 5 min",
  source: "newrelic",
  project_id: 3,
  project: "storefront",
  first: true,
  state: "investigating",
  end_reason: null,
  turns: 7,
  has_fix: false,
};

/** The first finding of the design. */
const finding12: DashboardFinding = {
  finding_id: 12,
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
};

/** The design's data (design/ui/Main.dc.html); now is 09:38 in Ho Chi Minh City. */
function design(): DashboardResponse {
  return {
    display_tz: "Asia/Ho_Chi_Minh",
    now: "2026-11-27T02:38:00Z",
    alerts: { newrelic: 3, azure: 1 },
    runs: {
      investigating: 1,
      queued: 1,
      limit: 2,
      current: [
        {
          investigation_id: 42,
          title: "Error rate above 5% on checkout-api",
          source: "newrelic",
          number: 1,
          started_at: "2026-11-27T02:31:00Z",
          turns: 7,
          tokens: 41_200,
          running_ms: 192_000,
        },
      ],
    },
    budget: { tokens: 200_000, turns: 30, minutes: 10 },
    cves: {
      new: { critical: 0, high: 2, medium: 0, low: 0 },
      scan: { last_at: "2026-11-26T23:00:00Z", failed_at: null, active: false },
    },
    documents: { count: 128, size_bytes: 77_594_624, without_text: 3 },
    activity: {
      alerts: [
        alert42,
        {
          ...alert42,
          event_id: 87,
          at: "2026-11-27T01:52:00Z",
          severity: "medium",
          investigation_id: 41,
          title: "HTTP 5xx above 50 per minute",
          source: "azure",
          state: "reported",
          has_fix: true,
        },
        {
          ...alert42,
          event_id: 80,
          at: "2026-11-26T15:14:00Z",
          severity: "low",
          investigation_id: 39,
          title: "Apdex below 0.85",
          project: "payments",
          first: false,
          state: "reported",
          has_fix: true,
        },
        {
          ...alert42,
          event_id: 79,
          at: "2026-11-26T11:03:00Z",
          severity: "medium",
          investigation_id: 38,
          title: "Memory above 90% on worker",
          project: "payments",
          state: "failed",
          end_reason: "budget_time",
        },
      ],
      findings: [
        finding12,
        {
          ...finding12,
          finding_id: 13,
          advisory_id: "CVE-2026-29910",
          package: "axios",
          installed: "1.7.2",
          fixed: "1.7.9",
          source: "package-lock.json",
          project: "payments",
        },
      ],
    },
    webhooks: [
      { source: "newrelic", state: "set", last_accepted_at: "2026-11-27T02:31:00Z" },
      { source: "azure", state: "set", last_accepted_at: "2026-11-27T01:52:00Z" },
    ],
    channels: [
      { channel: "email", state: "working", failed_attempts: 0, last_at: "2026-11-27T01:58:00Z" },
      { channel: "chat", state: "retrying", failed_attempts: 1, last_at: "2026-11-27T01:58:00Z" },
    ],
  };
}

/** A new install: nothing set, nothing scanned, nothing stored. */
function emptyInstall(): DashboardResponse {
  return {
    display_tz: "UTC",
    now: "2026-11-27T02:38:00Z",
    alerts: { newrelic: 0, azure: 0 },
    runs: { investigating: 0, queued: 0, limit: 2, current: [] },
    budget: { tokens: 200_000, turns: 30, minutes: 10 },
    cves: {
      new: { critical: 0, high: 0, medium: 0, low: 0 },
      scan: { last_at: null, failed_at: null, active: false },
    },
    documents: { count: 0, size_bytes: 0, without_text: 0 },
    activity: { alerts: [], findings: [] },
    webhooks: [
      { source: "newrelic", state: "not_set", last_accepted_at: null },
      { source: "azure", state: "not_set", last_accepted_at: null },
    ],
    channels: [
      { channel: "email", state: "not_configured", failed_attempts: 0, last_at: null },
      { channel: "chat", state: "not_configured", failed_attempts: 0, last_at: null },
    ],
  };
}

/** The design's data with nothing open, so the page is fetched every 15 seconds. */
function quiet(): DashboardResponse {
  const d = design();
  d.runs = { ...d.runs, investigating: 0, queued: 0, current: [] };
  d.channels[1].state = "working";
  return d;
}

/** Lets ms pass, with the requests and renders that fall due (see Layout.test.tsx). */
async function pass(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
    await vi.advanceTimersByTimeAsync(1);
  });
}

/** Renders the page with GET /api/dashboard answered by handler; returns the requests. */
async function renderPage(handler: FetchHandler) {
  const calls = mockFetch(handler);
  const router = createMemoryRouter([{ path: "*", element: <DashboardPage /> }]);
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  await pass(0);
  return calls;
}

/** Renders the page with the answer data. */
function show(data: DashboardResponse) {
  return renderPage(() => json(200, data));
}

/** Hides or shows the tab, as the browser reports it. */
async function setVisible(visible: boolean) {
  vi.spyOn(document, "visibilityState", "get").mockReturnValue(visible ? "visible" : "hidden");
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
    await vi.advanceTimersByTimeAsync(0);
  });
}

/** The figure whose label is name. */
function figure(name: string) {
  const link = screen.getByText(name, { selector: ".overline" }).closest("a");
  expect(link).not.toBeNull();
  return link as HTMLElement;
}

/** The body rows of Recent activity. */
function rows() {
  const region = screen.getByRole("region", { name: "Recent activity" });
  return within(region).getAllByRole("row").slice(1);
}

/** The text of each cell of row. */
function cells(row: HTMLElement) {
  return within(row)
    .getAllByRole("cell")
    .map((c) => c.textContent);
}

/** The items of Inputs and outputs, as text. */
function health() {
  const region = screen.getByRole("region", { name: "Inputs and outputs" });
  return within(region)
    .getAllByRole("listitem")
    .map((li) => [...li.children].map((c) => c.textContent).join(" | "));
}

describe("the figures", () => {
  it("show the design's data and link to their screens", async () => {
    const calls = await show(design());
    expect(calls.map((c) => [c.method, c.url])).toEqual([["GET", "/api/dashboard"]]);

    const alerts = figure("Alerts · last 24 h");
    expect(alerts).toHaveAttribute("href", "/investigations");
    expect(alerts.querySelector(".kpi-v")).toHaveTextContent(/^4$/);
    expect(alerts).toHaveTextContent("3 New Relic · 1 Azure Monitor");

    const runs = figure("Investigating");
    expect(runs).toHaveAttribute("href", "/investigations?filter=open");
    expect(runs.querySelector(".kpi-v")).toHaveTextContent(/^1 \+1 queued$/);
    expect(runs).toHaveTextContent("At most 2 at a time");

    const cves = figure("New CVEs");
    expect(cves).toHaveAttribute("href", "/cve?state=new");
    expect(cves.querySelector(".kpi-v")).toHaveTextContent(/^2 high$/);
    expect(cves).toHaveTextContent(/Scanned 27 Nov 2026 06:00$/);
    expect(cves).toHaveClass("glass-tint-red");

    const documents = figure("Documents");
    expect(documents).toHaveAttribute("href", "/knowledge");
    expect(documents.querySelector(".kpi-v")).toHaveTextContent(/^128$/);
    expect(documents).toHaveTextContent("74 MB · 3 without text");
  });

  it("name every band with new findings and tell of a failed scan", async () => {
    const d = design();
    d.cves.new = { critical: 1, high: 4, medium: 0, low: 2 };
    d.cves.scan.failed_at = "2026-11-27T02:00:00Z";
    await show(d);
    const cves = figure("New CVEs");
    expect(cves.querySelector(".kpi-v")).toHaveTextContent(/^1 critical · 4 high · 2 low$/);
    expect(cves).toHaveTextContent(/Scanned 27 Nov 2026 06:00 · last scan failed$/);
    expect(cves).toHaveClass("glass-tint-red");
  });

  it("are not tinted for medium findings, and tell of a first scan that failed", async () => {
    const d = design();
    d.cves.new = { critical: 0, high: 0, medium: 5, low: 0 };
    d.cves.scan = { last_at: null, failed_at: "2026-11-27T02:00:00Z", active: false };
    await show(d);
    const cves = figure("New CVEs");
    expect(cves.querySelector(".kpi-v")).toHaveTextContent(/^5 medium$/);
    expect(cves.querySelector(".kpi-v")).not.toHaveClass("bad-fg");
    expect(cves).toHaveTextContent(/Not scanned yet · last scan failed$/);
    expect(cves).not.toHaveClass("glass-tint-red");
  });
});

describe("an empty install", () => {
  it("shows zeros and says that there is nothing yet", async () => {
    await show(emptyInstall());
    expect(figure("Alerts · last 24 h").querySelector(".kpi-v")).toHaveTextContent(/^0$/);
    expect(figure("Investigating").querySelector(".kpi-v")).toHaveTextContent(/^0 \+0 queued$/);
    const cves = figure("New CVEs");
    expect(cves.querySelector(".kpi-v")).toHaveTextContent(/^0$/);
    expect(cves).toHaveTextContent(/Not scanned yet$/);
    expect(cves).not.toHaveClass("glass-tint-red");
    expect(figure("Documents")).toHaveTextContent("0 MB · 0 without text");

    expect(rows().map(cells)).toEqual([["No alerts or findings yet."]]);
    const now = screen.getByRole("region", { name: "Investigating now" });
    expect(now).toHaveTextContent("Nothing is being investigated.");
    expect(now.querySelector(".pill")).toBeNull();
    expect(health()).toEqual([
      "New Relic webhook | Not set",
      "Azure Monitor webhook | Not set",
      "OSV daily scan | Not scanned yet",
      "Email (SMTP) | Not configured",
      "Google Chat | Not configured",
    ]);
  });
});

describe("Recent activity", () => {
  it("shows the design's rows, newest first", async () => {
    await show(design());
    expect(rows().map(cells)).toEqual([
      [
        "27 Nov 2026 09:31",
        "High",
        "#42 · Error rate above 5% for 5 minNew Relic",
        "storefront",
        "InvestigatingTurn 7 of 30",
      ],
      [
        "27 Nov 2026 08:52",
        "Medium",
        "#41 · HTTP 5xx above 50 per minuteAzure Monitor",
        "storefront",
        "ReportedFix suggested",
      ],
      [
        "27 Nov 2026 08:10",
        "High",
        "CVE-2026-31842 in guzzlehttp/guzzle 7.8.1OSV · composer.lock",
        "storefront",
        "NewFixed in 7.9.2",
      ],
      [
        "27 Nov 2026 08:10",
        "High",
        "CVE-2026-29910 in axios 1.7.2OSV · package-lock.json",
        "payments",
        "NewFixed in 1.7.9",
      ],
      [
        "26 Nov 2026 22:14",
        "Low",
        "Apdex below 0.85New Relic",
        "payments",
        "ReportedAttached to #39",
      ],
      [
        "26 Nov 2026 18:03",
        "Medium",
        "#38 · Memory above 90% on workerNew Relic",
        "payments",
        "FailedTime budget reached",
      ],
    ]);
    expect(rows().map((r) => within(r).getByRole("link").getAttribute("href"))).toEqual([
      "/investigations/42",
      "/investigations/41",
      "/cve/findings/12",
      "/cve/findings/13",
      "/investigations/39",
      "/investigations/38",
    ]);
  });

  it("filters by the pressed button without a request", async () => {
    const calls = await show(design());
    const group = screen.getByRole("group", { name: "Filter activity" });
    const pressed = () =>
      within(group)
        .getAllByRole("button")
        .map((b) => `${b.textContent} ${b.getAttribute("aria-pressed")}`);
    expect(pressed()).toEqual(["All true", "Alerts false", "CVE false"]);

    fireEvent.click(within(group).getByRole("button", { name: "Alerts" }));
    expect(pressed()).toEqual(["All false", "Alerts true", "CVE false"]);
    expect(rows().map((r) => cells(r)[1])).toEqual(["High", "Medium", "Low", "Medium"]);

    fireEvent.click(within(group).getByRole("button", { name: "CVE" }));
    expect(pressed()).toEqual(["All false", "Alerts false", "CVE true"]);
    expect(rows().map((r) => within(r).getByRole("link").textContent)).toEqual([
      "CVE-2026-31842 in guzzlehttp/guzzle 7.8.1",
      "CVE-2026-29910 in axios 1.7.2",
    ]);

    await pass(0);
    expect(calls).toHaveLength(1);
  });

  it("says which kind is missing", async () => {
    await show(emptyInstall());
    fireEvent.click(screen.getByRole("button", { name: "Alerts" }));
    expect(rows().map(cells)).toEqual([["No alerts yet."]]);
    fireEvent.click(screen.getByRole("button", { name: "CVE" }));
    expect(rows().map(cells)).toEqual([["No CVE findings yet."]]);
  });

  it("shows an alert with an empty title and no run", async () => {
    const d = design();
    d.activity = { alerts: [{ ...alert42, title: "", state: null, turns: 0 }], findings: [] };
    await show(d);
    const [row] = rows();
    expect(within(row).getByRole("link", { name: "#42 · Alert from New Relic" })).toHaveAttribute(
      "href",
      "/investigations/42",
    );
    expect(cells(row)[4]).toBe("No run");
  });

  it("shows a finding's other states, a hand entry and no fix", async () => {
    const d = design();
    d.activity = {
      alerts: [],
      findings: [
        { ...finding12, finding_id: 1, new: false, source: "by_hand", fixed: null },
        { ...finding12, finding_id: 2, state: "ignored" },
        { ...finding12, finding_id: 3, state: "resolved" },
      ],
    };
    await show(d);
    expect(rows().map((r) => cells(r)[4])).toEqual([
      "Open",
      "IgnoredFixed in 7.9.2",
      "ResolvedFixed in 7.9.2",
    ]);
    expect(cells(rows()[0])[2]).toMatch(/OSV · entered by hand$/);
  });

  it("shows HTML in any server string as its characters", async () => {
    const html = "<img src=x onerror=alert(1)>";
    const d = design();
    d.runs.current[0].title = html;
    d.activity = {
      alerts: [{ ...alert42, title: html, project: html, source: html }],
      findings: [
        {
          ...finding12,
          advisory_id: html,
          package: html,
          installed: html,
          fixed: html,
          source: html,
          project: html,
        },
      ],
    };
    await show(d);
    expect(document.querySelector("img")).toBeNull();
    const [a, f] = rows().map(cells);
    expect(a[2]).toBe(`#42 · ${html}${html}`);
    expect(a[3]).toBe(html);
    expect(f[2]).toBe(`${html} in ${html} ${html}OSV · ${html}`);
    expect(f[4]).toBe(`NewFixed in ${html}`);
    expect(screen.getByRole("region", { name: "Investigating now" })).toHaveTextContent(html);
  });
});

describe("Investigating now", () => {
  it("shows the run's spend against the budget", async () => {
    await show(design());
    const now = screen.getByRole("region", { name: "Investigating now" });
    expect(now.querySelector(".card-h .pill")).toHaveTextContent("Investigating");
    expect(
      within(now).getByRole("link", { name: "#42 · Error rate above 5% on checkout-api" }),
    ).toHaveAttribute("href", "/investigations/42");
    expect(now).toHaveTextContent("Started 09:31 · turn 7 of 30");
    expect(within(now).getByText("41k / 200k")).toHaveAttribute("title", "41200");
    expect(within(now).getByText("3m 12s / 10m")).toBeInTheDocument();

    const tokens = within(now).getByRole("img", { name: "21% of the token budget used" });
    expect(tokens.querySelector("rect")).toHaveAttribute("width", "21%");
    const time = within(now).getByRole("img", { name: "32% of the time budget used" });
    expect(time.querySelector("rect")).toHaveAttribute("width", "32%");
    expect(document.querySelector("[style]")).toBeNull();
  });

  it("shows two runs, one with no title and no start, and a bar full above its budget", async () => {
    const d = design();
    d.runs.current.push({
      investigation_id: 40,
      title: "",
      source: "azure",
      number: 2,
      started_at: null,
      turns: 30,
      tokens: 250_000,
      running_ms: 660_000,
    });
    await show(d);
    const now = screen.getByRole("region", { name: "Investigating now" });
    expect(within(now).getAllByRole("link").map((l) => l.textContent)).toEqual([
      "#42 · Error rate above 5% on checkout-api",
      "#40 · Alert from Azure Monitor",
    ]);
    expect(within(now).getByText(/^Turn/)).toHaveTextContent(/^Turn 30 of 30$/);
    expect(
      within(now).getByRole("img", { name: "100% of the token budget used" }).querySelector("rect"),
    ).toHaveAttribute("width", "100%");
    expect(
      within(now).getByRole("img", { name: "100% of the time budget used" }),
    ).toBeInTheDocument();
  });
});

describe("Inputs and outputs", () => {
  it("shows the design's rows", async () => {
    await show(design());
    expect(health()).toEqual([
      "New Relic webhook | Receiving | 09:31",
      "Azure Monitor webhook | Receiving | 08:52",
      "OSV daily scan | Done | 06:00",
      "Email (SMTP) | Sent | 08:58",
      "Google Chat1 failed attempt | Retrying | 08:58",
    ]);
  });

  it("shows the other states, with the failed scan's own time", async () => {
    const d = design();
    d.webhooks[0].last_accepted_at = null;
    d.webhooks[1] = { source: "azure", state: "not_set", last_accepted_at: null };
    d.cves.scan.failed_at = "2026-11-27T01:05:00Z";
    d.channels[0] = { channel: "email", state: "retrying", failed_attempts: 3, last_at: null };
    d.channels[1] = {
      channel: "chat",
      state: "failed",
      failed_attempts: 4,
      last_at: "2026-11-25T10:00:00Z",
    };
    await show(d);
    expect(health()).toEqual([
      "New Relic webhook | No calls yet",
      "Azure Monitor webhook | Not set",
      "OSV daily scan | Failed | 08:05",
      "Email (SMTP)3 failed attempts | Retrying",
      "Google Chat | Failed | 25 Nov 2026 17:00",
    ]);
  });

  it("shows a scan under way and a channel with no send", async () => {
    const d = design();
    d.cves.scan = { last_at: null, failed_at: "2026-11-27T01:05:00Z", active: true };
    d.channels[1] = { channel: "chat", state: "none", failed_attempts: 0, last_at: null };
    await show(d);
    expect(health()[2]).toBe("OSV daily scan | Scanning");
    expect(health()[4]).toBe("Google Chat | No sends yet");
  });

  it("shows every time in display_tz, today being the day there", async () => {
    const d = design();
    d.display_tz = "America/New_York"; // 21:38 on 26 November
    await show(d);
    expect(health().slice(0, 3)).toEqual([
      "New Relic webhook | Receiving | 21:31",
      "Azure Monitor webhook | Receiving | 20:52",
      "OSV daily scan | Done | 18:00",
    ]);
    expect(cells(rows()[0])[0]).toBe("26 Nov 2026 21:31");
    expect(figure("New CVEs")).toHaveTextContent("Scanned 26 Nov 2026 18:00");
    expect(screen.getByText(/^Started/)).toHaveTextContent("Started 21:31");
  });
});

describe("a failed fetch", () => {
  it("keeps the figures under an error with Retry, which fetches at once", async () => {
    let answer = () => json(200, quiet());
    const calls = await renderPage(() => answer());
    expect(screen.queryByRole("alert")).toBeNull();

    answer = () => apiError(500, "internal");
    await pass(15_000);
    expect(calls).toHaveLength(2);
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Could not refresh the dashboard");
    expect(alert).toHaveTextContent("internal (test)");
    expect(figure("Documents").querySelector(".kpi-v")).toHaveTextContent("128");
    expect(rows()).toHaveLength(6);

    answer = () => json(200, { ...quiet(), documents: { count: 9, size_bytes: 0, without_text: 0 } });
    const retry = within(alert).getByRole("button", { name: "Retry" });
    retry.focus();
    fireEvent.click(retry);
    await pass(0);
    expect(calls).toHaveLength(3);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(figure("Documents").querySelector(".kpi-v")).toHaveTextContent("9");
    expect(screen.getByRole("heading", { name: "Recent activity" })).toHaveFocus();
  });

  it("does not move the focus when a later poll succeeds by itself", async () => {
    let answer = () => json(200, quiet());
    await renderPage(() => answer());
    answer = () => apiError(500, "internal");
    await pass(15_000);
    answer = () => json(200, quiet());
    await pass(60_000);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(document.body).toHaveFocus();
  });

  it("shows only the error before the first answer, also while it is asked again", async () => {
    let answer: () => Response | Promise<Response> = () => apiError(500, "internal");
    const calls = await renderPage(() => answer());
    const expectOnlyError = () => {
      expect(screen.getByRole("alert")).toHaveTextContent("Could not load the dashboard");
      expect(screen.getByRole("alert")).toHaveTextContent("internal (test)");
      expect(screen.queryByText("New CVEs")).toBeNull();
      expect(screen.queryByRole("region", { name: "Recent activity" })).toBeNull();
      expect(screen.queryByText("Loading the dashboard…")).toBeNull();
    };
    expectOnlyError();

    answer = never;
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await pass(0);
    expect(calls).toHaveLength(2);
    expectOnlyError();
  });

  it("loads again, with no error, when the page is opened again after a failed load", async () => {
    await renderPage(() => apiError(500, "internal"));
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load the dashboard");
    cleanup();

    const calls = await renderPage(never);
    expect(calls).toHaveLength(1);
    expect(screen.getByText("Loading the dashboard…")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("still asks while the browser says it is offline, and keeps the figures", async () => {
    let answer: () => Response | Promise<Response> = () => json(200, quiet());
    const calls = await renderPage(() => answer());
    answer = () => Promise.reject(new TypeError("Failed to fetch"));
    await act(async () => {
      window.dispatchEvent(new Event("offline"));
      await vi.advanceTimersByTimeAsync(0);
    });
    await pass(15_000);
    expect(calls).toHaveLength(2);
    expect(screen.getByRole("alert")).toHaveTextContent("The server could not be reached");
    expect(figure("Documents").querySelector(".kpi-v")).toHaveTextContent("128");
  });

  it("gives up on a fetch with no answer after 10 seconds", async () => {
    await renderPage(
      (_url, init) =>
        new Promise((_resolve, reject) => {
          init.signal?.addEventListener("abort", () => reject(init.signal?.reason));
        }),
    );
    await pass(9_000);
    expect(screen.getByText("Loading the dashboard…")).toBeInTheDocument();
    await pass(1_000);
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load the dashboard");
  });
});

describe("the pace", () => {
  it("is 5 seconds while a run is open and 15 once none is", async () => {
    let data = design();
    const calls = await renderPage(() => json(200, data));
    await pass(4_000);
    expect(calls).toHaveLength(1);
    data = quiet();
    await pass(1_000);
    expect(calls).toHaveLength(2);
    await pass(14_000);
    expect(calls).toHaveLength(2);
    await pass(1_000);
    expect(calls).toHaveLength(3);
  });

  it("is 60 seconds after a failed fetch, even with an open run", async () => {
    let answer = () => json(200, design());
    const calls = await renderPage(() => answer());
    answer = () => apiError(500, "internal");
    await pass(5_000);
    expect(calls).toHaveLength(2);
    await pass(59_000);
    expect(calls).toHaveLength(2);
    answer = () => json(200, design());
    await pass(1_000);
    expect(calls).toHaveLength(3);
    await pass(5_000);
    expect(calls).toHaveLength(4);
  });

  it("stops after a 4xx, also when the tab is shown again", async () => {
    const calls = await renderPage(() => apiError(403, "forbidden"));
    await pass(300_000);
    await setVisible(false);
    await setVisible(true);
    await pass(300_000);
    expect(calls).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await pass(0);
    expect(calls).toHaveLength(2);
  });

  it("stops while the tab is hidden, and fetches at once when it is shown", async () => {
    const calls = await show(design());
    await setVisible(false);
    await pass(120_000);
    expect(calls).toHaveLength(1);
    await setVisible(true);
    expect(calls).toHaveLength(2);
  });

  it("sends nothing from a page opened in a hidden tab until it is shown", async () => {
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    const calls = await show(design());
    await pass(120_000);
    expect(calls).toHaveLength(0);
    expect(screen.getByText("Loading the dashboard…")).toBeInTheDocument();

    await setVisible(true);
    await pass(0);
    expect(calls).toHaveLength(1);
    expect(figure("Documents")).toBeInTheDocument();
  });
});
