import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { InvestigationsResponse, InvestigationSummary, Me } from "../api/types";
import { queryClient } from "../app/queryClient";
import { routes } from "../app/router";
import { UserProvider } from "../auth/UserContext";
import { apiError, json, mockPageFetch, never, testMe, type FetchCall } from "../test/fetch";
import { pollMs } from "./api";

/** summary builds a list row with sensible defaults. */
function summary(over: Partial<InvestigationSummary> = {}): InvestigationSummary {
  return {
    id: 42,
    severity: "high",
    title: "Error rate above 5% on checkout-api",
    source: "newrelic",
    project_id: 2,
    project: "atlas-storefront",
    opened_at: "2026-11-27T02:31:00Z",
    state: "reported",
    latest_run: 1,
    ...over,
  };
}

/** list builds a list answer with sensible defaults: nothing open, so nothing polls. */
function list(over: Partial<InvestigationsResponse> = {}): InvestigationsResponse {
  const investigations = over.investigations ?? [
    summary(),
    summary({
      id: 38,
      severity: "medium",
      title: "",
      source: "azure",
      project: "nova-payments",
      state: "failed",
    }),
  ];
  return {
    display_tz: "Asia/Ho_Chi_Minh",
    counts: { all: 7, open: 0, failed: 1 },
    total: investigations.length,
    investigations,
    ...over,
  };
}

/** serve answers the list with answer; a detail stays loading. */
function serve(answer: (url: string) => Response | Promise<Response> = () => json(200, list())) {
  return mockPageFetch((url) => (/^\/api\/investigations(\?|$)/.test(url) ? answer(url) : never()));
}

/** urls are the requested URLs, in order. */
function urls(calls: FetchCall[]): string[] {
  return calls.map((c) => c.url);
}

/** renderAt renders the app's routes at path for user, as the gate does. */
function renderAt(path: string, user: Me = testMe) {
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  render(
    <QueryClientProvider client={queryClient}>
      <UserProvider value={{ user, signOut: async () => {} }}>
        <RouterProvider router={router} />
      </UserProvider>
    </QueryClientProvider>,
  );
  return router;
}

/** address is the path and query the router shows. */
function address(router: ReturnType<typeof renderAt>): string {
  return router.state.location.pathname + router.state.location.search;
}

/** section is the list's section. */
function section(): HTMLElement {
  return screen.getByRole("region", { name: "Queue and history" });
}

/** tab is the filter tab named name. */
function tab(name: string | RegExp): HTMLElement {
  const nav = screen.getByRole("navigation", { name: "Filter investigations" });
  return within(nav).getByRole("link", { name });
}

/** rows are the rows' links, once the list has arrived. */
async function rows(): Promise<HTMLElement[]> {
  const ul = await within(section()).findByRole("list");
  return within(ul).getAllByRole("link");
}

describe("InvestigationsPage address", () => {
  it("a deep link requests the list and the investigation", async () => {
    const calls = serve();
    renderAt("/investigations/42");

    await rows();
    expect(urls(calls).sort()).toEqual(["/api/investigations", "/api/investigations/42"]);
  });

  it("sends a valid filter and run", async () => {
    const calls = serve();
    renderAt("/investigations/42?filter=failed&run=3");

    await rows();
    expect(urls(calls).sort()).toEqual([
      "/api/investigations/42?run=3",
      "/api/investigations?filter=failed",
    ]);
  });

  it("never sends an invalid filter or run", async () => {
    const calls = serve();
    renderAt("/investigations/42?filter=bogus&run=abc");

    await rows();
    expect(urls(calls).sort()).toEqual(["/api/investigations", "/api/investigations/42"]);
    expect(tab("All")).toHaveAttribute("aria-current", "page");
  });

  it("an id that is not canonical is not found and only the list is requested", async () => {
    const calls = serve();
    renderAt("/investigations/042");

    await rows();
    expect(screen.getByText("Investigation not found")).toBeInTheDocument();
    expect(urls(calls)).toEqual(["/api/investigations"]);
  });

  it("without an id prompts to pick one and requests only the list", async () => {
    const calls = serve();
    renderAt("/investigations");

    await rows();
    expect(screen.getByText("Pick an investigation from the list.")).toBeInTheDocument();
    expect(urls(calls)).toEqual(["/api/investigations"]);
  });
});

describe("InvestigationsPage list", () => {
  it("shows each row's fields and marks the shown one", async () => {
    serve();
    renderAt("/investigations/42");

    const [shown, other, ...rest] = await rows();
    expect(rest).toEqual([]);

    expect(shown).toHaveTextContent("#42 · Error rate above 5% on checkout-api");
    expect(shown).toHaveTextContent("atlas-storefront · 27 Nov 2026 09:31 · New Relic");
    expect(within(shown).getByText("High")).toHaveClass("sev", "sev-high");
    expect(within(shown).getByText("Reported")).toHaveClass("pill", "p-success");
    expect(shown).toHaveClass("li", "li-sel");
    expect(shown).toHaveAttribute("aria-current", "page");

    expect(other).toHaveTextContent("#38 · Alert from Azure Monitor");
    expect(other).toHaveTextContent("nova-payments · 27 Nov 2026 09:31 · Azure Monitor");
    expect(within(other).getByText("Medium")).toHaveClass("sev", "sev-medium");
    expect(within(other).getByText("Failed")).toHaveClass("pill", "p-danger");
    expect(other).toHaveClass("li");
    expect(other).not.toHaveClass("li-sel");
    expect(other).not.toHaveAttribute("aria-current");
  });

  it("isolates the title and the project name", async () => {
    serve();
    renderAt("/investigations");

    const [row] = await rows();
    expect(within(row).getByText("Error rate above 5% on checkout-api").tagName).toBe("BDI");
    expect(within(row).getByText("atlas-storefront").tagName).toBe("BDI");
  });

  it("a row's link keeps the filter and drops the run", async () => {
    serve();
    renderAt("/investigations/42?filter=failed&run=1");

    const links = await rows();
    expect(links.map((a) => a.getAttribute("href"))).toEqual([
      "/investigations/42?filter=failed",
      "/investigations/38?filter=failed",
    ]);
  });

  it("following a row shows that investigation", async () => {
    const calls = serve();
    const router = renderAt("/investigations/42?run=1");
    const user = userEvent.setup();

    await user.click((await rows())[1]);

    expect(address(router)).toBe("/investigations/38");
    await waitFor(() => expect(urls(calls)).toContain("/api/investigations/38"));
    const [first, second] = await rows();
    expect(first).not.toHaveClass("li-sel");
    expect(second).toHaveClass("li-sel");
  });

  it("the tabs show the counts and mark the active one", async () => {
    serve(() => json(200, list({ counts: { all: 7, open: 0, failed: 1 } })));
    renderAt("/investigations?filter=failed");

    await rows();
    expect(tab("All")).not.toHaveAttribute("aria-current");
    expect(tab("Open 0")).not.toHaveAttribute("aria-current");
    expect(tab("Failed 1")).toHaveAttribute("aria-current", "page");
  });

  it("a tab asks for its filter and keeps the shown investigation", async () => {
    const calls = serve();
    const router = renderAt("/investigations/42");
    const user = userEvent.setup();

    await rows();
    await user.click(tab(/^Open/));

    expect(address(router)).toBe("/investigations/42?filter=open");
    await waitFor(() => expect(urls(calls)).toContain("/api/investigations?filter=open"));
    expect(tab(/^Open/)).toHaveAttribute("aria-current", "page");
  });

  it("a tab keeps the shown run", async () => {
    serve();
    const router = renderAt("/investigations/42?run=1");
    const user = userEvent.setup();

    await rows();
    await user.click(tab(/^Open/));

    expect(address(router)).toBe("/investigations/42?filter=open&run=1");
  });

  it.each(["/investigations?run=3", "/investigations/042?run=3"])(
    "a tab drops the run at %s, which shows no investigation",
    async (path) => {
      serve();
      renderAt(path);

      await rows();
      expect(tab(/^Open/)).toHaveAttribute("href", "/investigations?filter=open");
    },
  );

  it("keeps the rows while another filter loads", async () => {
    serve((url) => (url.includes("filter=open") ? never() : json(200, list())));
    renderAt("/investigations");
    const user = userEvent.setup();

    expect(await rows()).toHaveLength(2);
    await user.click(tab(/^Open/));

    expect(section()).toHaveAttribute("aria-busy", "true");
    expect(await rows()).toHaveLength(2);
  });

  it("an empty previous list does not answer for the filter that loads", async () => {
    serve((url) =>
      url.includes("filter=open") ? json(200, list({ investigations: [] })) : never(),
    );
    renderAt("/investigations?filter=open");
    const user = userEvent.setup();

    expect(await screen.findByText("No investigation matches this filter.")).toBeInTheDocument();
    await user.click(tab(/^Failed/));

    expect(screen.queryByText("No investigation matches this filter.")).toBeNull();
    expect(screen.getByText("Loading the investigations…")).toBeInTheDocument();
  });

  it("says when nothing matches the filter", async () => {
    serve(() => json(200, list({ investigations: [] })));
    renderAt("/investigations?filter=open");

    expect(await screen.findByText("No investigation matches this filter.")).toBeInTheDocument();
    expect(within(section()).queryByRole("list")).toBeNull();
    expect(screen.queryByText("No investigations yet")).toBeNull();
  });

  it("Show more asks for the next page and shows a repeated investigation once", async () => {
    const firstPage = Array.from({ length: 100 }, (_, i) => summary({ id: 200 - i }));
    // 101 moved down between the two reads, so it is on both pages.
    const secondPage = [summary({ id: 101 }), summary({ id: 100 })];
    const calls = serve((url) =>
      json(
        200,
        list({ total: 102, investigations: url.includes("offset=") ? secondPage : firstPage }),
      ),
    );
    renderAt("/investigations");
    const user = userEvent.setup();

    expect(await rows()).toHaveLength(100);
    await user.click(screen.getByRole("button", { name: "Show more" }));

    await waitFor(async () => expect(await rows()).toHaveLength(101));
    expect(urls(calls)).toEqual(["/api/investigations", "/api/investigations?offset=100"]);
    expect(screen.getAllByText("#101")).toHaveLength(1);
    // 101 rows of a total of 102 are shown, but every page has been read.
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
  });

  it("a failed Show more keeps the rows and offers Retry", async () => {
    let fail = true;
    serve((url) => {
      if (!url.includes("offset=")) {
        return json(200, list({ total: 3 }));
      }
      return fail
        ? apiError(400, "bad_request")
        : json(200, list({ total: 3, investigations: [summary({ id: 37 })] }));
    });
    renderAt("/investigations");
    const user = userEvent.setup();

    expect(await rows()).toHaveLength(2);
    await user.click(screen.getByRole("button", { name: "Show more" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("bad_request (test)");
    expect(await rows()).toHaveLength(2);

    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(async () => expect(await rows()).toHaveLength(3));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows its own error with Retry, which fetches again", async () => {
    let fail = true;
    serve(() => (fail ? apiError(500, "internal") : json(200, list())));
    renderAt("/investigations");
    const user = userEvent.setup();

    // A 500 is tried once more before it shows.
    const alert = await screen.findByRole("alert", {}, { timeout: 5000 });
    expect(section()).toContainElement(alert);
    expect(alert).toHaveTextContent("Could not load the investigations");
    expect(alert).toHaveTextContent("internal (test)");

    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await rows()).toHaveLength(2);
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("InvestigationsPage in one column", () => {
  it("hides the list behind a link back to it when an investigation is named", async () => {
    serve();
    renderAt("/investigations/42?filter=failed&run=1");

    await rows();
    expect(section()).toHaveClass("inv-list-narrow");
    const back = screen.getByRole("link", { name: "Back to the list" });
    expect(back).toHaveClass("inv-back");
    expect(back).toHaveAttribute("href", "/investigations?filter=failed");
  });

  it("hides the list for an invalid number too", async () => {
    serve();
    renderAt("/investigations/042?filter=failed");

    await rows();
    expect(section()).toHaveClass("inv-list-narrow");
    expect(screen.getByRole("link", { name: "Back to the list" })).toHaveAttribute(
      "href",
      "/investigations?filter=failed",
    );
  });

  it("shows the list when none is named", async () => {
    serve();
    renderAt("/investigations");

    await rows();
    expect(section()).not.toHaveClass("inv-list-narrow");
    expect(screen.queryByRole("link", { name: "Back to the list" })).toBeNull();
  });
});

describe("InvestigationsPage empty state", () => {
  /** nothing is the answer of a server with no investigation. */
  const nothing = () =>
    json(200, list({ counts: { all: 0, open: 0, failed: 0 }, investigations: [] }));

  /** memberLine is what only a member is told. */
  const memberLine = "An admin adds the webhook URLs in Settings.";

  it("points an admin to the webhook settings", async () => {
    serve(nothing);
    renderAt("/investigations");

    expect(
      await screen.findByRole("heading", { level: 2, name: "No investigations yet" }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "An investigation starts when New Relic or Azure Monitor calls a webhook. Add the webhook URLs from Settings to your alert workflows.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open webhook settings" })).toHaveAttribute(
      "href",
      "/settings",
    );
    expect(screen.queryByText(memberLine)).toBeNull();
  });

  it("tells a member who adds the webhooks", async () => {
    serve(nothing);
    renderAt("/investigations", { ...testMe, role: "member" });

    expect(await screen.findByText(memberLine)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open webhook settings" })).toBeInTheDocument();
  });

  it.each(["/investigations/42", "/investigations/042", "/investigations?filter=open"])(
    "replaces both columns at %s",
    async (path) => {
      serve(nothing);
      renderAt(path);

      expect(await screen.findByText("No investigations yet")).toBeInTheDocument();
      expect(screen.queryByText("Queue and history")).toBeNull();
      expect(screen.queryByText("Investigation not found")).toBeNull();
      expect(screen.queryByText("Loading the investigation…")).toBeNull();
      expect(screen.queryByText("No investigation matches this filter.")).toBeNull();
      expect(screen.queryByRole("link", { name: "Back to the list" })).toBeNull();
    },
  );
});

describe("InvestigationsPage polling", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("fetches the list every 5 s while an investigation is open, then stops", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const open = list({ counts: { all: 7, open: 1, failed: 1 } });
    const answers = [open, open, list()];
    const calls = serve(() => json(200, answers.length > 1 ? answers.shift() : answers[0]));
    renderAt("/investigations");

    await rows();
    expect(calls).toHaveLength(1);
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(calls).toHaveLength(2);
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(calls).toHaveLength(3);

    await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
    expect(calls).toHaveLength(3);
  });

  it("a failed poll keeps the rows", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let fail = false;
    const open = list({ counts: { all: 7, open: 1, failed: 1 } });
    const calls = serve(() => (fail ? apiError(404, "not_found") : json(200, open)));
    renderAt("/investigations");

    await rows();
    fail = true;
    await act(() => vi.advanceTimersByTimeAsync(pollMs));
    expect(calls).toHaveLength(2);

    expect(await rows()).toHaveLength(2);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("does not poll while nothing is open", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const calls = serve();
    renderAt("/investigations");

    await rows();
    await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
    expect(calls).toHaveLength(1);
  });
});
