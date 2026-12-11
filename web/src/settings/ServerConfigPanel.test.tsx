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

  it("renders values as text, never as markup", async () => {
    serve(() => json(200, config({ allowed_domains: ["<b>bold</b>.example"] })));
    renderPanel();

    expect(await value("Allowed domains")).toBe("<b>bold</b>.example");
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
