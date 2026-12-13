import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { describe, expect, it } from "vitest";
import type { CveFinding, CveFindingResponse } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { json, mockFetch, never, testMe } from "../test/fetch";
import { FindingPage } from "./FindingPage";

/** finding builds a finding with sensible defaults. */
function finding(over: Partial<CveFinding> = {}): CveFinding {
  return {
    id: 7,
    project_id: 2,
    project: "atlas-storefront",
    severity: "high",
    advisory_id: "GHSA-4x6r-9c2m-77qp",
    aliases: ["CVE-2026-31842", "CVE-2026-31843"],
    summary: "Header injection in redirects",
    ecosystem: "npm",
    package: "left-pad",
    installed: "1.3.0",
    guessed: false,
    fixed: "1.3.1",
    source: "package-lock.json",
    first_seen_at: "2026-11-27T02:00:00Z",
    state: "open",
    new: false,
    resolved_at: null,
    ignored: null,
    zero_wire: null,
    ...over,
  };
}

/** answer builds a GET /api/cve/findings/{id} answer. */
function answer(f: CveFinding = finding(), enabled = true): CveFindingResponse {
  return {
    display_tz: "Asia/Ho_Chi_Minh",
    finding: f,
    zero_wire: { enabled, fetched_at: enabled ? "2026-12-10T23:00:07Z" : null },
  };
}

/** A recorded request with its parsed body. */
type Sent = { method: string; url: string; body: unknown };

/** Handler answers one request from its parsed body. */
type Handler = (body: unknown) => Response | Promise<Response>;

/** serve stubs fetch: routes keyed "METHOD /path" answer; GET of finding 7 answers answer(); anything else is 404. */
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
    if (method === "GET" && url === "/api/cve/findings/7") {
      return json(200, answer());
    }
    return json(404, { error: { code: "not_found", message: "not found" } });
  });
  return sent;
}

/** writes are the state-changing requests among sent. */
function writes(sent: Sent[]) {
  return sent.filter((s) => s.method !== "GET");
}

/** renderFinding renders the finding page at path in a memory router. */
function renderFinding(path = "/cve/findings/7") {
  queryClient.setQueryData(meQueryKey, testMe);
  const router = createMemoryRouter([{ path: "/cve/findings/:findingId", element: <FindingPage /> }], {
    initialEntries: [path],
  });
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

/** details waits for the finding's details card. */
async function details() {
  return screen.findByRole("region", { name: "GHSA-4x6r-9c2m-77qp" });
}

/** value returns the text of the row named term in card. */
function value(card: HTMLElement, term: string) {
  const dt = within(card).getByText(term, { selector: "dt" });
  const dd = dt.nextElementSibling;
  if (!(dd instanceof HTMLElement) || dd.tagName !== "DD") {
    throw new Error(`no value for ${term}`);
  }
  return dd;
}

describe("FindingPage not found", () => {
  it.each(["abc", "0", "07", "-1", "1e3", "9007199254740993"])(
    "/cve/findings/%s shows the not-found panel and sends nothing",
    (id) => {
      const sent = serve();
      renderFinding(`/cve/findings/${id}`);

      expect(screen.getByText("Finding not found")).toBeInTheDocument();
      expect(screen.getByText("No finding has this number.")).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Back to CVE" })).toHaveAttribute("href", "/cve");
      expect(sent).toEqual([]);
    },
  );

  it("a server 404 shows the not-found panel, asked once", async () => {
    const sent = serve({ "GET /api/cve/findings/7": () => json(404, { error: { code: "not_found", message: "not found" } }) });
    renderFinding();

    expect(await screen.findByText("Finding not found")).toBeInTheDocument();
    expect(sent.map((s) => s.url)).toEqual(["/api/cve/findings/7"]);
  });
});

describe("FindingPage details", () => {
  it("shows every field of the finding", async () => {
    const sent = serve();
    renderFinding();

    const card = await details();
    expect(within(card).getByRole("heading", { level: 2 })).toHaveTextContent("GHSA-4x6r-9c2m-77qp");
    expect(within(card).getByText("finding 7")).toBeInTheDocument();
    expect(value(card, "Severity")).toHaveTextContent("high");
    expect(value(card, "Severity").querySelector(".sev.sev-high")).not.toBeNull();
    expect(value(card, "Advisory")).toHaveTextContent("GHSA-4x6r-9c2m-77qp");
    expect(value(card, "Aliases").textContent).toBe("CVE-2026-31842, CVE-2026-31843");
    expect(value(card, "Summary").textContent).toBe("Header injection in redirects");
    expect(value(card, "Package").textContent).toBe("left-pad");
    expect(value(card, "Ecosystem").textContent).toBe("npm");
    expect(value(card, "Installed").textContent).toBe("1.3.0");
    expect(value(card, "Fixed in").textContent).toBe("1.3.1");
    const project = within(value(card, "Project")).getByRole("link", { name: "atlas-storefront" });
    expect(project).toHaveAttribute("href", "/cve/projects/2");
    expect(value(card, "Source").textContent).toBe("package-lock.json");
    // 02:00 UTC is 09:00 in Asia/Ho_Chi_Minh.
    expect(value(card, "First seen").textContent).toBe("27 Nov 2026 09:00");
    expect(value(card, "State").textContent).toBe("Open");
    expect(within(card).queryByText("Resolved", { selector: "dt" })).toBeNull();
    expect(within(card).queryByText("Ignored by", { selector: "dt" })).toBeNull();
    expect(sent.map((s) => s.url)).toEqual(["/api/cve/findings/7"]);
  });

  it("says None with no aliases, — with no fix or summary, From a range when guessed and entered by hand", async () => {
    serve({
      "GET /api/cve/findings/7": () =>
        json(200, answer(finding({ aliases: [], fixed: null, summary: "", guessed: true, source: "by_hand" }))),
    });
    renderFinding();

    const card = await details();
    expect(value(card, "Aliases").textContent).toBe("None");
    expect(value(card, "Fixed in").textContent).toBe("—");
    expect(value(card, "Summary").textContent).toBe("—");
    expect(value(card, "Installed").textContent).toBe("1.3.0From a range");
    expect(value(card, "Source").textContent).toBe("entered by hand");
  });

  it("links a valid advisory id to OSV in a new tab, and no other", async () => {
    serve();
    renderFinding();

    const card = await details();
    const osv = within(value(card, "Advisory")).getByRole("link", { name: "GHSA-4x6r-9c2m-77qp" });
    expect(osv).toHaveAttribute("href", "https://osv.dev/vulnerability/GHSA-4x6r-9c2m-77qp");
    expect(osv).toHaveAttribute("target", "_blank");
    expect(osv).toHaveAttribute("rel", "noopener noreferrer");
  });

  it("shows an invalid advisory id as text with no link", async () => {
    serve({ "GET /api/cve/findings/7": () => json(200, answer(finding({ advisory_id: "../GHSA x" }))) });
    renderFinding();

    const card = await screen.findByRole("region", { name: "../GHSA x" });
    const advisory = value(card, "Advisory");
    expect(advisory).toHaveTextContent("../GHSA x");
    expect(within(advisory).queryByRole("link")).toBeNull();
  });

  it.each([
    ["Open", finding()],
    ["New", finding({ new: true })],
    ["Resolved", finding({ state: "resolved", resolved_at: "2026-12-05T01:30:00Z" })],
    ["Ignored", finding({ state: "ignored", ignored: { by: "ada@example.com", at: "2026-12-06T03:00:00Z", reason: "Dev only" } })],
  ])("shows the state %s", async (label, f) => {
    serve({ "GET /api/cve/findings/7": () => json(200, answer(f)) });
    renderFinding();

    const card = await details();
    expect(value(card, "State").textContent).toBe(label);
    expect(within(card).getByText(label, { selector: ".pill" })).toBeInTheDocument();
  });

  it("shows when a resolved finding was resolved", async () => {
    serve({
      "GET /api/cve/findings/7": () =>
        json(200, answer(finding({ state: "resolved", resolved_at: "2026-12-05T01:30:00Z" }))),
    });
    renderFinding();

    const card = await details();
    expect(value(card, "Resolved").textContent).toBe("05 Dec 2026 08:30");
  });

  it("shows who ignored the finding, when and why, as text", async () => {
    const reason = '<img src=x onerror="alert(1)"> not reachable';
    serve({
      "GET /api/cve/findings/7": () =>
        json(
          200,
          answer(
            finding({
              state: "ignored",
              ignored: { by: "ada@example.com", at: "2026-12-06T03:00:00Z", reason },
            }),
          ),
        ),
    });
    renderFinding();

    const card = await details();
    expect(value(card, "Ignored by").textContent).toBe("ada@example.com");
    expect(value(card, "Ignored on").textContent).toBe("06 Dec 2026 10:00");
    expect(value(card, "Reason").textContent).toBe(reason);
    expect(document.querySelector("img")).toBeNull();
  });

  it("renders server text as text", async () => {
    const evil = '<img src=x onerror="alert(1)">';
    serve({
      "GET /api/cve/findings/7": () =>
        json(
          200,
          answer(finding({ summary: evil, package: evil, project: evil, installed: evil, aliases: [evil], source: evil })),
        ),
    });
    renderFinding();

    const card = await details();
    expect(within(card).getAllByText(evil).length).toBeGreaterThanOrEqual(5);
    expect(document.querySelector("img")).toBeNull();
  });

  it("shows the Zero Wire chip with its link and tooltip", async () => {
    serve({
      "GET /api/cve/findings/7": () =>
        json(
          200,
          answer(
            finding({
              zero_wire: { slug: "mesh-router-bypass", title: "Mesh <i>router</i> bypass", reviewed_on: "2026-12-01" },
            }),
          ),
        ),
    });
    renderFinding();

    const card = await details();
    const chip = within(value(card, "Advisory")).getByRole("link", { name: "Cloudflare Zero Wire" });
    expect(chip).toHaveAttribute("href", "https://radar.cloudflare.com/zero-wire/mesh-router-bypass");
    expect(chip).toHaveAttribute("target", "_blank");
    expect(chip).toHaveAttribute("rel", "noopener noreferrer");
    expect(chip).toHaveAttribute(
      "title",
      "Cloudflare Zero Wire briefing: Mesh <i>router</i> bypass · reviewed 01 Dec 2026",
    );
    expect(document.querySelector("i")).toBeNull();
  });

  it("shows no chip for a finding in no briefing", async () => {
    serve();
    renderFinding();

    const card = await details();
    expect(within(card).queryByText("Cloudflare Zero Wire")).toBeNull();
  });

  it("shows a loading line, then an error with Retry, and Retry loads the finding", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/cve/findings/7": () => {
        gets += 1;
        // The query retries a 5xx once by itself; both tries fail.
        return gets <= 2
          ? json(500, { error: { code: "internal", message: "storage failed (test)" } })
          : json(200, answer());
      },
    });
    renderFinding();

    expect(screen.getByText("Loading the finding…")).toBeInTheDocument();
    const alert = await screen.findByRole("alert", {}, { timeout: 4000 });
    expect(alert).toHaveTextContent("Could not load the finding");
    expect(alert).toHaveTextContent("storage failed (test)");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    const card = await details();
    await waitFor(() => expect(within(card).getByRole("heading", { level: 2 })).toHaveFocus());
  });

  it("stays loading while the answer is on its way", () => {
    serve({ "GET /api/cve/findings/7": () => never() });
    renderFinding();

    expect(screen.getByText("Loading the finding…")).toBeInTheDocument();
  });
});

describe("FindingPage actions", () => {
  it("Ignore asks for a reason, posts it and shows the ignored finding", async () => {
    const ignored = finding({
      state: "ignored",
      ignored: { by: "ada.lovelace@example.com", at: "2026-12-06T03:00:00Z", reason: "Dev only" },
    });
    // The POST answer differs from the refetched finding, so the test sees which one the page keeps.
    const posted = finding({
      state: "ignored",
      ignored: { by: "posted@example.com", at: "2026-12-06T03:00:00Z", reason: "Dev only" },
    });
    let done = false;
    const sent = serve({
      "GET /api/cve/findings/7": () => json(200, answer(done ? ignored : finding())),
      "POST /api/cve/findings/7/ignore": () => {
        done = true;
        return json(200, { display_tz: "Asia/Ho_Chi_Minh", finding: posted });
      },
    });
    renderFinding();
    const user = userEvent.setup();

    const card = await details();
    await user.click(within(card).getByRole("button", { name: "Ignore" }));
    const dialog = screen.getByRole("dialog", { name: "Ignore GHSA-4x6r-9c2m-77qp?" });
    const reason = within(dialog).getByLabelText("Reason");
    expect(reason).toHaveFocus();
    expect(reason.tagName).toBe("INPUT");

    await user.click(within(dialog).getByRole("button", { name: "Ignore finding" }));
    expect(within(dialog).getByText("Give a reason for ignoring this finding.")).toBeInTheDocument();
    expect(writes(sent)).toEqual([]);

    await user.type(reason, "Dev only");
    await user.click(within(dialog).getByRole("button", { name: "Ignore finding" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(writes(sent)).toEqual([
      { method: "POST", url: "/api/cve/findings/7/ignore", body: { reason: "Dev only" } },
    ]);
    expect(await screen.findByText("GHSA-4x6r-9c2m-77qp ignored.")).toBeInTheDocument();
    expect(value(card, "State").textContent).toBe("Ignored");
    expect(value(card, "Reason").textContent).toBe("Dev only");
    // The refetched finding is newer than the POST answer and stays.
    expect(value(card, "Ignored by").textContent).toBe("ada.lovelace@example.com");
    const reopen = within(card).getByRole("button", { name: "Reopen" });
    await waitFor(() => expect(reopen).toHaveFocus());
    await waitFor(() => expect(sent.filter((s) => s.url === "/api/cve/findings/7")).toHaveLength(2));
  });

  it("shows the answer of an ignore even when the refetch after it fails", async () => {
    let gets = 0;
    serve({
      "GET /api/cve/findings/7": () => {
        gets += 1;
        return gets === 1
          ? json(200, answer())
          : json(400, { error: { code: "bad_request", message: "refetch refused (test)" } });
      },
      "POST /api/cve/findings/7/ignore": () =>
        json(200, {
          display_tz: "Asia/Ho_Chi_Minh",
          finding: finding({
            state: "ignored",
            ignored: { by: "ada.lovelace@example.com", at: "2026-12-06T03:00:00Z", reason: "Dev only" },
          }),
        }),
    });
    renderFinding();
    const user = userEvent.setup();

    const card = await details();
    await user.click(within(card).getByRole("button", { name: "Ignore" }));
    await user.type(screen.getByLabelText("Reason"), "Dev only{Enter}");

    expect(await within(card).findByRole("button", { name: "Reopen" })).toBeInTheDocument();
    expect(value(card, "State").textContent).toBe("Ignored");
    expect(value(card, "Ignored by").textContent).toBe("ada.lovelace@example.com");
    await waitFor(() => expect(gets).toBe(2));
  });

  it("offers Ignore on a resolved finding", async () => {
    serve({
      "GET /api/cve/findings/7": () =>
        json(200, answer(finding({ state: "resolved", resolved_at: "2026-12-05T01:30:00Z" }))),
    });
    renderFinding();

    const card = await details();
    expect(within(card).getByRole("button", { name: "Ignore" })).toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: "Reopen" })).toBeNull();
  });

  it("Cancel closes the dialog without a request and returns focus", async () => {
    const sent = serve();
    renderFinding();
    const user = userEvent.setup();

    const card = await details();
    const button = within(card).getByRole("button", { name: "Ignore" });
    await user.click(button);
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog")).toBeNull();
    expect(writes(sent)).toEqual([]);
    await waitFor(() => expect(button).toHaveFocus());
  });

  it("Ignore shows a refusal in the dialog and keeps it open", async () => {
    serve({
      "POST /api/cve/findings/7/ignore": () =>
        json(400, { error: { code: "bad_request", message: "the reason is not valid (test)" } }),
    });
    renderFinding();
    const user = userEvent.setup();

    const card = await details();
    await user.click(within(card).getByRole("button", { name: "Ignore" }));
    const dialog = screen.getByRole("dialog");
    await user.type(within(dialog).getByLabelText("Reason"), "x");
    await user.click(within(dialog).getByRole("button", { name: "Ignore finding" }));

    expect(await within(dialog).findByText("the reason is not valid (test)")).toBeInTheDocument();
  });

  it("Reopen posts at once and shows the reopened finding", async () => {
    const ignored = finding({
      state: "ignored",
      ignored: { by: "ada@example.com", at: "2026-12-06T03:00:00Z", reason: "Dev only" },
    });
    let done = false;
    const sent = serve({
      "GET /api/cve/findings/7": () => json(200, answer(done ? finding() : ignored)),
      "POST /api/cve/findings/7/reopen": () => {
        done = true;
        return json(200, { display_tz: "Asia/Ho_Chi_Minh", finding: finding() });
      },
    });
    renderFinding();
    const user = userEvent.setup();

    const card = await details();
    const button = within(card).getByRole("button", { name: "Reopen" });
    await user.click(button);

    expect(screen.queryByRole("dialog")).toBeNull();
    await waitFor(() =>
      expect(writes(sent)).toEqual([{ method: "POST", url: "/api/cve/findings/7/reopen", body: undefined }]),
    );
    expect(await screen.findByText("GHSA-4x6r-9c2m-77qp reopened.")).toBeInTheDocument();
    expect(value(card, "State").textContent).toBe("Open");
    expect(within(card).queryByText("Ignored by", { selector: "dt" })).toBeNull();
    // The same control stays focused and now offers Ignore.
    expect(within(card).getByRole("button", { name: "Ignore" })).toHaveFocus();
    await waitFor(() => expect(sent.filter((s) => s.url === "/api/cve/findings/7")).toHaveLength(2));
  });

  it("sends one reopen while one is in flight", async () => {
    const sent = serve({
      "GET /api/cve/findings/7": () =>
        json(
          200,
          answer(finding({ state: "ignored", ignored: { by: "ada@example.com", at: "2026-12-06T03:00:00Z", reason: "x" } })),
        ),
      "POST /api/cve/findings/7/reopen": () => never(),
    });
    renderFinding();
    const user = userEvent.setup();

    const card = await details();
    const button = within(card).getByRole("button", { name: "Reopen" });
    await user.click(button);
    await waitFor(() => expect(button).toHaveAttribute("aria-disabled", "true"));
    await user.click(button);

    expect(writes(sent)).toHaveLength(1);
  });

  it("a failed Reopen says why", async () => {
    serve({
      "GET /api/cve/findings/7": () =>
        json(
          200,
          answer(finding({ state: "ignored", ignored: { by: "ada@example.com", at: "2026-12-06T03:00:00Z", reason: "x" } })),
        ),
      "POST /api/cve/findings/7/reopen": () => json(404, { error: { code: "not_found", message: "gone (test)" } }),
    });
    renderFinding();
    const user = userEvent.setup();

    const card = await details();
    await user.click(within(card).getByRole("button", { name: "Reopen" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not reopen GHSA-4x6r-9c2m-77qp: gone (test)");
  });
});
