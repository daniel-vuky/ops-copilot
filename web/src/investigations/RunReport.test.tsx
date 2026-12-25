import { QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  InvestigationDetailResponse,
  InvestigationRunDetail,
  InvestigationRunState,
  InvestigationStep,
  InvestigationStepPreview,
} from "../api/types";
import { queryClient } from "../app/queryClient";
import { apiError, json, mockFetch, type FetchCall } from "../test/fetch";
import { pollMs } from "./api";
import { InvestigationDetail } from "./InvestigationDetail";
import { RunReport } from "./RunReport";

const stepURL = "/api/investigations/42/runs/2/steps/1";
const detailURL = "/api/investigations/42";

/** preview builds step 1, a search_docs call that went well and is shown whole. */
function preview(over: Partial<InvestigationStepPreview> = {}): InvestigationStepPreview {
  return {
    id: 501,
    seq: 1,
    tool: "search_docs",
    source: "docs",
    arguments: '{"query":"payment gateway timeout"}',
    arguments_more: false,
    outcome: "ok",
    answer: "4 hits",
    answer_more: false,
    duration_ms: 320,
    called_at: "2026-11-27T02:31:40Z",
    ...over,
  };
}

/** cut is step 1 with more text than its preview holds. */
const cut = preview({ answer: "The start of the answer", answer_more: true });

/** whole is what the step route answers for cut. */
function whole(over: Partial<InvestigationStep> = {}): InvestigationStep {
  return {
    id: 501,
    seq: 1,
    tool: "search_docs",
    source: "docs",
    arguments: '{"query":"payment gateway timeout"}',
    outcome: "ok",
    answer: "The start of the answer and its end",
    duration_ms: 320,
    called_at: "2026-11-27T02:31:40Z",
    ...over,
  };
}

/** stepAnswer is the step route's answer holding step. */
function stepAnswer(step: InvestigationStep): Response {
  return json(200, { display_tz: "Asia/Ho_Chi_Minh", step });
}

/** detail builds an answer for investigation 42 showing its latest run, 2, changed by run. */
function detail(
  run: Partial<InvestigationRunDetail> = {},
  over: Partial<InvestigationDetailResponse> = {},
): InvestigationDetailResponse {
  const state: InvestigationRunState = run.state ?? "reported";
  const summary = {
    number: 2,
    origin: "alert",
    requested_by: null,
    state,
    end_reason: null,
    stopped_by: null,
    stop_requested_at: null,
    created_at: "2026-11-27T02:31:00Z",
    started_at: "2026-11-27T02:31:05Z",
    finished_at: null,
  } as const;
  return {
    display_tz: "Asia/Ho_Chi_Minh",
    investigator: { mode: "cli", model: "claude-test-1" },
    budget: { tokens: 200000, turns: 30, minutes: 10 },
    investigation: {
      id: 42,
      severity: "high",
      title: "Error rate above 5% on checkout-api",
      source: "newrelic",
      project_id: 2,
      project: "atlas-storefront",
      opened_at: "2026-11-27T02:31:00Z",
      state,
      latest_run: 2,
      incident_ref: "",
      last_event_at: "2026-11-27T02:31:00Z",
      alert_resolved_at: null,
      more_alerts: 0,
    },
    runs: [summary],
    runs_total: 1,
    resend_run: null,
    run: {
      ...summary,
      spend: { tokens: 41250, turns: 7, running_ms: 192000 },
      report: { summary: null, finding: null, fix: null, fix_kind: null },
      steps_omitted: 0,
      steps: [],
      delivery: { requested_by: null, requested_at: null, channels: [] },
      ...run,
    },
    documents: [],
    ...over,
  };
}

/** report builds the parts of a report; those not given are null. */
function report(
  over: Partial<InvestigationRunDetail["report"]>,
): Pick<InvestigationRunDetail, "report"> {
  return { report: { summary: null, finding: null, fix: null, fix_kind: null, ...over } };
}

/** show renders element in a router with the app's query client. */
function show(element: React.ReactElement) {
  const router = createMemoryRouter([{ path: "/", element }]);
  return render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

/** showReport renders the report of answer alone. */
function showReport(answer: InvestigationDetailResponse) {
  return show(<RunReport detail={answer} id={42} />);
}

/** showDetail renders the whole detail, which fetches its answers. */
function showDetail() {
  return show(<InvestigationDetail id={42} run={null} filter="all" />);
}

/** part is the heading of a report part. */
function part(name: string | RegExp): HTMLElement {
  return screen.getByRole("heading", { level: 3, name });
}

/** steps are the listed tool calls. */
function steps(): HTMLElement[] {
  return within(screen.getByRole("list", { name: /^Tool calls/ })).getAllByRole("listitem");
}

/** more is the control that shows a step's whole texts. */
function more(): HTMLElement {
  return screen.getByRole("button", { name: "Show full result" });
}

/** count is how many requests went to url. */
function count(calls: FetchCall[], url: string): number {
  return calls.filter((c) => c.url === url).length;
}

describe("RunReport", () => {
  it("shows why a run failed before its partial finding", () => {
    const { container } = showReport(
      detail({
        state: "failed",
        end_reason: "budget_time",
        spend: { tokens: 133000, turns: 24, running_ms: 600000 },
        ...report({ finding: "Errors started after a deploy." }),
      }),
    );

    const banner = screen.getByRole("status");
    expect(banner).toHaveClass("banner");
    expect(banner.querySelector("strong")).toHaveTextContent(
      "Failed: time budget reached after 10m 00s.",
    );
    expect(banner).toHaveTextContent("The partial finding below is kept.");
    const finding = part("Partial finding");
    expect(
      banner.compareDocumentPosition(finding) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(container.querySelector(".oc-text")).toHaveTextContent("Errors started after a deploy.");
  });

  it("shows no banner for a reported run", () => {
    showReport(detail(report({ finding: "All clear." })));

    expect(part("Finding")).toBeInTheDocument();
    expect(screen.queryByRole("status")).toBeNull();
  });

  it.each([
    ["queued", "Finding so far"],
    ["investigating", "Finding so far"],
    ["reported", "Finding"],
    ["failed", "Partial finding"],
    ["stopped", "Partial finding"],
  ] as const)("labels the finding of a run that is %s", (state, label) => {
    showReport(detail({ state, ...report({ summary: "In short.", finding: "At length." }) }));

    expect(part("Summary")).toBeInTheDocument();
    expect(part(label)).toBeInTheDocument();
  });

  it("shows no heading for a part that is missing", () => {
    showReport(detail({ state: "failed", end_reason: "investigator_off" }));

    const banner = screen.getByRole("status");
    expect(banner).toHaveTextContent("Failed: the investigator is off or disabled on this server.");
    expect(banner).not.toHaveTextContent("The partial finding below is kept.");
    expect(screen.getAllByRole("heading").map((h) => h.textContent)).toEqual(["Tool calls · 0"]);
  });

  it("says that a skipped run was not investigated", () => {
    showReport(detail({ state: "skipped", end_reason: "queue_full" }));

    expect(screen.getByRole("status")).toHaveTextContent("Not investigated: the queue was full.");
  });

  // The hostile report of ADR 0003 §6.
  it("shows markup in a finding as text", () => {
    const text = [
      "[click](https://evil.example/x)",
      "![x](https://evil.example/p.png)",
      "<img src=x onerror=alert(1)>",
      '<a href="https://evil.example">y</a>',
      "<script>alert(1)</script>",
      "&lt;b&gt;",
      "https://evil.example/path",
      "evil.example/path",
    ].join("\n");
    const { container } = showReport(detail(report({ finding: text })));

    expect(container.querySelector(".oc-text")?.textContent).toBe(text);
    expect(container.querySelector("a, img, script, b")).toBeNull();
  });

  it("links the documents that the answer names", () => {
    showReport(
      detail(report({ summary: "See doc 14.", finding: "Not doc 15, nor doc 16." }), {
        documents: [
          { id: 14, name: "Runbook.md", deleted: false },
          { id: 15, name: "Old runbook.md", deleted: true },
        ],
      }),
    );

    expect(screen.getByRole("link", { name: "doc 14" })).toHaveAttribute(
      "href",
      "/knowledge/documents/14",
    );
    expect(screen.getByRole("link", { name: "doc 15 deleted" })).toHaveClass("cite-deleted");
    expect(screen.getAllByRole("link")).toHaveLength(2);
  });

  it("shows a diff fix line by line", () => {
    showReport(detail(report({ fix: "@@ a @@\n-old doc 14\n+new", fix_kind: "diff" })));

    expect(part("Suggested fix")).toBeInTheDocument();
    expect(screen.getByText("A suggestion only. Nothing has been changed.")).toBeInTheDocument();
    const diff = screen.getByRole("group", { name: "Suggested change" });
    expect(diff.querySelector(".d-add")).toHaveTextContent("+new");
  });

  it("shows a text fix as report text", () => {
    const { container } = showReport(
      detail(report({ fix: "Raise the `timeout`.", fix_kind: "text" })),
    );

    expect(part("Suggested fix")).toBeInTheDocument();
    expect(screen.getByText("A suggestion only. Nothing has been changed.")).toBeInTheDocument();
    expect(container.querySelector(".oc-text")).toHaveTextContent("Raise the timeout.");
    expect(screen.queryByRole("group", { name: "Suggested change" })).toBeNull();
  });

  it("shows the spend against the budget", () => {
    const { container } = showReport(detail());

    const row = container.querySelector(".card-f");
    expect(row).toHaveTextContent("Budget used");
    expect(row).toHaveTextContent("Tokens 41k / 200k");
    expect(row).toHaveTextContent("Turns 7 / 30");
    expect(row).toHaveTextContent("Time 3m 12s / 10m");
    expect(screen.getByTitle("41250")).toHaveTextContent("41k / 200k");
  });
});

describe("RunReport tool calls", () => {
  it("lists each call with its finish time, source, tool, arguments and answer", () => {
    showReport(detail({ steps: [preview()] }));

    expect(part("Tool calls · 1")).toBeInTheDocument();
    const [step, ...rest] = steps();
    expect(rest).toEqual([]);
    expect(step).toHaveClass("tool");
    expect(step).not.toHaveClass("tool-bad");
    expect(step).toHaveTextContent("Finished at 09:31:40");
    expect(within(step).getByText("Finished at")).toHaveClass("sr");
    expect(within(step).getByTitle("Finished at")).toHaveTextContent("09:31:40");
    expect(within(step).getByText("Docs")).toHaveClass("tag");
    expect(step.querySelector(".mono.grow")).toHaveTextContent(
      'search_docs {"query":"payment gateway timeout"}',
    );
    expect(within(step).getByText("4 hits")).toHaveClass("oc-pre", "mono");
    expect(within(step).queryByText("ok")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("marks a call that did not go well and writes its outcome out", () => {
    showReport(detail({ steps: [preview({ outcome: "refused", answer: "not allowed" })] }));

    const [step] = steps();
    expect(step).toHaveClass("tool", "tool-bad");
    expect(within(step).getByText("refused")).toBeInTheDocument();
  });

  it("shows markup, backticks and citations of a call as they are", () => {
    const text = "<img src=x onerror=alert(1)> `code` doc 14";
    const { container } = showReport(
      detail(
        { steps: [preview({ arguments: text, answer: text })] },
        { documents: [{ id: 14, name: "Runbook.md", deleted: false }] },
      ),
    );

    expect(container.querySelector(".oc-pre")?.textContent).toBe(text);
    expect(steps()[0].querySelector(".mono.grow")?.textContent).toBe(`search_docs ${text}`);
    expect(container.querySelector("a, img, code")).toBeNull();
  });

  it("says how many later calls were not kept", () => {
    showReport(detail({ steps: [preview()], steps_omitted: 5 }));

    expect(screen.getByText("5 later calls were not kept")).toBeInTheDocument();
  });

  it("offers the full result when only the arguments are cut", async () => {
    mockFetch(() => stepAnswer(whole({ arguments: "the whole arguments", answer: "4 hits" })));
    showReport(detail({ steps: [preview({ arguments: "the whole", arguments_more: true })] }));

    await userEvent.setup().click(more());
    expect(await screen.findByText(/the whole arguments/)).toBeInTheDocument();
  });

  it("loads the full result once, however often it is opened", async () => {
    const calls = mockFetch(() => stepAnswer(whole()));
    showReport(detail({ steps: [cut] }));
    const user = userEvent.setup();

    expect(more()).toHaveAttribute("aria-expanded", "false");
    expect(calls).toHaveLength(0);
    await user.click(more());
    expect(await screen.findByText("The start of the answer and its end")).toHaveClass("oc-pre");
    expect(more()).toHaveAttribute("aria-expanded", "true");

    await user.click(more());
    expect(screen.getByText("The start of the answer")).toBeInTheDocument();
    expect(more()).toHaveAttribute("aria-expanded", "false");

    await user.click(more());
    expect(screen.getByText("The start of the answer and its end")).toBeInTheDocument();
    expect(calls.map((c) => c.url)).toEqual([stepURL]);
  });

  it.each([
    ["the step's id differs", () => stepAnswer(whole({ id: 777, answer: "Another call's answer" }))],
    ["the step is gone", () => apiError(404, "not_found")],
  ])("drops the full result and loads the detail again when %s", async (_name, answer) => {
    const calls = mockFetch((url) => (url === stepURL ? answer() : json(200, detail({ steps: [cut] }))));
    showDetail();
    const user = userEvent.setup();

    await user.click(await screen.findByRole("button", { name: "Show full result" }));
    await waitFor(() => expect(count(calls, detailURL)).toBe(2));
    await waitFor(() => expect(more()).toHaveAttribute("aria-expanded", "false"));
    expect(screen.getByText("The start of the answer")).toBeInTheDocument();
    expect(screen.queryByText("Another call's answer")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(count(calls, stepURL)).toBe(1);
  });

  it("keeps the preview when the full result fails to load", async () => {
    const calls = mockFetch(() => apiError(500, "internal"));
    showReport(detail({ steps: [cut] }));

    await userEvent.setup().click(more());
    // A 500 is tried once more before it shows.
    const alert = await screen.findByRole("alert", {}, { timeout: 5000 });
    expect(alert).toHaveTextContent("internal (test)");
    expect(screen.getByText("The start of the answer")).toBeInTheDocument();
    expect(calls.map((c) => c.url)).toEqual([stepURL, stepURL]);
  });
});

describe("RunReport while the run goes on", () => {
  /** next is step 2, which a poll adds. */
  const next = preview({ id: 502, seq: 2, tool: "get_doc", answer: "section 2" });

  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("shows what a poll brings", async () => {
    const first = detail({
      state: "investigating",
      ...report({ finding: "Looking at errors." }),
      steps: [preview()],
    });
    const second = detail({
      state: "investigating",
      spend: { tokens: 58100, turns: 11, running_ms: 280000 },
      ...report({ finding: "A deploy lowered the timeout." }),
      steps: [preview(), next],
    });
    let answer = first;
    mockFetch(() => json(200, answer));
    showDetail();

    expect(await screen.findByText("Looking at errors.")).toBeInTheDocument();
    expect(steps()).toHaveLength(1);
    answer = second;
    await act(() => vi.advanceTimersByTimeAsync(pollMs));

    expect(await screen.findByText("A deploy lowered the timeout.")).toBeInTheDocument();
    expect(screen.queryByText("Looking at errors.")).toBeNull();
    expect(part("Tool calls · 2")).toBeInTheDocument();
    expect(steps()).toHaveLength(2);
    expect(screen.getByTitle("58100")).toHaveTextContent("58k / 200k");
  });

  it("keeps a full result open across polls until a new attempt replaces its step", async () => {
    let answer = detail({ state: "investigating", steps: [cut] });
    const calls = mockFetch((url) => (url === stepURL ? stepAnswer(whole()) : json(200, answer)));
    showDetail();

    fireEvent.click(await screen.findByRole("button", { name: "Show full result" }));
    expect(await screen.findByText("The start of the answer and its end")).toBeInTheDocument();

    answer = detail({ state: "investigating", steps: [cut, next] });
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    await waitFor(() => expect(steps()).toHaveLength(2));
    expect(more()).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText("The start of the answer and its end")).toBeInTheDocument();

    // A new attempt numbers its steps from 1 again.
    const again = preview({ id: 601, answer: "Another start", answer_more: true });
    answer = detail({ state: "investigating", steps: [again] });
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(await screen.findByText("Another start")).toBeInTheDocument();
    expect(more()).toHaveAttribute("aria-expanded", "false");
    expect(count(calls, stepURL)).toBe(1);
  });
});
