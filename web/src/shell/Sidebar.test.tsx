import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { describe, expect, it, vi } from "vitest";
import type { StatusResponse } from "../api/types";
import { testStatus } from "../test/fetch";
import { Sidebar, type SidebarProps } from "./Sidebar";

/** The person the Sidebar tests show. */
const person: SidebarProps["user"] = { name: "Ada Lovelace", initials: "AL", role: "Admin" };

/** What the Sidebar tests may set; the rest is a healthy server that has started no job. */
type Shown = Partial<Pick<SidebarProps, "onSignOut" | "status" | "lastRun">>;

/** Renders the Sidebar alone in a memory router at path. */
function renderAt(path: string, shown: Shown = {}) {
  const props = { onSignOut: async () => {}, status: testStatus, lastRun: null, ...shown };
  const router = createMemoryRouter(
    [{ path: "*", element: <Sidebar user={person} {...props} /> }],
    { initialEntries: [path] },
  );
  render(<RouterProvider router={router} />);
  return screen.getByRole("navigation", { name: "Main navigation" });
}

/** The links of the nav whose aria-current is "page". */
function currentLinks(nav: HTMLElement) {
  return within(nav)
    .getAllByRole("link")
    .filter((link) => link.getAttribute("aria-current") === "page");
}

describe("Sidebar", () => {
  it("keeps the section active on a detail route", () => {
    const nav = renderAt("/investigations/42");
    const current = currentLinks(nav);
    expect(current).toHaveLength(1);
    expect(current[0]).toHaveAccessibleName("Investigations");
    expect(current[0]).toHaveClass("nav-a", "nav-on");
  });

  it("marks only Dashboard at /", () => {
    const nav = renderAt("/");
    const current = currentLinks(nav);
    expect(current).toHaveLength(1);
    expect(current[0]).toHaveAccessibleName("Dashboard");
    const others = within(nav)
      .getAllByRole("link")
      .filter((link) => link !== current[0]);
    expect(others).toHaveLength(5);
    for (const link of others) {
      expect(link).not.toHaveClass("nav-on");
    }
  });

  it("lists the Operate and Configure groups in design order", () => {
    const nav = renderAt("/");
    const names = (group: string) =>
      within(within(nav).getByRole("list", { name: group }))
        .getAllByRole("link")
        .map((link) => link.textContent);
    expect(names("Operate")).toEqual(["Dashboard", "Investigations", "CVE", "Knowledge"]);
    expect(names("Configure")).toEqual(["Projects", "Settings"]);
    expect(within(nav).getByRole("link", { name: "CVE" })).toHaveAttribute("href", "/cve");
  });

  it("toggles the menu and closes it on navigation", async () => {
    const user = userEvent.setup();
    const nav = renderAt("/");
    const menu = within(nav).getByRole("button", { name: "Menu" });
    const list = nav.querySelector("#oc-nav-list");

    expect(menu).toHaveAttribute("aria-expanded", "false");
    expect(menu).toHaveAttribute("aria-controls", "oc-nav-list");
    expect(list).not.toHaveClass("nav-open");

    await user.click(menu);
    expect(menu).toHaveAttribute("aria-expanded", "true");
    expect(list).toHaveClass("nav-list", "nav-open");

    await user.click(within(nav).getByRole("link", { name: "Knowledge" }));
    expect(menu).toHaveAttribute("aria-expanded", "false");
    expect(list).not.toHaveClass("nav-open");
    expect(currentLinks(nav)[0]).toHaveAccessibleName("Knowledge");
  });

  /** The value and the dot class of each System row, by its label. */
  function systemRows(nav: HTMLElement) {
    const panel = within(nav).getByRole("region", { name: "System" });
    const rows = [...panel.querySelectorAll(".oc-sys-row")].map((row) => [
      row.querySelector(".oc-sys-label")?.textContent,
      [row.querySelector(".oc-sys-value")?.textContent, row.querySelector(".dot")?.className],
    ]);
    return Object.fromEntries(rows) as Record<string, [string, string]>;
  }

  it("shows a healthy server, each row with its second value", () => {
    const nav = renderAt("/", { lastRun: "09:38" });
    expect(systemRows(nav)).toEqual({
      Investigator: ["Ready · cli", "dot dot-ok"],
      Scheduler: ["Running · 09:38", "dot dot-ok"],
      "Company MCP": ["Reachable", "dot dot-ok"],
      "Secret filter": ["On", "dot dot-ok"],
    });
    expect(within(nav).getByText("cli")).toHaveClass("mono");
    expect(within(nav).getByText("09:38")).toHaveClass("mono");
    for (const dot of nav.querySelectorAll(".dot")) {
      expect(dot).toHaveAttribute("aria-hidden", "true");
    }
  });

  it.each<[StatusResponse["investigator"], string, string]>([
    [{ state: "ready", mode: "api" }, "Ready · api", "dot dot-ok"],
    [{ state: "checking", mode: "cli" }, "Checking · cli", "dot dot-off"],
    [{ state: "disabled", mode: "cli" }, "Disabled · cli", "dot dot-bad"],
    [{ state: "off", mode: "off" }, "Off", "dot dot-off"],
  ])("shows the investigator %o as %s", (investigator, value, dot) => {
    const nav = renderAt("/", { status: { ...testStatus, investigator } });
    expect(systemRows(nav).Investigator).toEqual([value, dot]);
  });

  it.each<[StatusResponse["scheduler"]["state"], string | null, string, string]>([
    ["running", "24 Dec", "Running · 24 Dec", "dot dot-ok"],
    ["running", null, "Running", "dot dot-ok"],
    ["stalled", "09:38", "Stalled · 09:38", "dot dot-bad"],
    ["stalled", null, "Stalled", "dot dot-bad"],
  ])("shows a %s scheduler that last ran at %s as %s", (state, lastRun, value, dot) => {
    const scheduler = { ...testStatus.scheduler, state };
    const nav = renderAt("/", { status: { ...testStatus, scheduler }, lastRun });
    expect(systemRows(nav).Scheduler).toEqual([value, dot]);
  });

  it.each<[StatusResponse["company_mcp"]["state"], string, string]>([
    ["reachable", "Reachable", "dot dot-ok"],
    ["checking", "Checking", "dot dot-off"],
    ["unreachable", "Unreachable", "dot dot-bad"],
    ["off", "Not configured", "dot dot-off"],
  ])("shows the company MCP state %s as %s", (state, value, dot) => {
    const nav = renderAt("/", { status: { ...testStatus, company_mcp: { state } } });
    expect(systemRows(nav)["Company MCP"]).toEqual([value, dot]);
  });

  it("shows a state it does not know as Unknown, never as healthy", () => {
    const status = {
      ...testStatus,
      investigator: { state: "new-state", mode: "cli" },
      secret_filter: { state: "new-state" },
    } as unknown as StatusResponse;
    const rows = systemRows(renderAt("/", { status }));
    expect(rows.Investigator).toEqual(["Unknown", "dot dot-off"]);
    expect(rows["Secret filter"]).toEqual(["Unknown", "dot dot-off"]);
  });

  it("shows four Unknown with neutral dots and no badge after a failed fetch", () => {
    const nav = renderAt("/", { status: "unknown", lastRun: "09:38" });
    const unknown = ["Unknown", "dot dot-off"];
    expect(systemRows(nav)).toEqual({
      Investigator: unknown,
      Scheduler: unknown,
      "Company MCP": unknown,
      "Secret filter": unknown,
    });
    expect(nav.querySelector(".nav-badge")).toBeNull();
  });

  it("claims no state before the first answer", () => {
    const nav = renderAt("/", { status: null });
    const panel = within(nav).getByRole("region", { name: "System" });
    expect(within(panel).getAllByText("—")).toHaveLength(4);
    expect(within(panel).getAllByText("loading")).toHaveLength(4);
    expect(panel.textContent).not.toMatch(
      /Ready|Checking|Disabled|Off|Running|Stalled|Reachable|Unreachable|Not configured|On|Unknown/,
    );
    expect(panel.querySelectorAll(".dot.dot-off")).toHaveLength(4);
    expect(nav.querySelector(".nav-badge")).toBeNull();
  });

  it.each([1, 2])("shows both badges at %d", (n) => {
    const badges = { investigating: n, new_urgent_findings: n };
    const nav = renderAt("/", { status: { ...testStatus, badges } });

    const investigations = within(nav).getByRole("link", {
      name: `Investigations, ${n} investigating`,
    });
    const plain = investigations.querySelector(".nav-badge");
    expect(plain).not.toHaveClass("nav-badge-urgent");
    expect(plain?.querySelector("[aria-hidden=true]")?.textContent).toBe(String(n));

    const cve = within(nav).getByRole("link", { name: `CVE, ${n} new high or critical findings` });
    const urgent = cve.querySelector(".nav-badge");
    expect(urgent).toHaveClass("nav-badge-urgent");
    expect(urgent?.querySelector("[aria-hidden=true]")?.textContent).toBe(String(n));

    expect(nav.querySelectorAll(".nav-badge")).toHaveLength(2);
  });

  it("shows no badge at 0", () => {
    const nav = renderAt("/");
    expect(nav.querySelector(".nav-badge")).toBeNull();
    expect(within(nav).getByRole("link", { name: "Investigations" })).toBeInTheDocument();
    expect(within(nav).getByRole("link", { name: "CVE" })).toBeInTheDocument();
  });

  it("shows one badge without the other", () => {
    const badges = { investigating: 0, new_urgent_findings: 2 };
    const nav = renderAt("/", { status: { ...testStatus, badges } });
    expect(nav.querySelectorAll(".nav-badge")).toHaveLength(1);
    expect(within(nav).getByRole("link", { name: "Investigations" })).toBeInTheDocument();
  });

  it("shows the person and an enabled Sign out", () => {
    const nav = renderAt("/");
    expect(within(nav).getByText("Ada Lovelace")).toHaveClass("oc-user-name");
    expect(within(nav).getByText("Admin")).toHaveClass("oc-user-role");
    expect(nav.querySelector(".avatar")?.textContent).toBe("AL");
    expect(within(nav).getByRole("button", { name: "Sign out" })).toBeEnabled();
  });

  it("calls onSignOut once and disables Sign out while it runs", async () => {
    const user = userEvent.setup();
    let finish: () => void = () => {};
    const onSignOut = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          finish = resolve;
        }),
    );
    const nav = renderAt("/", { onSignOut });
    const button = within(nav).getByRole("button", { name: "Sign out" });

    await user.click(button);
    expect(onSignOut).toHaveBeenCalledTimes(1);
    expect(button).toBeDisabled();
    await user.click(button);
    expect(onSignOut).toHaveBeenCalledTimes(1);

    await act(async () => finish());
    expect(button).toBeEnabled();
    expect(within(nav).queryByRole("alert")).toBeNull();
  });

  it("says when sign-out fails and lets the person try again", async () => {
    const user = userEvent.setup();
    const onSignOut = vi
      .fn<() => Promise<void>>()
      .mockRejectedValueOnce(new Error("boom-secret-detail"))
      .mockResolvedValueOnce(undefined);
    const nav = renderAt("/", { onSignOut });

    await user.click(within(nav).getByRole("button", { name: "Sign out" }));
    const alert = await within(nav).findByRole("alert");
    expect(alert).toHaveTextContent("Sign-out failed. Try again.");
    expect(nav.textContent).not.toContain("boom-secret-detail");

    await user.click(within(nav).getByRole("button", { name: "Sign out" }));
    expect(onSignOut).toHaveBeenCalledTimes(2);
    expect(within(nav).queryByRole("alert")).toBeNull();
  });

  it("shows the brand", () => {
    const nav = renderAt("/");
    expect(within(nav).getByText("Ops Copilot")).toBeInTheDocument();
    expect(within(nav).getByText("Internal tool")).toBeInTheDocument();
  });
});
