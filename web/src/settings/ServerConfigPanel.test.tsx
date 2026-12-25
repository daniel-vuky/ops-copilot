import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { ServerConfigResponse } from "../api/types";
import { queryClient } from "../app/queryClient";
import { json, mockFetch, never } from "../test/fetch";
import { ServerConfigPanel } from "./ServerConfigPanel";

/** config builds an answer of GET /api/settings/server. */
function config(over: Partial<ServerConfigResponse> = {}): ServerConfigResponse {
  return {
    allowed_people: 18,
    allowed_domains: [],
    admins: ["owner@example.com"],
    investigator: { mode: "cli", cli_version: "2.1.326" },
    model: "claude-opus-5-5",
    budget: { tokens: 200000, turns: 30, minutes: 10 },
    concurrency: { running: 2, waiting: 20 },
    company_mcp: { token_set: true, allowed_tools: 4 },
    zero_wire: { enabled: true, last_fetched_at: "2026-12-10T23:00:07Z" },
    display_tz: "Asia/Ho_Chi_Minh",
    ...over,
  };
}

/** serve stubs fetch: GET /api/settings/server answers with answer(); anything else is 404. */
function serve(answer: () => Response | Promise<Response>) {
  return mockFetch((url, init) => {
    if ((init.method ?? "GET").toUpperCase() === "GET" && url === "/api/settings/server") {
      return answer();
    }
    return json(404, { error: { code: "not_found", message: "not found" } });
  });
}

/** renderPanel renders the panel. */
function renderPanel() {
  render(
    <QueryClientProvider client={queryClient}>
      <ServerConfigPanel />
    </QueryClientProvider>,
  );
}

/** panel is the Server configuration region. */
function panel() {
  return screen.getByRole("region", { name: "Server configuration" });
}

/** value waits for the row named term and returns its value's text. */
async function value(term: string) {
  const dt = await within(panel()).findByText(term, { selector: "dt" });
  const dd = dt.nextElementSibling;
  if (dd === null || dd.tagName !== "DD") {
    throw new Error(`no value for ${term}`);
  }
  return dd.textContent;
}

describe("ServerConfigPanel", () => {
  it("shows the rows read-only, marked as set in env", async () => {
    serve(() =>
      json(200, config({ allowed_domains: ["example.com", "example.org"], admins: ["a@example.com", "b@example.com"] })),
    );
    renderPanel();

    expect(within(panel()).getByText("Set in env · restart to change")).toHaveClass("tag");
    expect(await value("Allowed people")).toBe("18 emails");
    expect(await value("Allowed domains")).toBe("example.com, example.org");
    expect(await value("Admins")).toBe("a@example.com, b@example.com");
    expect(within(panel()).queryByRole("button")).toBeNull();
    expect(within(panel()).queryByRole("textbox")).toBeNull();
  });

  it("says 1 email for one person and None for empty lists", async () => {
    serve(() => json(200, config({ allowed_people: 1, allowed_domains: [], admins: [] })));
    renderPanel();

    expect(await value("Allowed people")).toBe("1 email");
    expect(await value("Allowed domains")).toBe("None");
    expect(await value("Admins")).toBe("None");
  });

  it.each<[string, ServerConfigResponse["investigator"], string]>([
    ["with the pinned version for cli", { mode: "cli", cli_version: "2.1.326" }, "cli · claude -p, Claude Code 2.1.326"],
    ["with the SDK for api", { mode: "api", cli_version: null }, "api · Anthropic Go SDK"],
    ["as Off for off", { mode: "off", cli_version: null }, "Off"],
  ])("shows the Investigator row %s", async (_name, investigator, text) => {
    serve(() => json(200, config({ investigator })));
    renderPanel();

    expect(await value("Investigator")).toBe(text);
  });

  it.each<[string, ServerConfigResponse["company_mcp"], string]>([
    ["with several tools", { token_set: true, allowed_tools: 4 }, "Token set · 4 read tools allowed"],
    ["with one tool", { token_set: true, allowed_tools: 1 }, "Token set · 1 read tool allowed"],
    ["with no tool", { token_set: true, allowed_tools: 0 }, "Token set · 0 read tools allowed"],
    ["with no token", { token_set: false, allowed_tools: 0 }, "Token not set"],
  ])("shows the Company MCP row %s", async (_name, companyMcp, text) => {
    serve(() => json(200, config({ company_mcp: companyMcp })));
    renderPanel();

    expect(await value("Company MCP")).toBe(text);
  });

  it.each<[string, ServerConfigResponse["zero_wire"], string]>([
    // 23:00 UTC is 06:00 the next day in Asia/Ho_Chi_Minh.
    ["on and fetched", { enabled: true, last_fetched_at: "2026-12-10T23:00:07Z" }, "On · last fetched 11 Dec 2026 06:00"],
    ["on and never fetched", { enabled: true, last_fetched_at: null }, "On · not fetched yet"],
    ["off", { enabled: false, last_fetched_at: null }, "Off"],
  ])("shows the Zero Wire row %s, last", async (_name, zeroWire, text) => {
    serve(() => json(200, config({ zero_wire: zeroWire })));
    renderPanel();

    expect(await value("Zero Wire")).toBe(text);
    const terms = Array.from(panel().querySelectorAll("dt")).map((dt) => dt.textContent);
    expect(terms).toEqual([
      "Allowed people",
      "Allowed domains",
      "Admins",
      "Investigator",
      "Model",
      "Budget per run",
      "Concurrency",
      "Company MCP",
      "Zero Wire",
    ]);
  });

  it("shows the Investigator, Model, Budget per run and Concurrency rows after Admins and before Company MCP", async () => {
    serve(() => json(200, config()));
    renderPanel();

    expect(await value("Model")).toBe("claude-opus-5-5");
    expect(await value("Budget per run")).toBe("200k tokens · 30 turns · 10 min");
    expect(await value("Concurrency")).toBe("2 running, 20 waiting at most");
    const terms = Array.from(panel().querySelectorAll("dt")).map((dt) => dt.textContent);
    expect(terms.slice(terms.indexOf("Admins"), terms.indexOf("Company MCP") + 1)).toEqual([
      "Admins",
      "Investigator",
      "Model",
      "Budget per run",
      "Concurrency",
      "Company MCP",
    ]);
  });

  it("shows a token budget that is not a multiple of 1,000 with thin spaces", async () => {
    serve(() => json(200, config({ budget: { tokens: 150500, turns: 5, minutes: 15 } })));
    renderPanel();

    expect(await value("Budget per run")).toBe("150\u2009500 tokens · 5 turns · 15 min");
  });

  it("shows the last fetch in display_tz", async () => {
    serve(() =>
      json(200, config({ display_tz: "UTC", zero_wire: { enabled: true, last_fetched_at: "2026-12-10T23:00:07Z" } })),
    );
    renderPanel();

    expect(await value("Zero Wire")).toBe("On · last fetched 10 Dec 2026 23:00");
  });

  it("renders values as text, never as markup", async () => {
    serve(() =>
      json(
        200,
        config({
          allowed_domains: ["<b>bold</b>.example"],
          investigator: { mode: "cli", cli_version: "<u>1</u>" },
          model: "<i>model</i>",
        }),
      ),
    );
    renderPanel();

    expect(await value("Allowed domains")).toBe("<b>bold</b>.example");
    expect(await value("Investigator")).toBe("cli · claude -p, Claude Code <u>1</u>");
    expect(await value("Model")).toBe("<i>model</i>");
    expect(panel().querySelector("u")).toBeNull();
    expect(panel().querySelector("i")).toBeNull();
    expect(panel().querySelector("b")).toBeNull();
  });

  it("shows a loading line while the answer is on its way", () => {
    serve(never);
    renderPanel();

    expect(within(panel()).getByText("Loading the server configuration…")).toBeInTheDocument();
    expect(panel().querySelector('[aria-busy="true"]')).not.toBeNull();
  });

  it("shows the error with Retry, and Retry loads the rows", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve(() => {
      gets += 1;
      // The query retries a 5xx once by itself; both tries fail.
      return gets <= 2
        ? json(500, { error: { code: "internal", message: "storage failed (test)" } })
        : json(200, config());
    });
    renderPanel();

    // A 5xx is retried once, a second later, before the error shows.
    const alert = await within(panel()).findByRole("alert", {}, { timeout: 4000 });
    expect(alert).toHaveTextContent("Could not load the server configuration");
    expect(alert).toHaveTextContent("storage failed (test)");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await value("Allowed people")).toBe("18 emails");
    await waitFor(() => expect(within(panel()).queryByRole("alert")).toBeNull());
  });
});
