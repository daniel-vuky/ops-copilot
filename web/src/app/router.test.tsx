import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  createMemoryRouter,
  RouterProvider,
  type RouteObject,
} from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { UserProvider } from "../auth/UserContext";
import { json, mockPageFetch, never, testMe } from "../test/fetch";
import { queryClient } from "./queryClient";
import { routes } from "./router";

// Screens that load data (Knowledge, Projects) stay loading: no request is answered.
beforeEach(() => {
  mockPageFetch(() => never());
});

/** Renders the app's routes in a memory router at path, as the gate does for a signed-in person. */
function renderAt(path: string, routeList: RouteObject[] = routes) {
  const router = createMemoryRouter(routeList, { initialEntries: [path] });
  return {
    router,
    ...render(
      <QueryClientProvider client={queryClient}>
        <UserProvider value={{ user: testMe, signOut: async () => {} }}>
          <RouterProvider router={router} />
        </UserProvider>
      </QueryClientProvider>,
    ),
  };
}

/** The crumb paragraph of the Topbar, or null when the route has no section. */
function crumb(container: HTMLElement) {
  return container.querySelector(".crumb");
}

describe("routes", () => {
  const table: [path: string, section: string, title: string][] = [["/", "Operate", "Dashboard"]];

  it.each(table)("%s renders %s / %s in the shell", (path, section, title) => {
    const { container } = renderAt(path);

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent(title);
    expect(crumb(container)).toHaveTextContent(section);
    expect(crumb(container)?.textContent).toBe(section);
    expect(document.title).toBe(`${title} · Ops Copilot`);
    expect(screen.getByRole("navigation", { name: "Main navigation" })).toBeInTheDocument();
    expect(screen.getByText("This screen is not built yet.")).toBeInTheDocument();
  });

  it.each([
    ["/investigations", "Investigations", ["/api/investigations"]],
    ["/investigations/42", "Investigation", ["/api/investigations", "/api/investigations/42"]],
  ])("%s renders the Investigations screen in the shell", (path, title, requests) => {
    const calls = mockPageFetch(() => never());
    const { container } = renderAt(path);

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent(title);
    expect(crumb(container)?.textContent).toBe("Operate");
    expect(document.title).toBe(`${title} · Ops Copilot`);
    expect(screen.getByRole("navigation", { name: "Main navigation" })).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { level: 2, name: "Queue and history" }),
    ).toBeInTheDocument();
    expect(screen.queryByText("This screen is not built yet.")).toBeNull();
    expect(calls.map((c) => c.url).sort()).toEqual(requests);
  });

  it("/cve renders the CVE screen in the shell", () => {
    const calls = mockPageFetch(() => never());
    const { container } = renderAt("/cve");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("CVE");
    expect(crumb(container)?.textContent).toBe("Operate");
    expect(document.title).toBe("CVE · Ops Copilot");
    expect(screen.getByText("Loading the findings…")).toBeInTheDocument();
    expect(screen.queryByText("This screen is not built yet.")).toBeNull();
    expect(calls.map((c) => c.url).sort()).toEqual(["/api/cve/findings", "/api/projects"]);
  });

  it("/cve/projects/:projectId renders the CVE screen for that project", () => {
    const calls = mockPageFetch(() => never());
    const { container } = renderAt("/cve/projects/3?state=new");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("CVE");
    expect(crumb(container)?.textContent).toBe("Operate");
    expect(document.title).toBe("CVE · Ops Copilot");
    expect(screen.getByText("Loading the findings…")).toBeInTheDocument();
    expect(calls.map((c) => c.url).sort()).toEqual([
      "/api/cve/findings?state=new&project=3",
      "/api/projects",
    ]);
  });

  it("/cve/projects/abc renders the CVE screen's not-found message", () => {
    const calls = mockPageFetch(() => never());
    renderAt("/cve/projects/abc");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("CVE");
    expect(screen.getByText("Project not found")).toBeInTheDocument();
    expect(calls).toEqual([]);
  });

  it("/cve/findings/:findingId renders the finding page in the shell", () => {
    const calls = mockPageFetch(() => never());
    const { container } = renderAt("/cve/findings/7");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("CVE finding");
    expect(crumb(container)?.textContent).toBe("Operate");
    expect(document.title).toBe("CVE finding · Ops Copilot");
    expect(screen.getByText("Loading the finding…")).toBeInTheDocument();
    expect(screen.queryByText("This screen is not built yet.")).toBeNull();
    expect(calls.map((c) => c.url)).toEqual(["/api/cve/findings/7"]);
  });

  it("/cve/findings/abc renders the finding page's not-found message with no request", () => {
    const calls = mockPageFetch(() => never());
    renderAt("/cve/findings/abc");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("CVE finding");
    expect(screen.getByText("Finding not found")).toBeInTheDocument();
    expect(calls).toEqual([]);
  });

  it("/knowledge renders the Knowledge screen in the shell", () => {
    const { container } = renderAt("/knowledge");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Knowledge");
    expect(crumb(container)?.textContent).toBe("Operate");
    expect(document.title).toBe("Knowledge · Ops Copilot");
    expect(screen.getByRole("heading", { level: 2, name: "Add documents" })).toBeInTheDocument();
    expect(screen.queryByText("This screen is not built yet.")).toBeNull();
  });

  it("/projects renders the Projects screen in the shell", async () => {
    const calls = mockPageFetch((url) =>
      url === "/api/projects"
        ? json(200, {
            projects: [
              {
                id: 1,
                name: "Unassigned",
                builtin: true,
                newrelic_app_count: 0,
                resource_group_count: 0,
                repository_count: 0,
                recipient_count: 0,
                alert_count: 0,
              },
            ],
          })
        : never(),
    );
    const { container } = renderAt("/projects");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Projects");
    expect(crumb(container)?.textContent).toBe("Configure");
    expect(document.title).toBe("Projects · Ops Copilot");
    expect(await screen.findByText("Unassigned")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "New project" })).toBeInTheDocument();
    expect(screen.queryByText("This screen is not built yet.")).toBeNull();
    expect(calls.map((c) => c.url).sort()).toEqual(["/api/cve/projects", "/api/projects"]);
  });

  it("/settings renders the Settings screen in the shell", async () => {
    const calls = mockPageFetch((url) => {
      if (url === "/api/webhooks") {
        return json(200, {
          webhooks: [
            { source: "newrelic", state: "not_set", path_hint: null, last_accepted_at: null },
            { source: "azure", state: "not_set", path_hint: null, last_accepted_at: null },
          ],
          display_tz: "UTC",
        });
      }
      return url === "/api/projects/1"
        ? json(200, {
            id: 1,
            name: "Unassigned",
            builtin: true,
            newrelic_apps: [],
            resource_groups: [],
            repositories: [],
            recipients: [],
            created_at: "1970-01-01T00:00:00Z",
            updated_at: "1970-01-01T00:00:00Z",
          })
        : never();
    });
    const { container } = renderAt("/settings");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Settings");
    expect(crumb(container)?.textContent).toBe("Configure");
    expect(document.title).toBe("Settings · Ops Copilot");
    expect(await screen.findByText("New Relic")).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Webhooks" })).toBeInTheDocument();
    expect(screen.queryByText("This screen is not built yet.")).toBeNull();
    expect(calls.map((c) => c.url).sort()).toEqual([
      "/api/connections",
      "/api/keys",
      "/api/notifications/channels",
      "/api/projects/1",
      "/api/settings/server",
      "/api/webhooks",
    ]);
  });

  it("/knowledge/documents/:documentId renders the document page in the shell", () => {
    const calls = mockPageFetch(() => never());
    const { container } = renderAt("/knowledge/documents/42?page=2&offset=10");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Document");
    expect(crumb(container)?.textContent).toBe("Operate");
    expect(document.title).toBe("Document · Ops Copilot");
    expect(screen.getByText("Loading the document…")).toBeInTheDocument();
    expect(screen.queryByText("This screen is not built yet.")).toBeNull();
    expect(calls.map((c) => c.url)).toEqual(["/api/documents/42"]);
  });

  it("/knowledge/documents/abc renders the document page's not-found message", () => {
    renderAt("/knowledge/documents/abc");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Document");
    expect(screen.getByText("Document not found")).toBeInTheDocument();
    expect(screen.queryByText("This screen is not built yet.")).toBeNull();
  });

  it("an unknown path renders Page not found with no crumb", () => {
    const { container } = renderAt("/nope");

    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Page not found");
    expect(crumb(container)).toBeNull();
    expect(document.title).toBe("Page not found · Ops Copilot");
    expect(screen.getByRole("navigation", { name: "Main navigation" })).toBeInTheDocument();
  });
});

describe("error boundary", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  /** A page that always throws while rendering. */
  function Boom(): never {
    throw new Error("boom-secret-detail");
  }

  /** The app's routes with a throwing page added under the pathless page route. */
  function routesWithThrowingChild(): RouteObject[] {
    const [layout, ...rest] = routes;
    const [pages, ...otherChildren] = layout.children ?? [];
    expect(pages.path).toBeUndefined();
    expect(pages.errorElement).toBeDefined();
    return [
      {
        ...layout,
        children: [
          {
            ...pages,
            children: [
              { path: "boom", element: <Boom />, handle: { section: "Operate", title: "Boom" } },
              ...(pages.children ?? []),
            ],
          } as RouteObject,
          ...otherChildren,
        ],
      } as RouteObject,
      ...rest,
    ];
  }

  /** The Sidebar navigation landmark. */
  function nav() {
    return screen.getByRole("navigation", { name: "Main navigation" });
  }

  it("renders the error panel inside the mounted shell without the message", async () => {
    // React logs the caught render error; silence that one expected log.
    const consoleError = vi.spyOn(console, "error").mockImplementation(() => {});
    const { router } = renderAt("/", routesWithThrowingChild());
    const navBefore = nav();

    await act(() => router.navigate("/boom"));

    expect(consoleError).toHaveBeenCalled();
    expect(screen.getByRole("alert")).toHaveTextContent("Something went wrong");
    expect(screen.getByText("Something went wrong")).toBeInTheDocument();
    expect(nav()).toBe(navBefore);
    expect(within(nav()).getByRole("link", { name: "Dashboard" })).toBeInTheDocument();
    expect(screen.queryByText(/boom-secret-detail/)).toBeNull();
    expect(document.body.textContent).not.toContain("boom-secret-detail");
  });

  it("recovers when a nav link is followed from the error frame", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const user = userEvent.setup();
    renderAt("/boom", routesWithThrowingChild());
    const navBefore = nav();

    await user.click(within(navBefore).getByRole("link", { name: "Projects" }));

    const title = screen.getByRole("heading", { level: 1 });
    expect(title).toHaveTextContent("Projects");
    expect(title).toHaveFocus();
    expect(nav()).toBe(navBefore);
    expect(screen.queryByText("Something went wrong")).toBeNull();
    expect(screen.getByRole("button", { name: "New project" })).toBeInTheDocument();
  });

  it("falls back to a static message when the shell itself fails", () => {
    const consoleError = vi.spyOn(console, "error").mockImplementation(() => {});
    const [layout, ...rest] = routes;

    renderAt("/", [{ ...layout, element: <Boom /> } as RouteObject, ...rest]);

    expect(consoleError).toHaveBeenCalled();
    expect(screen.getByText("Something went wrong. Reload the page.")).toBeInTheDocument();
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(document.body.textContent).not.toContain("boom-secret-detail");
  });
});

describe("focus", () => {
  it("does not move focus on the first render", () => {
    renderAt("/");
    expect(document.activeElement).toBe(document.body);
  });

  it("moves focus to the new page title after navigation", async () => {
    const user = userEvent.setup();
    renderAt("/");
    const nav = screen.getByRole("navigation", { name: "Main navigation" });

    await user.click(within(nav).getByRole("link", { name: "Knowledge" }));

    const title = screen.getByRole("heading", { level: 1 });
    expect(title).toHaveTextContent("Knowledge");
    expect(title).toHaveFocus();
    expect(title).toHaveAttribute("tabindex", "-1");
  });

  it("offers a skip link to the main content as the first focusable element", async () => {
    const user = userEvent.setup();
    renderAt("/");
    const skip = screen.getByRole("link", { name: "Skip to content" });
    const main = screen.getByRole("main");

    expect(skip).toHaveAttribute("href", "#main");
    expect(main).toHaveAttribute("id", "main");
    expect(main).toHaveAttribute("tabindex", "-1");

    await user.tab();
    expect(skip).toHaveFocus();
    await user.click(skip);
    expect(main).toHaveFocus();
  });
});

describe("collapsed menu", () => {
  /** The Menu button of the Sidebar. */
  function menu() {
    const nav = screen.getByRole("navigation", { name: "Main navigation" });
    return within(nav).getByRole("button", { name: "Menu" });
  }

  /** Renders the app at path and opens the collapsed menu. */
  async function openAt(path: string) {
    const user = userEvent.setup();
    const rendered = renderAt(path);
    await user.click(menu());
    expect(menu()).toHaveAttribute("aria-expanded", "true");
    expect(document.querySelector("#oc-nav-list")).toHaveClass("nav-open");
    return { user, ...rendered };
  }

  /** Checks that the menu is closed. */
  function expectClosed() {
    expect(menu()).toHaveAttribute("aria-expanded", "false");
    expect(menu()).toHaveAttribute("aria-controls", "oc-nav-list");
    expect(document.querySelector("#oc-nav-list")).not.toHaveClass("nav-open");
  }

  it("closes after a Topbar search", async () => {
    const { user } = await openAt("/");
    await user.type(screen.getByRole("searchbox", { name: "Search documents" }), "runbook{Enter}");
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Knowledge");
    expectClosed();
  });

  it("closes after an in-page link", async () => {
    const { user } = await openAt("/nope");
    await user.click(screen.getByRole("link", { name: "Go to the dashboard" }));
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Dashboard");
    expectClosed();
  });

  it("closes after back and forward", async () => {
    const { router } = renderAt("/");
    await act(() => router.navigate("/cve"));
    const user = userEvent.setup();
    await user.click(menu());
    expect(menu()).toHaveAttribute("aria-expanded", "true");
    await act(() => router.navigate(-1));
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Dashboard");
    expectClosed();

    await user.click(menu());
    expect(menu()).toHaveAttribute("aria-expanded", "true");
    await act(() => router.navigate(1));
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("CVE");
    expectClosed();
  });

  it("stays closed when going back after a Topbar search", async () => {
    const { user, router } = await openAt("/");
    await user.type(screen.getByRole("searchbox", { name: "Search documents" }), "runbook{Enter}");
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Knowledge");
    await act(() => router.navigate(-1));
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Dashboard");
    expectClosed();
  });

  it("stays closed when going back after an in-page link", async () => {
    const { user, router } = await openAt("/nope");
    await user.click(screen.getByRole("link", { name: "Go to the dashboard" }));
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Dashboard");
    await act(() => router.navigate(-1));
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Page not found");
    expectClosed();
  });

  it("still closes on a nav link and toggles with the Menu button", async () => {
    const { user } = await openAt("/");
    await user.click(menu());
    expectClosed();
    await user.click(menu());
    const nav = screen.getByRole("navigation", { name: "Main navigation" });
    await user.click(within(nav).getByRole("link", { name: "Settings" }));
    expectClosed();
  });
});
