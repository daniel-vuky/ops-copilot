import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { CveFinding, CveFindingsResponse, CveNotScanned, ProjectSummary } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { json, mockFetch, testMe } from "../test/fetch";
import { scanPollMs } from "./api";
import { CvePage } from "./CvePage";

/** finding builds a finding with sensible defaults. */
function finding(over: Partial<CveFinding> = {}): CveFinding {
  return {
    id: 1,
    project_id: 2,
    project: "atlas-storefront",
    severity: "high",
    advisory_id: "GHSA-4x6r-9c2m-77qp",
    aliases: ["CVE-2026-31842"],
    summary: "Header injection in redirects",
    ecosystem: "npm",
    package: "left-pad",
    installed: "1.3.0",
    guessed: false,
    fixed: "1.3.1",
    source: "package-lock.json",
    first_seen_at: "2026-11-27T02:00:00Z",
    state: "open",
    new: true,
    resolved_at: null,
    ignored: null,
    zero_wire: null,
    ...over,
  };
}

/** list builds a findings answer with sensible defaults. */
function list(over: Partial<CveFindingsResponse> = {}): CveFindingsResponse {
  return {
    display_tz: "Asia/Ho_Chi_Minh",
    scan: {
      last_at: "2026-12-10T23:00:00Z",
      failed_at: null,
      next_at: "2026-12-11T23:00:00Z",
      active: false,
    },
    stack: { projects: 2, packages: 612, not_scanned_total: 0, not_scanned: [] },
    tiles: {
      critical: { open: 0, new: 0, ignored: 0 },
      high: { open: 2, new: 2, ignored: 0 },
      medium: { open: 2, new: 0, ignored: 0 },
      low: { open: 1, new: 0, ignored: 1 },
    },
    counts: { open: 5, new: 2, ignored: 1 },
    zero_wire: { enabled: true, fetched_at: "2026-12-10T23:00:07Z", match_count: 1 },
    findings: [finding()],
    total: 1,
    ...over,
  };
}

/** summary builds a project list row. */
function summary(id: number, name: string, builtin = false): ProjectSummary {
  return {
    id,
    name,
    builtin,
    newrelic_app_count: 0,
    resource_group_count: 0,
    repository_count: 0,
    recipient_count: 0,
    alert_count: 0,
  };
}

/** A recorded request with its parsed body. */
type Sent = { method: string; url: string; body: unknown };

/** Handler answers one request from its parsed body. */
type Handler = (body: unknown) => Response | Promise<Response>;

/**
 * serve stubs fetch: routes keyed "METHOD /path?query" answer; any other GET
 * of the findings list answers list(), GET /api/projects answers Unassigned
 * and two projects, and anything else answers 404.
 */
function serve(routes: Record<string, Handler> = {}) {
  const sent: Sent[] = [];
  mockFetch((url, init) => {
    const method = (init.method ?? "GET").toUpperCase();
    const body = typeof init.body === "string" ? (JSON.parse(init.body) as unknown) : undefined;
    sent.push({ method, url, body });
    const route = routes[`${method} ${url}`];
    if (route) {
      return route(body);
    }
    if (method === "GET" && /^\/api\/cve\/findings(\?|$)/.test(url)) {
      return json(200, list());
    }
    if (method === "GET" && url === "/api/projects") {
      return json(200, {
        projects: [summary(1, "Unassigned", true), summary(2, "atlas-storefront"), summary(3, "nova-payments")],
      });
    }
    return json(404, { error: { code: "not_found", message: "not found" } });
  });
  return sent;
}

/** listGets are the URLs of the findings list requests among sent. */
function listGets(sent: Sent[]): string[] {
  return sent
    .filter((s) => s.method === "GET" && /^\/api\/cve\/findings(\?|$)/.test(s.url))
    .map((s) => s.url);
}

/** writes are the state-changing requests among sent. */
function writes(sent: Sent[]) {
  return sent.filter((s) => s.method !== "GET");
}

/** renderCve renders the CVE page at path in a memory router. */
function renderCve(path = "/cve") {
  queryClient.setQueryData(meQueryKey, testMe);
  const router = createMemoryRouter(
    [
      { path: "/cve", element: <CvePage /> },
      { path: "/cve/projects/:projectId", element: <CvePage /> },
    ],
    { initialEntries: [path] },
  );
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

/** header is the scan card at the top of the page. */
async function header() {
  return screen.findByRole("region", { name: "Scan" });
}

/** table is the findings table. */
async function table() {
  return screen.findByRole("table");
}

/** bodyRows are the rows of the findings table body. */
async function bodyRows() {
  const t = await table();
  return within(t).getAllByRole("row").slice(1);
}

/** tile is the severity tile whose overline is label. */
function tile(label: string): HTMLElement {
  const overline = screen.getByText(label, { selector: ".overline" });
  const el = overline.closest(".kpi");
  if (!(el instanceof HTMLElement)) {
    throw new Error(`no tile ${label}`);
  }
  return el;
}

describe("CvePage header", () => {
  it.each([
    ["Scanning", { active: true, failed_at: "2026-12-10T23:00:00Z", last_at: null }],
    ["Scan failed", { failed_at: "2026-12-10T23:00:00Z", last_at: null }],
    ["Not scanned yet", { last_at: null }],
    ["Scanned", {}],
  ])("shows the %s pill", async (text, over) => {
    serve({
      "GET /api/cve/findings": () =>
        json(200, list({ scan: { ...list().scan, ...over } })),
    });
    renderCve();

    const h = await header();
    expect(within(h).getByText(text)).toHaveClass("pill");
  });

  it("shows the last and next scan times in display_tz, and the stack counts", async () => {
    serve();
    renderCve();

    const h = await header();
    expect(h).toHaveTextContent("Last OSV scan 11 Dec 2026 06:00 · next 12 Dec 2026 06:00");
    expect(h).toHaveTextContent("2 projects · 612 packages");
    expect(within(h).getByRole("link", { name: "Edit stacks" })).toHaveAttribute("href", "/projects");
  });

  it("says when no scan has completed and when the next is unknown", async () => {
    serve({
      "GET /api/cve/findings": () =>
        json(200, list({ scan: { last_at: null, failed_at: null, next_at: null, active: false } })),
    });
    renderCve();

    const h = await header();
    expect(h).toHaveTextContent("No OSV scan yet");
    expect(h).not.toHaveTextContent("next");
  });

  it.each([
    [{ enabled: true, fetched_at: "2026-12-10T23:00:07Z", match_count: 0 }, "Zero Wire 11 Dec 2026 06:00"],
    [{ enabled: true, fetched_at: null, match_count: 0 }, "Zero Wire not fetched yet"],
    [{ enabled: false, fetched_at: null, match_count: 0 }, "Zero Wire off"],
  ])("shows the Zero Wire state %j", async (zw, text) => {
    serve({ "GET /api/cve/findings": () => json(200, list({ zero_wire: zw })) });
    renderCve();

    expect(within(await header()).getByText(text)).toBeInTheDocument();
  });

  it("Scan now posts and the page follows the scan", async () => {
    let active = false;
    const sent = serve({
      "GET /api/cve/findings": () => json(200, list({ scan: { ...list().scan, active } })),
      "POST /api/cve/scan": () => {
        active = true;
        return json(202, {});
      },
    });
    renderCve();
    const user = userEvent.setup();

    const button = within(await header()).getByRole("button", { name: "Scan now" });
    expect(button).toBeEnabled();
    await user.click(button);

    expect(writes(sent).map((s) => `${s.method} ${s.url}`)).toEqual(["POST /api/cve/scan"]);
    expect(await within(await header()).findByText("Scanning")).toHaveClass("pill");
    expect(within(await header()).getByRole("button", { name: "Scan now" })).toBeDisabled();
  });

  it("disables Scan now while a scan is active", async () => {
    serve({
      "GET /api/cve/findings": () => json(200, list({ scan: { ...list().scan, active: true } })),
    });
    renderCve();

    expect(within(await header()).getByRole("button", { name: "Scan now" })).toBeDisabled();
  });

  it("a 409 says a scan is already queued or running, until that scan ends", async () => {
    let active = false;
    serve({
      "GET /api/cve/findings": () => json(200, list({ scan: { ...list().scan, active } })),
      "POST /api/cve/scan": () => {
        active = true;
        return json(409, { error: { code: "duplicate", message: "a scan is active (test)" } });
      },
    });
    renderCve();
    const user = userEvent.setup();

    await user.click(within(await header()).getByRole("button", { name: "Scan now" }));

    expect(await screen.findByText("A scan is already queued or running")).toBeInTheDocument();

    active = false;
    await act(() => queryClient.invalidateQueries({ queryKey: ["cve"] }));
    await waitFor(() => expect(screen.queryByText("A scan is already queued or running")).toBeNull());
    expect(within(await header()).getByText("Scanned")).toHaveClass("pill");
  });

  it("shows the server's message for another refusal", async () => {
    serve({
      "POST /api/cve/scan": () => json(500, { error: { code: "internal", message: "broken (test)" } }),
    });
    renderCve();
    const user = userEvent.setup();

    await user.click(within(await header()).getByRole("button", { name: "Scan now" }));

    expect(await screen.findByText("broken (test)")).toBeInTheDocument();
  });

  describe("while a scan is active", () => {
    afterEach(() => {
      vi.useRealTimers();
    });

    it("refetches every 5 s and stops once it ends", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      const activeList = list({ scan: { ...list().scan, active: true } });
      const answers = [activeList, activeList, list()];
      const sent = serve({
        "GET /api/cve/findings": () => json(200, answers.length > 1 ? answers.shift() : answers[0]),
      });
      renderCve();

      await header();
      expect(listGets(sent)).toHaveLength(1);
      await act(() => vi.advanceTimersByTimeAsync(scanPollMs));
      expect(listGets(sent)).toHaveLength(2);
      await act(() => vi.advanceTimersByTimeAsync(scanPollMs));
      expect(listGets(sent)).toHaveLength(3);

      await act(() => vi.advanceTimersByTimeAsync(scanPollMs * 3));
      expect(listGets(sent)).toHaveLength(3);
    });
  });
});

describe("CvePage not-scanned note", () => {
  /** entry builds a not-scanned entry. */
  function entry(over: Partial<CveNotScanned> = {}): CveNotScanned {
    return { project_id: 2, project: "atlas-storefront", ecosystem: "Other", name: "nginx", reason: "other", ...over };
  }

  it("names the entries and why", async () => {
    serve({
      "GET /api/cve/findings": () =>
        json(
          200,
          list({
            stack: {
              projects: 2,
              packages: 612,
              not_scanned_total: 3,
              not_scanned: [
                entry(),
                entry({ name: "php" }),
                entry({ name: "lodash", ecosystem: "npm", reason: "unknown_version" }),
              ],
            },
          }),
        ),
    });
    renderCve();

    const note = await screen.findByRole("note");
    expect(note).toHaveTextContent("3 entries are not scanned.");
    expect(note).toHaveTextContent(
      "Outside the ecosystems OSV covers (npm, Packagist, Go, PyPI): nginx and php on atlas-storefront.",
    );
    expect(note).toHaveTextContent("No version to check: lodash on atlas-storefront.");
  });

  it("says how many more there are past 50", async () => {
    const entries = Array.from({ length: 50 }, (_, i) => entry({ name: `pkg-${i}` }));
    serve({
      "GET /api/cve/findings": () =>
        json(200, list({ stack: { projects: 2, packages: 612, not_scanned_total: 57, not_scanned: entries } })),
    });
    renderCve();

    const note = await screen.findByRole("note");
    expect(note).toHaveTextContent("57 entries are not scanned.");
    expect(note).toHaveTextContent("And 7 more are not listed here.");
  });

  it("is not shown when every entry is scanned", async () => {
    serve();
    renderCve();

    await header();
    expect(screen.queryByRole("note")).toBeNull();
  });
});

describe("CvePage tiles, tabs and filters", () => {
  it("shows a tile per band and the tab counts", async () => {
    serve();
    renderCve();

    await header();
    expect(tile("Critical")).toHaveTextContent(/^Critical0open$/);
    expect(tile("High")).toHaveTextContent(/^High2open · 2 new$/);
    expect(tile("Medium")).toHaveTextContent(/^Medium2open$/);
    expect(tile("Low")).toHaveTextContent(/^Low1open · 1 ignored$/);
    expect(tile("High")).toHaveClass("glass-tint-red");
    expect(tile("Medium")).toHaveClass("glass-tint-amber");

    const tabs = screen.getByRole("navigation", { name: "Filter by state" });
    expect(within(tabs).getByRole("link", { name: "Open 5" })).toHaveAttribute("aria-current", "page");
    expect(within(tabs).getByRole("link", { name: "New 2" })).not.toHaveAttribute("aria-current");
    expect(within(tabs).getByRole("link", { name: "Ignored 1" })).toBeInTheDocument();
  });

  it("a tab sets ?state= and asks for that state", async () => {
    const sent = serve();
    const router = renderCve("/cve?zero_wire=1");
    const user = userEvent.setup();

    await header();
    await user.click(screen.getByRole("link", { name: "New 2" }));

    expect(router.state.location.pathname).toBe("/cve");
    expect(router.state.location.search).toBe("?state=new&zero_wire=1");
    await waitFor(() =>
      expect(listGets(sent)).toEqual([
        "/api/cve/findings?zero_wire=1",
        "/api/cve/findings?state=new&zero_wire=1",
      ]),
    );
    expect(screen.getByRole("link", { name: "New 2" })).toHaveAttribute("aria-current", "page");

    await user.click(screen.getByRole("link", { name: "Open 5" }));
    expect(router.state.location.search).toBe("?zero_wire=1");
  });

  it("the project select navigates to the project's page and back to all projects", async () => {
    const sent = serve();
    const router = renderCve("/cve?state=new");
    const user = userEvent.setup();

    await header();
    const select = await screen.findByLabelText("Project");
    await waitFor(() =>
      expect(within(select).getAllByRole("option").map((o) => o.textContent)).toEqual([
        "All projects",
        "atlas-storefront",
        "nova-payments",
      ]),
    );

    await user.selectOptions(select, "nova-payments");
    expect(router.state.location.pathname).toBe("/cve/projects/3");
    expect(router.state.location.search).toBe("?state=new");
    await waitFor(() => expect(listGets(sent)).toContain("/api/cve/findings?state=new&project=3"));
    expect(screen.getByLabelText("Project")).toHaveValue("3");

    await user.selectOptions(screen.getByLabelText("Project"), "All projects");
    expect(router.state.location.pathname).toBe("/cve");
    expect(router.state.location.search).toBe("?state=new");
  });

  it("/cve/projects/3 asks for project 3 only", async () => {
    const sent = serve();
    renderCve("/cve/projects/3");

    await header();
    expect(listGets(sent)).toEqual(["/api/cve/findings?project=3"]);
  });

  it.each([["/cve/projects/abc"], ["/cve/projects/03"], ["/cve/projects/0"]])(
    "%s shows the not-found panel and sends nothing",
    async (path) => {
      const sent = serve();
      renderCve(path);

      expect(screen.getByText("Project not found")).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Back to CVE" })).toHaveAttribute("href", "/cve");
      await act(async () => {});
      expect(sent).toEqual([]);
    },
  );

  it("an unknown project shows the not-found panel", async () => {
    serve({
      "GET /api/cve/findings?project=99": () =>
        json(404, { error: { code: "not_found", message: "not found (test)" } }),
    });
    renderCve("/cve/projects/99");

    expect(await screen.findByText("Project not found")).toBeInTheDocument();
  });

  it("the In Zero Wire toggle sets ?zero_wire=1 and shows the match count", async () => {
    const sent = serve();
    const router = renderCve("/cve?state=ignored");
    const user = userEvent.setup();

    await header();
    const toggle = screen.getByRole("button", { name: "In Zero Wire 1" });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    await user.click(toggle);

    expect(router.state.location.search).toBe("?state=ignored&zero_wire=1");
    await waitFor(() => expect(listGets(sent)).toContain("/api/cve/findings?state=ignored&zero_wire=1"));
    expect(await screen.findByRole("button", { name: "In Zero Wire 1", pressed: true })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "In Zero Wire 1" }));
    expect(router.state.location.search).toBe("?state=ignored");
  });

  it("hides the toggle when Zero Wire is off", async () => {
    serve({
      "GET /api/cve/findings": () =>
        json(200, list({ zero_wire: { enabled: false, fetched_at: null, match_count: 0 } })),
    });
    renderCve();

    await header();
    expect(screen.queryByRole("button", { name: /In Zero Wire/ })).toBeNull();
  });
});

describe("CvePage table", () => {
  it("shows the design's cells", async () => {
    serve({
      "GET /api/cve/findings": () =>
        json(
          200,
          list({
            findings: [
              finding(),
              finding({
                id: 2,
                severity: "low",
                advisory_id: "CVE-2026-11290",
                package: "phpseclib/phpseclib",
                ecosystem: "Packagist",
                installed: "3.0.36",
                guessed: true,
                fixed: null,
                source: "by_hand",
                state: "ignored",
                new: false,
                first_seen_at: "2026-10-21T01:00:00Z",
              }),
            ],
            total: 2,
          }),
        ),
    });
    renderCve();

    const [first, second] = await bodyRows();
    const cells1 = within(first).getAllByRole("cell");
    expect(within(cells1[0]).getByText("high")).toHaveClass("sev", "sev-high");
    expect(cells1[1]).toHaveTextContent("GHSA-4x6r-9c2m-77qp");
    expect(cells1[1]).toHaveTextContent("Header injection in redirects");
    expect(cells1[2]).toHaveTextContent("left-padnpm");
    expect(cells1[3]).toHaveTextContent(/^1\.3\.0$/);
    expect(cells1[4]).toHaveTextContent("1.3.1");
    expect(cells1[5]).toHaveTextContent("atlas-storefrontpackage-lock.json");
    expect(cells1[6]).toHaveTextContent("27 Nov 2026");
    expect(within(cells1[7]).getByText("New")).toHaveClass("pill", "p-warning");
    expect(within(cells1[8]).getByRole("button", { name: "Ignore GHSA-4x6r-9c2m-77qp" })).toHaveTextContent(
      "Ignore",
    );
    expect(within(cells1[1]).getByRole("link", { name: "Header injection in redirects" })).toHaveAttribute(
      "href",
      "/cve/findings/1",
    );

    const cells2 = within(second).getAllByRole("cell");
    expect(within(cells2[0]).getByText("low")).toHaveClass("sev", "sev-low");
    expect(cells2[3]).toHaveTextContent("3.0.36From a range");
    expect(cells2[4]).toHaveTextContent(/^—$/);
    expect(cells2[5]).toHaveTextContent("atlas-storefrontentered by hand");
    expect(cells2[6]).toHaveTextContent("21 Oct 2026");
    expect(within(cells2[7]).getByText("Ignored")).toHaveClass("pill", "p-neutral");
    expect(within(cells2[8]).getByRole("button", { name: "Reopen CVE-2026-11290" })).toHaveTextContent("Reopen");
  });

  it("links a valid advisory id to OSV in a new tab, and no other", async () => {
    serve({
      "GET /api/cve/findings": () =>
        json(
          200,
          list({
            findings: [finding(), finding({ id: 2, advisory_id: "javascript:alert(1)" })],
            total: 2,
          }),
        ),
    });
    renderCve();

    const [first, second] = await bodyRows();
    const link = within(first).getByRole("link", { name: "GHSA-4x6r-9c2m-77qp" });
    expect(link).toHaveAttribute("href", "https://osv.dev/vulnerability/GHSA-4x6r-9c2m-77qp");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(within(second).getByText("javascript:alert(1)").closest("a")).toBeNull();
  });

  it("shows the Zero Wire chip with its link and tooltip", async () => {
    serve({
      "GET /api/cve/findings": () =>
        json(
          200,
          list({
            findings: [
              finding({
                zero_wire: { slug: "mesh-router-bypass", title: "Mesh <i>router</i> bypass", reviewed_on: "2026-12-01" },
              }),
              finding({ id: 2, zero_wire: { slug: "../evil", title: "Odd", reviewed_on: "2026-12-02" } }),
            ],
            total: 2,
          }),
        ),
    });
    renderCve();

    const [first, second] = await bodyRows();
    const chip = within(first).getByRole("link", { name: "Cloudflare Zero Wire" });
    expect(chip).toHaveAttribute("href", "https://radar.cloudflare.com/zero-wire/mesh-router-bypass");
    expect(chip).toHaveAttribute("target", "_blank");
    expect(chip).toHaveAttribute("rel", "noopener noreferrer");
    expect(chip).toHaveAttribute(
      "title",
      "Cloudflare Zero Wire briefing: Mesh <i>router</i> bypass · reviewed 01 Dec 2026",
    );
    expect(document.querySelector("i")).toBeNull();

    const plain = within(second).getByText("Cloudflare Zero Wire");
    expect(plain.closest("a")).toBeNull();
    expect(plain).toHaveAttribute("title", "Cloudflare Zero Wire briefing: Odd · reviewed 02 Dec 2026");
  });

  it("renders server text as text", async () => {
    const evil = '<img src=x onerror="alert(1)">';
    serve({
      "GET /api/cve/findings": () =>
        json(200, list({ findings: [finding({ summary: evil, package: evil, project: evil })] })),
    });
    renderCve();

    const [first] = await bodyRows();
    expect(within(first).getAllByText(evil).length).toBeGreaterThanOrEqual(3);
    expect(document.querySelector("img")).toBeNull();
  });

  it("says when no finding matches", async () => {
    serve({ "GET /api/cve/findings?state=new": () => json(200, list({ findings: [], total: 0 })) });
    renderCve("/cve?state=new");

    expect(await screen.findByText("No new findings.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
  });
});

describe("CvePage actions", () => {
  it("Ignore asks for a reason, posts it and refreshes the list", async () => {
    let ignored = false;
    const sent = serve({
      "GET /api/cve/findings": () => json(200, ignored ? list({ findings: [], total: 0 }) : list()),
      "POST /api/cve/findings/1/ignore": () => {
        ignored = true;
        return json(200, { display_tz: "UTC", finding: finding({ state: "ignored" }) });
      },
    });
    renderCve();
    const user = userEvent.setup();

    await user.click(await screen.findByRole("button", { name: "Ignore GHSA-4x6r-9c2m-77qp" }));
    const dialog = screen.getByRole("dialog", { name: "Ignore GHSA-4x6r-9c2m-77qp?" });
    const reason = within(dialog).getByLabelText("Reason");
    expect(reason).toHaveFocus();

    await user.click(within(dialog).getByRole("button", { name: "Ignore finding" }));
    expect(within(dialog).getByText("Give a reason for ignoring this finding.")).toBeInTheDocument();
    expect(writes(sent)).toEqual([]);

    await user.type(reason, "Not reachable from the internet");
    await user.click(within(dialog).getByRole("button", { name: "Ignore finding" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(writes(sent)).toEqual([
      {
        method: "POST",
        url: "/api/cve/findings/1/ignore",
        body: { reason: "Not reachable from the internet" },
      },
    ]);
    expect(await screen.findByText("No open findings.")).toBeInTheDocument();
    expect(listGets(sent)).toEqual(["/api/cve/findings", "/api/cve/findings"]);
  });

  it("says which finding was ignored", async () => {
    serve({
      "POST /api/cve/findings/1/ignore": () =>
        json(200, { display_tz: "UTC", finding: finding({ state: "ignored" }) }),
    });
    renderCve();
    const user = userEvent.setup();

    await user.click(await screen.findByRole("button", { name: "Ignore GHSA-4x6r-9c2m-77qp" }));
    await user.type(screen.getByLabelText("Reason"), "Dev only");
    await user.click(screen.getByRole("button", { name: "Ignore finding" }));

    expect(await screen.findByText("GHSA-4x6r-9c2m-77qp ignored.")).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Findings" })).toHaveFocus();
  });

  it("refuses a reason holding a tab, with no request", async () => {
    const sent = serve();
    renderCve();
    const user = userEvent.setup();

    await user.click(await screen.findByRole("button", { name: "Ignore GHSA-4x6r-9c2m-77qp" }));
    const dialog = screen.getByRole("dialog");
    const reason = within(dialog).getByLabelText("Reason");
    expect(reason.tagName).toBe("INPUT");
    await user.click(reason);
    await user.paste("not\treachable");
    await user.click(within(dialog).getByRole("button", { name: "Ignore finding" }));

    expect(
      within(dialog).getByText("The reason cannot hold line breaks or control characters."),
    ).toBeInTheDocument();
    expect(writes(sent)).toEqual([]);
  });

  it("Enter in the reason submits it", async () => {
    const sent = serve({
      "POST /api/cve/findings/1/ignore": () =>
        json(200, { display_tz: "UTC", finding: finding({ state: "ignored" }) }),
    });
    renderCve();
    const user = userEvent.setup();

    await user.click(await screen.findByRole("button", { name: "Ignore GHSA-4x6r-9c2m-77qp" }));
    await user.type(screen.getByLabelText("Reason"), "Dev only{Enter}");

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(writes(sent)).toEqual([
      { method: "POST", url: "/api/cve/findings/1/ignore", body: { reason: "Dev only" } },
    ]);
  });

  it("Ignore shows a refusal in the dialog and keeps it open", async () => {
    serve({
      "POST /api/cve/findings/1/ignore": () =>
        json(400, { error: { code: "bad_request", message: "the reason is not valid (test)" } }),
    });
    renderCve();
    const user = userEvent.setup();

    await user.click(await screen.findByRole("button", { name: "Ignore GHSA-4x6r-9c2m-77qp" }));
    const dialog = screen.getByRole("dialog");
    await user.type(within(dialog).getByLabelText("Reason"), "x");
    await user.click(within(dialog).getByRole("button", { name: "Ignore finding" }));

    expect(await within(dialog).findByText("the reason is not valid (test)")).toBeInTheDocument();
  });

  it("Cancel closes the dialog without a request", async () => {
    const sent = serve();
    renderCve();
    const user = userEvent.setup();

    const button = await screen.findByRole("button", { name: "Ignore GHSA-4x6r-9c2m-77qp" });
    await user.click(button);
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog")).toBeNull();
    expect(writes(sent)).toEqual([]);
    await waitFor(() => expect(button).toHaveFocus());
  });

  it("Reopen posts at once and refreshes the list", async () => {
    const ignoredFinding = finding({ state: "ignored", new: false });
    const sent = serve({
      "GET /api/cve/findings?state=ignored": () => json(200, list({ findings: [ignoredFinding] })),
      "POST /api/cve/findings/1/reopen": () =>
        json(200, { display_tz: "UTC", finding: finding({ new: false }) }),
    });
    renderCve("/cve?state=ignored");
    const user = userEvent.setup();

    await user.click(await screen.findByRole("button", { name: "Reopen GHSA-4x6r-9c2m-77qp" }));

    expect(screen.queryByRole("dialog")).toBeNull();
    await waitFor(() =>
      expect(writes(sent)).toEqual([{ method: "POST", url: "/api/cve/findings/1/reopen", body: undefined }]),
    );
    await waitFor(() => expect(listGets(sent)).toHaveLength(2));
    expect(await screen.findByText("GHSA-4x6r-9c2m-77qp reopened.")).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Findings" })).toHaveFocus();
  });

  it("a failed Reopen says why", async () => {
    serve({
      "GET /api/cve/findings?state=ignored": () =>
        json(200, list({ findings: [finding({ state: "ignored", new: false })] })),
      "POST /api/cve/findings/1/reopen": () =>
        json(404, { error: { code: "not_found", message: "gone (test)" } }),
    });
    renderCve("/cve?state=ignored");
    const user = userEvent.setup();

    await user.click(await screen.findByRole("button", { name: "Reopen GHSA-4x6r-9c2m-77qp" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not reopen GHSA-4x6r-9c2m-77qp: gone (test)",
    );
  });

  it("Show more asks for offset=200, appends and keeps the header", async () => {
    const firstPage = Array.from({ length: 200 }, (_, i) =>
      finding({ id: i + 1, advisory_id: `GHSA-a-${i + 1}` }),
    );
    const secondPage = Array.from({ length: 50 }, (_, i) =>
      finding({ id: 201 + i, advisory_id: `GHSA-b-${i + 1}` }),
    );
    const sent = serve({
      "GET /api/cve/findings": () => json(200, list({ findings: firstPage, total: 250 })),
      "GET /api/cve/findings?offset=200": () => {
        const rest = list({ findings: secondPage, total: 250 });
        delete rest.stack;
        delete rest.tiles;
        return json(200, rest);
      },
    });
    renderCve();
    const user = userEvent.setup();

    expect(await bodyRows()).toHaveLength(200);
    await user.click(screen.getByRole("button", { name: "Show more" }));

    await waitFor(async () => expect(await bodyRows()).toHaveLength(250));
    expect(listGets(sent)).toEqual(["/api/cve/findings", "/api/cve/findings?offset=200"]);
    expect(screen.getByText("GHSA-b-50")).toBeInTheDocument();
    expect(await header()).toHaveTextContent("2 projects · 612 packages");
    expect(tile("High")).toHaveTextContent(/^High2open · 2 new$/);
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
  });

  it("a failed Show more offers Retry and keeps the rows", async () => {
    const firstPage = Array.from({ length: 200 }, (_, i) =>
      finding({ id: i + 1, advisory_id: `GHSA-a-${i + 1}` }),
    );
    let fail = true;
    serve({
      "GET /api/cve/findings": () => json(200, list({ findings: firstPage, total: 201 })),
      "GET /api/cve/findings?offset=200": () => {
        if (fail) {
          return json(400, { error: { code: "bad_request", message: "refused (test)" } });
        }
        const rest = list({ findings: [finding({ id: 201, advisory_id: "GHSA-b-1" })], total: 201 });
        delete rest.stack;
        delete rest.tiles;
        return json(200, rest);
      },
    });
    renderCve();
    const user = userEvent.setup();

    expect(await bodyRows()).toHaveLength(200);
    await user.click(screen.getByRole("button", { name: "Show more" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load more findings: refused (test)");
    expect(await bodyRows()).toHaveLength(200);
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();

    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(async () => expect(await bodyRows()).toHaveLength(201));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("marks the list busy while a new filter loads", async () => {
    let answer: (r: Response) => void = () => {};
    serve({
      "GET /api/cve/findings": () => json(200, list({ findings: [], total: 0 })),
      "GET /api/cve/findings?state=new": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    renderCve();
    const user = userEvent.setup();

    expect(await screen.findByText("No open findings.")).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "New 2" }));

    expect(await screen.findByText("Loading the findings…")).toBeInTheDocument();
    expect(screen.queryByText("No new findings.")).toBeNull();
    expect(screen.queryByText("No open findings.")).toBeNull();
    expect(screen.getByRole("region", { name: "Findings" })).toHaveAttribute("aria-busy", "true");

    await act(async () => answer(json(200, list({ findings: [], total: 0 }))));
    expect(await screen.findByText("No new findings.")).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Findings" })).not.toHaveAttribute("aria-busy");
  });

  it("shows an error with Retry", async () => {
    let fail = true;
    serve({
      "GET /api/cve/findings": () =>
        fail ? json(500, { error: { code: "internal", message: "down (test)" } }) : json(200, list()),
    });
    renderCve();
    const user = userEvent.setup();

    const alert = await screen.findByRole("alert", {}, { timeout: 4000 });
    expect(alert).toHaveTextContent("Could not load the findings");
    expect(alert).toHaveTextContent("down (test)");
    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await header()).toBeInTheDocument();
  });
});
