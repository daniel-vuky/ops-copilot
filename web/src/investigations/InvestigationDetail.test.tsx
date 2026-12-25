import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider, useParams, useSearchParams } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  DeliveryChannel,
  InvestigationDetailResponse,
  InvestigationRunDetail,
  InvestigationRunState,
  InvestigationRunSummary,
} from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { routes } from "../app/router";
import { UserProvider } from "../auth/UserContext";
import { apiError, json, mockFetch, mockPageFetch, never, testMe, type FetchCall } from "../test/fetch";
import { pollMs } from "./api";
import { readFilter, readRun } from "./format";
import { InvestigationDetail } from "./InvestigationDetail";

/** runSummary builds a run of the history: run 2, reported, from the alert. */
function runSummary(over: Partial<InvestigationRunSummary> = {}): InvestigationRunSummary {
  return {
    number: 2,
    origin: "alert",
    requested_by: null,
    state: "reported",
    end_reason: null,
    stopped_by: null,
    stop_requested_at: null,
    created_at: "2026-11-27T02:31:00Z",
    started_at: "2026-11-27T02:31:05Z",
    finished_at: null,
    ...over,
  };
}

/** emailTo is the email delivery to recipient: sent, at 09:36 in display_tz. */
function emailTo(recipient: string, over: Partial<DeliveryChannel> = {}): DeliveryChannel {
  return {
    channel: "email",
    target: "smtp.example.test:587 · ops@example.test",
    recipients: [recipient],
    skipped: [],
    state: "sent",
    attempts: 1,
    at: "2026-11-27T02:36:00Z",
    ...over,
  };
}

/** runDetail is summary with an empty report, delivered on channels. */
function runDetail(
  summary: InvestigationRunSummary,
  channels: DeliveryChannel[] = [],
): InvestigationRunDetail {
  return {
    ...summary,
    spend: { tokens: 0, turns: 0, running_ms: 0 },
    report: { summary: null, finding: null, fix: null, fix_kind: null },
    steps_omitted: 0,
    steps: [],
    delivery: { requested_by: null, requested_at: null, channels },
  };
}

/** Over is what a test changes of a detail answer. */
type Over = Partial<Omit<InvestigationDetailResponse, "investigation">> & {
  investigation?: Partial<InvestigationDetailResponse["investigation"]>;
};

/** detail builds an answer for investigation 42, whose latest run is 2 in state, showing that run. */
function detail(state: InvestigationRunState = "reported", over: Over = {}): InvestigationDetailResponse {
  const { investigation, ...rest } = over;
  const runs = rest.runs ?? [
    runSummary({ state }),
    runSummary({ number: 1, state: "failed", created_at: "2026-11-27T01:05:00Z" }),
  ];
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
      ...investigation,
    },
    runs,
    runs_total: runs.length,
    resend_run: null,
    run: runs.length === 0 ? null : runDetail(runs[0]),
    documents: [],
    ...rest,
  };
}

/** showingRun1 is the answer of ?run=1 while the latest run is in state. */
function showingRun1(state: InvestigationRunState = "reported"): InvestigationDetailResponse {
  const answer = detail(state);
  return { ...answer, run: runDetail(answer.runs[1]) };
}

/** Deferred is a response a test sends when it wants to. */
type Deferred = { promise: Promise<Response>; send: (res: Response) => void };

/** defer builds a response that arrives on send. */
function defer(): Deferred {
  let send: (res: Response) => void = () => {};
  const promise = new Promise<Response>((resolve) => {
    send = resolve;
  });
  return { promise, send };
}

/** gets are the detail requests of investigation 42, in order. */
function gets(calls: FetchCall[]): string[] {
  return calls
    .filter((c) => c.method === "GET" && c.url.startsWith("/api/investigations/42"))
    .map((c) => c.url);
}

/** posts are the POST requests, in order. */
function posts(calls: FetchCall[]): FetchCall[] {
  return calls.filter((c) => c.method === "POST");
}

/** Screen renders the detail as InvestigationsPage does, without the list. */
function Screen() {
  const { investigationId } = useParams();
  const [params] = useSearchParams();
  const id = Number(investigationId);
  return <InvestigationDetail key={id} id={id} run={readRun(params)} filter={readFilter(params)} />;
}

/** renderDetail shows the detail alone at path. */
function renderDetail(path = "/investigations/42") {
  const router = createMemoryRouter(
    [{ path: "/investigations/:investigationId", element: <Screen /> }],
    { initialEntries: [path] },
  );
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

/** title waits for the detail's heading. */
function title(): Promise<HTMLElement> {
  return screen.findByRole("heading", { level: 2, name: /^#42/ });
}

/** action is the shown action button. */
function action(name: "Stop" | "Run again" | "Resend report"): HTMLElement {
  return screen.getByRole("button", { name });
}

/** resend is the Resend report button, or null. */
function resend(): HTMLElement | null {
  return screen.queryByRole("button", { name: "Resend report" });
}

/** history are the links of the run history. */
function history(): HTMLElement[] {
  return within(screen.getByRole("list", { name: "Run history" })).getAllByRole("link");
}

/** delivery is the Report delivery panel, or null. */
function delivery(): HTMLElement | null {
  return screen.queryByRole("region", { name: "Report delivery" });
}

/** live is the text of the polite live region. */
function live(): string | null | undefined {
  return document.querySelector('.sr[aria-live="polite"]')?.textContent;
}

/**
 * dropFocus does what a browser does to a focused button once it is
 * disabled: focus falls back to the body. jsdom leaves it on the button.
 */
function dropFocus() {
  act(() => (document.activeElement as HTMLElement).blur());
  expect(document.body).toHaveFocus();
}

beforeEach(() => {
  queryClient.setQueryData(meQueryKey, testMe);
});

describe("InvestigationDetail header", () => {
  it("shows the fields, with times in display_tz", async () => {
    mockFetch(() =>
      json(
        200,
        detail("reported", {
          investigation: {
            more_alerts: 2,
            incident_ref: "INC-example-7",
            alert_resolved_at: "2026-11-27T03:02:00Z",
          },
        }),
      ),
    );
    renderDetail();

    const h2 = await title();
    expect(h2).toHaveTextContent("#42 · Error rate above 5% on checkout-api");
    const card = screen.getByRole("region", { name: /^#42/ });
    expect(card).toHaveClass("glass", "glass-strong");
    expect(within(card).getByText("High")).toHaveClass("sev", "sev-high");
    expect(within(card).getByText("Reported", { selector: ".pill" })).toHaveClass("p-success");
    expect(within(card).getByText("atlas-storefront").closest(".tag")).not.toBeNull();
    expect(within(card).getByText("cli · claude-test-1")).toHaveClass("tag", "tag-agent");
    expect(card).toHaveTextContent("From New Relic · 27 Nov 2026 09:31 · 2 more alerts attached");
    expect(card).toHaveTextContent("INC-example-7");
    expect(card).toHaveTextContent("Alert resolved 27 Nov 2026 10:02");
  });

  it("isolates the title, the project and the incident reference", async () => {
    mockFetch(() => json(200, detail("reported", { investigation: { incident_ref: "INC-example-7" } })));
    renderDetail();

    await title();
    expect(screen.getByText("Error rate above 5% on checkout-api").tagName).toBe("BDI");
    expect(screen.getByText("atlas-storefront").tagName).toBe("BDI");
    expect(screen.getByText("INC-example-7").tagName).toBe("BDI");
    expect(screen.getByText("INC-example-7")).toHaveClass("mono");
  });

  it("leaves out what is not set and names an alert without a title", async () => {
    mockFetch(() =>
      json(200, detail("reported", { investigation: { title: "", source: "azure" } })),
    );
    renderDetail();

    expect(await title()).toHaveTextContent("#42 · Alert from Azure Monitor");
    const card = screen.getByRole("region", { name: /^#42/ });
    expect(card).toHaveTextContent("From Azure Monitor · 27 Nov 2026 09:31");
    expect(card).not.toHaveTextContent("attached");
    expect(card).not.toHaveTextContent("Incident");
    expect(card).not.toHaveTextContent("Alert resolved");
  });

  it.each([
    ["api", "api · claude-test-1"],
    ["off", "Investigator off · claude-test-1"],
  ] as const)("tags the investigator mode %s", async (mode, text) => {
    mockFetch(() => json(200, detail("reported", { investigator: { mode, model: "claude-test-1" } })));
    renderDetail();

    await title();
    expect(screen.getByText(text)).toHaveClass("tag", "tag-agent");
  });
});

describe("InvestigationDetail actions", () => {
  it.each(["queued", "investigating"] as const)("offers Stop while %s", async (state) => {
    mockFetch(() => json(200, detail(state)));
    renderDetail();

    await title();
    expect(action("Stop")).toHaveClass("btn", "btn-sm", "btn-danger");
    expect(screen.queryByRole("button", { name: "Run again" })).toBeNull();
  });

  it.each([
    ["reported", false],
    ["failed", true],
    ["stopped", false],
    ["skipped", false],
  ] as const)("offers Run again when %s (primary: %s)", async (state, primary) => {
    mockFetch(() => json(200, detail(state)));
    renderDetail();

    await title();
    expect(action("Run again")).toHaveClass("btn", "btn-sm");
    expect(action("Run again").classList.contains("btn-primary")).toBe(primary);
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
  });

  it("offers Run again when there is no run", async () => {
    mockFetch(() =>
      json(200, detail("reported", { investigation: { state: null, latest_run: null }, runs: [] })),
    );
    renderDetail();

    await title();
    expect(screen.getByText("No run", { selector: ".pill" })).toBeInTheDocument();
    expect(action("Run again")).not.toHaveClass("btn-primary");
    expect(screen.queryByRole("list", { name: "Run history" })).toBeNull();
  });

  it("Stop stops the latest run, whichever is shown, then focuses Run again", async () => {
    const post = defer();
    let stopped = false;
    const calls = mockFetch((url, init) => {
      if (init.method === "POST") {
        stopped = true;
        return post.promise;
      }
      expect(url).toBe("/api/investigations/42?run=1");
      return json(200, showingRun1(stopped ? "reported" : "investigating"));
    });
    renderDetail("/investigations/42?run=1");
    const user = userEvent.setup();

    await title();
    await user.click(action("Stop"));
    await waitFor(() => expect(action("Stop")).toBeDisabled());
    dropFocus();
    expect(posts(calls)).toHaveLength(1);
    expect(posts(calls)[0].url).toBe("/api/investigations/42/runs/2/stop");
    expect(posts(calls)[0].headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
    expect(gets(calls)).toHaveLength(1);

    post.send(json(202, { run: { id: 7, number: 2, state: "investigating" } }));

    await waitFor(() => expect(action("Run again")).toHaveFocus());
    expect(action("Run again")).toBeEnabled();
    expect(gets(calls)).toHaveLength(2);
  });

  it("a refused Run again shows why, fetches again and focuses Stop", async () => {
    const post = defer();
    let refused = false;
    const calls = mockFetch((_url, init) => {
      if (init.method === "POST") {
        refused = true;
        return post.promise;
      }
      return json(200, detail(refused ? "investigating" : "failed"));
    });
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Run again"));
    await waitFor(() => expect(action("Run again")).toBeDisabled());
    dropFocus();
    post.send(apiError(409, "duplicate"));

    await waitFor(() => expect(action("Stop")).toHaveFocus());
    expect(posts(calls).map((c) => c.url)).toEqual(["/api/investigations/42/runs"]);
    expect(screen.getByRole("alert")).toHaveTextContent("duplicate (test)");
    expect(gets(calls)).toHaveLength(2);
  });

  it("focuses the action even when the refetch fails", async () => {
    let fail = false;
    const post = defer();
    mockFetch((_url, init) => {
      if (init.method === "POST") {
        fail = true;
        return post.promise;
      }
      return fail ? apiError(400, "bad_request") : json(200, detail("reported"));
    });
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Run again"));
    await waitFor(() => expect(action("Run again")).toBeDisabled());
    dropFocus();
    post.send(json(202, { run: { id: 8, number: 3, state: "queued" } }));

    await waitFor(() => expect(action("Run again")).toHaveFocus());
  });

  it("leaves focus on a run link the person moved to before the refetch answered", async () => {
    const refetch = defer();
    let stopped = false;
    const calls = mockFetch((_url, init) => {
      if (init.method === "POST") {
        stopped = true;
        return json(202, { run: { id: 7, number: 2, state: "investigating" } });
      }
      return stopped ? refetch.promise : json(200, detail("investigating"));
    });
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Stop"));
    await waitFor(() => expect(gets(calls)).toHaveLength(2));
    act(() => history()[1].focus());
    refetch.send(json(200, detail("stopped")));

    await waitFor(() => expect(action("Run again")).toBeEnabled());
    // The focus move, if any, comes right after the answer.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(history()[1]).toHaveFocus();
  });

  it("says when a new run was skipped because the queue is full", async () => {
    mockFetch((_url, init) =>
      init.method === "POST"
        ? json(202, { run: { id: 8, number: 3, state: "skipped" } })
        : json(200, detail("reported")),
    );
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Run again"));

    const text = await screen.findByText("The queue is full, so this run was skipped.");
    expect(text.closest('[role="status"]')).not.toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("a refusal stays with its own investigation", async () => {
    const other = detail("reported", { investigation: { id: 43, title: "Slow queries", latest_run: 1 } });
    const list = {
      display_tz: "Asia/Ho_Chi_Minh",
      counts: { all: 2, open: 0, failed: 0 },
      total: 2,
      investigations: [detail().investigation, other.investigation],
    };
    mockPageFetch((url, init) => {
      if (init.method === "POST") {
        return apiError(409, "duplicate");
      }
      if (url === "/api/investigations") {
        return json(200, list);
      }
      return json(200, url === "/api/investigations/43" ? other : detail("reported"));
    });
    const router = createMemoryRouter(routes, { initialEntries: ["/investigations/42"] });
    render(
      <QueryClientProvider client={queryClient}>
        <UserProvider value={{ user: testMe, signOut: async () => {} }}>
          <RouterProvider router={router} />
        </UserProvider>
      </QueryClientProvider>,
    );
    const user = userEvent.setup();

    await title();
    await user.click(action("Run again"));
    expect(await screen.findByRole("alert")).toHaveTextContent("duplicate (test)");

    await user.click(screen.getByRole("link", { name: /Slow queries/ }));
    await screen.findByRole("heading", { level: 2, name: /^#43/ });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(live()).toBe("");
  });
});

describe("InvestigationDetail Resend report", () => {
  it("stands after Run again when the latest run is the one to resend", async () => {
    mockFetch(() => json(200, detail("reported", { resend_run: 2 })));
    renderDetail();

    await title();
    expect(action("Resend report").className).toBe("btn btn-sm");
    expect(action("Run again").nextElementSibling).toBe(resend());
  });

  it("shows for an older run when that is the one to resend", async () => {
    mockFetch(() => json(200, { ...showingRun1("failed"), resend_run: 1 }));
    renderDetail("/investigations/42?run=1");

    await title();
    expect(resend()).toBeInTheDocument();
  });

  it.each([
    ["another run is the one to resend", detail("reported", { resend_run: 1 })],
    ["no run can be resent", detail("reported", { resend_run: null })],
    ["there is no run", detail("reported", { runs: [], resend_run: null })],
    ["the latest run is queued", { ...showingRun1("queued"), resend_run: 1 }],
    ["the latest run is investigating", { ...showingRun1("investigating"), resend_run: 1 }],
  ])("is hidden when %s", async (_name, answer) => {
    mockFetch(() => json(200, answer));
    renderDetail();

    await title();
    expect(resend()).toBeNull();
  });

  it("is hidden while the shown run loads", async () => {
    const answer = defer();
    mockFetch((url) =>
      url.endsWith("?run=1") ? answer.promise : json(200, detail("failed", { resend_run: 1 })),
    );
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(history()[1]);
    await screen.findByText("Loading the run…");
    expect(resend()).toBeNull();

    answer.send(json(200, { ...showingRun1("failed"), resend_run: 1 }));
    await waitFor(() => expect(resend()).toBeInTheDocument());
    expect(history()[1]).toHaveFocus();
  });

  it("goes by the newest answer, not by an older cached one", async () => {
    let resendRun = 1;
    let hold = false;
    mockFetch((url) => {
      if (hold) {
        return never();
      }
      const answer = url.endsWith("?run=1") ? showingRun1() : detail();
      return json(200, { ...answer, resend_run: resendRun });
    });
    renderDetail("/investigations/42?run=1");
    const user = userEvent.setup();

    await title();
    expect(resend()).toBeInTheDocument();
    resendRun = 2;
    await user.click(history()[0]);
    await waitFor(() => expect(resend()).toBeInTheDocument());

    hold = true;
    await user.click(history()[1]);
    expect(delivery()).toBeInTheDocument();
    expect(resend()).toBeNull();
  });

  it("sends the shown run, says so and keeps the focus", async () => {
    const post = defer();
    const calls = mockFetch((_url, init) =>
      init.method === "POST"
        ? post.promise
        : json(200, { ...showingRun1("failed"), resend_run: 1 }),
    );
    renderDetail("/investigations/42?run=1");
    const user = userEvent.setup();

    await title();
    await user.click(action("Resend report"));
    await waitFor(() => expect(action("Resend report")).toBeDisabled());
    expect(action("Run again")).toBeDisabled();
    dropFocus();
    expect(posts(calls).map((c) => c.url)).toEqual(["/api/investigations/42/runs/1/resend"]);
    expect(posts(calls)[0].headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
    expect(screen.queryByText("Report queued for sending.")).toBeNull();

    post.send(json(202, { run: { id: 6, number: 1, state: "failed" } }));

    const text = await screen.findByText("Report queued for sending.");
    expect(text).toHaveAttribute("role", "status");
    await waitFor(() => expect(action("Resend report")).toHaveFocus());
    expect(action("Resend report")).toBeEnabled();
    expect(action("Run again")).toBeEnabled();
    expect(gets(calls)).toHaveLength(2);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("a refusal shows why and fetches again", async () => {
    const calls = mockFetch((_url, init) =>
      init.method === "POST"
        ? apiError(409, "duplicate")
        : json(200, detail("reported", { resend_run: 2 })),
    );
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Resend report"));

    expect(await screen.findByRole("alert")).toHaveTextContent("duplicate (test)");
    expect(screen.queryByText("Report queued for sending.")).toBeNull();
    await waitFor(() => expect(gets(calls)).toHaveLength(2));
    expect(posts(calls)).toHaveLength(1);
  });

  it.each([
    [
      "success",
      () => json(202, { run: { id: 7, number: 2, state: "reported" } }),
      "Report queued for sending.",
    ],
    ["refusal", () => apiError(409, "duplicate"), "duplicate (test)"],
  ])("shows a %s only with the run that was resent", async (_name, answer, text) => {
    mockFetch((url, init) => {
      if (init.method === "POST") {
        return answer();
      }
      const shown = url.endsWith("?run=1") ? showingRun1() : detail();
      return json(200, { ...shown, resend_run: 2 });
    });
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Resend report"));
    expect(await screen.findByText(text)).toBeInTheDocument();

    await user.click(history()[1]);
    expect(history()[1]).toHaveAttribute("aria-current", "true");
    expect(screen.queryByText(text)).toBeNull();

    await user.click(history()[0]);
    expect(screen.getByText(text)).toBeInTheDocument();
  });

  it("keeps a refusal that takes the button away, on the same run", async () => {
    let refused = false;
    mockFetch((_url, init) => {
      if (init.method === "POST") {
        refused = true;
        return apiError(409, "duplicate");
      }
      return json(200, { ...showingRun1(), resend_run: refused ? 2 : 1 });
    });
    renderDetail("/investigations/42?run=1");
    const user = userEvent.setup();

    await title();
    await user.click(action("Resend report"));

    await waitFor(() => expect(resend()).toBeNull());
    expect(screen.getByRole("alert")).toHaveTextContent("duplicate (test)");
  });

  it("focuses the first button when the refetch takes the pressed one away", async () => {
    const post = defer();
    let refused = false;
    mockFetch((_url, init) => {
      if (init.method === "POST") {
        refused = true;
        return post.promise;
      }
      return json(200, detail(refused ? "investigating" : "reported", { resend_run: 2 }));
    });
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Resend report"));
    await waitFor(() => expect(action("Resend report")).toBeDisabled());
    dropFocus();
    post.send(apiError(409, "duplicate"));

    await waitFor(() => expect(action("Stop")).toHaveFocus());
    expect(resend()).toBeNull();
  });

  it("leaves focus on a run link the person moved to before the refetch answered", async () => {
    const refetch = defer();
    let sent = false;
    const calls = mockFetch((_url, init) => {
      if (init.method === "POST") {
        sent = true;
        return json(202, { run: { id: 7, number: 2, state: "reported" } });
      }
      return sent ? refetch.promise : json(200, detail("reported", { resend_run: 2 }));
    });
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Resend report"));
    await waitFor(() => expect(gets(calls)).toHaveLength(2));
    act(() => history()[1].focus());
    refetch.send(json(200, detail("investigating", { resend_run: 2 })));

    await waitFor(() => expect(action("Stop")).toBeEnabled());
    // The focus move, if any, comes right after the answer.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(history()[1]).toHaveFocus();
  });

  it("Run again keeps its own focus and says nothing about a report", async () => {
    const post = defer();
    const calls = mockFetch((_url, init) =>
      init.method === "POST" ? post.promise : json(200, detail("reported", { resend_run: 2 })),
    );
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(action("Run again"));
    await waitFor(() => expect(action("Run again")).toBeDisabled());
    expect(action("Resend report")).toBeDisabled();
    dropFocus();
    post.send(json(202, { run: { id: 8, number: 3, state: "queued" } }));

    await waitFor(() => expect(action("Run again")).toHaveFocus());
    expect(posts(calls).map((c) => c.url)).toEqual(["/api/investigations/42/runs"]);
    expect(screen.queryByText("Report queued for sending.")).toBeNull();
  });
});

describe("InvestigationDetail run history", () => {
  it("names each run, who asked and who stopped it, and marks the shown one", async () => {
    const runs = [
      runSummary({
        state: "failed",
        origin: "rerun",
        requested_by: "mia@example.org",
        stopped_by: "lan@example.org",
      }),
      runSummary({
        number: 1,
        state: "stopped",
        stopped_by: "lan@example.org",
        created_at: "2026-11-27T01:05:00Z",
      }),
    ];
    mockFetch(() => json(200, detail("failed", { runs })));
    renderDetail("/investigations/42?filter=failed");

    await title();
    expect(screen.getByRole("heading", { level: 3, name: "Run history" })).toBeInTheDocument();
    const [second, first, ...rest] = history();
    expect(rest).toEqual([]);
    expect(second).toHaveTextContent(
      "Run 2 · Run again by mia@example.org · 27 Nov 2026 09:31 · Failed · Stop asked by lan@example.org",
    );
    expect(first).toHaveTextContent(
      "Run 1 · From the alert · 27 Nov 2026 08:05 · Stopped · Stopped by lan@example.org",
    );
    expect(second).toHaveAttribute("aria-current", "true");
    expect(second).toHaveClass("li-sel");
    expect(first).not.toHaveAttribute("aria-current");
    expect(first).not.toHaveClass("li-sel");
    expect(second).toHaveAttribute("href", "/investigations/42?filter=failed&run=2");
    expect(first).toHaveAttribute("href", "/investigations/42?filter=failed&run=1");
    expect(screen.queryByText("Showing the 50 newest runs")).toBeNull();
  });

  it("says when older runs are left out", async () => {
    mockFetch(() => json(200, detail("reported", { runs_total: 51 })));
    renderDetail();

    expect(await screen.findByText("Showing the 50 newest runs")).toBeInTheDocument();
  });

  it("says when ?run= names no run, and keeps the rest", async () => {
    mockFetch(() => json(200, detail("reported", { run: null })));
    renderDetail("/investigations/42?run=9");

    expect(await screen.findByText("Run 9 does not exist.")).toBeInTheDocument();
    expect(history().map((a) => a.getAttribute("aria-current"))).toEqual([null, null]);
  });

  it("keeps the header and focus while another run loads", async () => {
    const answer = defer();
    mockFetch((url) =>
      url.endsWith("?run=1") ? answer.promise : json(200, detail("reported")),
    );
    const router = renderDetail("/investigations/42?run=2");
    const user = userEvent.setup();

    await title();
    const link = history()[1];
    await user.click(link);

    expect(router.state.location.search).toBe("?run=1");
    expect(await screen.findByText("Loading the run…")).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: /^#42/ })).toBeInTheDocument();
    expect(action("Run again")).toBeInTheDocument();
    expect(history()[1]).toBe(link);
    expect(link).toHaveFocus();
    expect(link).toHaveAttribute("aria-current", "true");

    answer.send(json(200, showingRun1()));
    await waitFor(() => expect(screen.queryByText("Loading the run…")).toBeNull());
    expect(link).toHaveFocus();
    expect(live()).toBe("");
  });

  it("an older cached answer neither goes back to an old state nor announces it", async () => {
    let state: InvestigationRunState = "investigating";
    let hold = false;
    mockFetch((url) => {
      if (hold) {
        return never();
      }
      return json(200, url.endsWith("?run=1") ? showingRun1(state) : detail(state));
    });
    renderDetail("/investigations/42?run=1");
    const user = userEvent.setup();

    await title();
    expect(action("Stop")).toBeInTheDocument();
    state = "reported";
    await user.click(history()[0]);
    await waitFor(() => expect(live()).toBe("Run 2 is now reported"));

    hold = true;
    await user.click(history()[1]);
    expect(history()[1]).toHaveAttribute("aria-current", "true");
    expect(action("Run again")).toBeInTheDocument();
    expect(live()).toBe("Run 2 is now reported");
  });
});

describe("InvestigationDetail report delivery", () => {
  it("shows the run in the address, below the card, and nothing while it loads", async () => {
    const answer = defer();
    const latest = detail();
    mockFetch((url) =>
      url.endsWith("?run=1")
        ? answer.promise
        : json(200, { ...latest, run: runDetail(latest.runs[0], [emailTo("lan@example.org")]) }),
    );
    renderDetail();
    const user = userEvent.setup();

    await title();
    const card = screen.getByRole("region", { name: /^#42/ });
    expect(card.nextElementSibling).toBe(delivery());
    expect(delivery()).toHaveTextContent("lan@example.org");
    expect(delivery()).toHaveTextContent("27 Nov 2026 09:36");

    await user.click(history()[1]);
    expect(await screen.findByText("Loading the run…")).toBeInTheDocument();
    expect(delivery()).toBeNull();

    answer.send(
      json(200, { ...latest, run: runDetail(latest.runs[1], [emailTo("mia@example.org")]) }),
    );
    await waitFor(() => expect(delivery()).not.toBeNull());
    expect(delivery()).toHaveTextContent("mia@example.org");
    expect(delivery()).not.toHaveTextContent("lan@example.org");
  });

  it("is absent when the investigation has no run", async () => {
    mockFetch(() =>
      json(200, detail("reported", { investigation: { state: null, latest_run: null }, runs: [] })),
    );
    renderDetail();

    await title();
    expect(delivery()).toBeNull();
  });

  it("is absent when ?run= names no run", async () => {
    mockFetch(() => json(200, detail("reported", { run: null })));
    renderDetail("/investigations/42?run=9");

    await screen.findByText("Run 9 does not exist.");
    expect(delivery()).toBeNull();
  });

  it("is absent when the run fails to load", async () => {
    mockFetch((url) =>
      url.endsWith("?run=1") ? apiError(400, "bad_request") : json(200, detail()),
    );
    renderDetail();
    const user = userEvent.setup();

    await title();
    expect(delivery()).not.toBeNull();
    await user.click(history()[1]);
    await screen.findByRole("alert");
    expect(delivery()).toBeNull();
  });
});

describe("InvestigationDetail errors", () => {
  it("a 404 is not found, with a link to the list", async () => {
    mockFetch(() => apiError(404, "not_found"));
    renderDetail();

    expect(await screen.findByText("Investigation not found")).toBeInTheDocument();
    expect(screen.getByRole("link")).toHaveAttribute("href", "/investigations");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("another failure offers Retry, which loads it and focuses its heading", async () => {
    let fail = true;
    mockFetch(() => (fail ? apiError(500, "internal") : json(200, detail())));
    renderDetail();
    const user = userEvent.setup();

    // A 500 is tried once more before it shows.
    const alert = await screen.findByRole("alert", {}, { timeout: 5000 });
    expect(alert).toHaveTextContent("Could not load the investigation");
    expect(alert).toHaveTextContent("internal (test)");

    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(screen.getByRole("heading", { level: 2, name: /^#42/ })).toHaveFocus(),
    );
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("a run that fails to load keeps the header and offers Retry in its place", async () => {
    let fail = true;
    mockFetch((url) => {
      if (!url.endsWith("?run=1")) {
        return json(200, detail());
      }
      return fail ? apiError(400, "bad_request") : json(200, showingRun1());
    });
    renderDetail();
    const user = userEvent.setup();

    await title();
    await user.click(history()[1]);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("bad_request (test)");
    expect(history()).toHaveLength(2);

    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(await title()).toHaveFocus();
  });
});

describe("InvestigationDetail polling", () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("fetches every 5 s while the latest run is open, announces its end and stops", async () => {
    const answers = [detail("investigating"), detail("investigating"), detail("reported")];
    const calls = mockFetch(() => json(200, answers.length > 1 ? answers.shift() : answers[0]));
    renderDetail();

    await title();
    expect(gets(calls)).toHaveLength(1);
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(gets(calls)).toHaveLength(2);
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(gets(calls)).toHaveLength(3);
    await waitFor(() => expect(live()).toBe("Run 2 is now reported"));

    await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
    expect(gets(calls)).toHaveLength(3);
  });

  it("fetches a retrying send every 5 s until it is sent, then stops", async () => {
    const base = detail("reported");
    const answer = (over: Partial<DeliveryChannel>) => ({
      ...base,
      run: runDetail(base.runs[0], [emailTo("lan@example.org", over)]),
    });
    const answers = [
      answer({ state: "retrying", attempts: 1 }),
      answer({ state: "retrying", attempts: 2 }),
      answer({ state: "sent", attempts: 3 }),
    ];
    const calls = mockFetch(() => json(200, answers.length > 1 ? answers.shift() : answers[0]));
    renderDetail();

    await title();
    expect(delivery()).toHaveTextContent("Retrying · 1 failed");
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(gets(calls)).toHaveLength(2);
    await waitFor(() => expect(delivery()).toHaveTextContent("Retrying · 2 failed"));
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(gets(calls)).toHaveLength(3);
    await waitFor(() => expect(delivery()).toHaveTextContent("Sent"));
    expect(delivery()).not.toHaveTextContent("Retrying");

    await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
    expect(gets(calls)).toHaveLength(3);
  });

  describe("when a poll takes Resend report away", () => {
    /**
     * pollsOpenRun answers a run whose email is retrying, then, on the next
     * poll, that a new run is open; post answers a press.
     */
    function pollsOpenRun(post: () => Promise<Response> = never) {
      const base = detail("reported", { resend_run: 2 });
      const retrying = {
        ...base,
        run: runDetail(base.runs[0], [emailTo("lan@example.org", { state: "retrying" })]),
      };
      const answers = [retrying, detail("queued", { resend_run: 2 })];
      mockFetch((_url, init) =>
        init.method === "POST"
          ? post()
          : json(200, answers.length > 1 ? answers.shift() : answers[0]),
      );
    }

    it("moves its focus to the first button", async () => {
      pollsOpenRun();
      renderDetail();

      await title();
      act(() => action("Resend report").focus());
      await act(() => vi.advanceTimersByTimeAsync(pollMs));
      await waitFor(() => expect(resend()).toBeNull());
      expect(action("Stop")).toHaveFocus();
    });

    it("moves its focus to the first button once the press in flight is over", async () => {
      const post = defer();
      pollsOpenRun(() => post.promise);
      renderDetail();

      await title();
      const button = action("Resend report");
      act(() => {
        button.focus();
        button.click();
      });
      await waitFor(() => expect(button).toBeDisabled());
      // The disabled button loses the focus by itself, as in a browser.
      await waitFor(() => expect(document.body).toHaveFocus());
      await act(() => vi.advanceTimersByTimeAsync(pollMs));
      await waitFor(() => expect(resend()).toBeNull());
      expect(action("Stop")).toBeDisabled();
      expect(document.body).toHaveFocus();

      post.send(apiError(409, "duplicate"));

      await waitFor(() => expect(action("Stop")).toHaveFocus());
    });

    it("leaves focus that was elsewhere", async () => {
      pollsOpenRun();
      renderDetail();

      await title();
      act(() => action("Resend report").focus());
      dropFocus();
      await act(() => vi.advanceTimersByTimeAsync(pollMs));
      await waitFor(() => expect(resend()).toBeNull());
      expect(document.body).toHaveFocus();
    });
  });

  it("does not poll after a 404", async () => {
    const calls = mockFetch(() => apiError(404, "not_found"));
    renderDetail();

    await screen.findByText("Investigation not found");
    await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
    expect(gets(calls)).toHaveLength(1);
  });

  it("stops polling when the investigation is gone", async () => {
    let gone = false;
    const calls = mockFetch(() =>
      gone ? apiError(404, "not_found") : json(200, detail("investigating")),
    );
    renderDetail();

    await title();
    gone = true;
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(await screen.findByText("Investigation not found")).toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
    expect(gets(calls)).toHaveLength(2);
  });

  it("a failed refetch keeps the data and says so until one succeeds", async () => {
    let fail = false;
    mockFetch(() => (fail ? apiError(500, "internal") : json(200, detail("investigating"))));
    renderDetail();

    await title();
    fail = true;
    // The poll, then its one retry.
    await act(() => vi.advanceTimersByTimeAsync(pollMs + 1500));
    expect(await screen.findByText("Could not refresh; retrying.")).toHaveClass("small");
    expect(screen.getByRole("heading", { level: 2, name: /^#42/ })).toBeInTheDocument();
    expect(history()).toHaveLength(2);
    expect(screen.queryByRole("alert")).toBeNull();

    fail = false;
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    await waitFor(() => expect(screen.queryByText("Could not refresh; retrying.")).toBeNull());
  });

  it("does not say it retries after a refused refetch, which ends the polling", async () => {
    let refuse = false;
    const calls = mockFetch(() =>
      refuse ? apiError(400, "bad_request") : json(200, detail("investigating")),
    );
    renderDetail();

    await title();
    refuse = true;
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(await screen.findByText("Could not refresh.")).toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
    expect(gets(calls)).toHaveLength(2);
  });
});
