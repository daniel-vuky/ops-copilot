import { onlineManager, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { describe, expect, it } from "vitest";
import type { Me, Project, ProjectSummary, Stack } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { UserProvider } from "../auth/UserContext";
import { json, mockFetch, never, testMe } from "../test/fetch";
import { Projects } from "./Projects";

/** member is testMe with the member role. */
const member: Me = { ...testMe, role: "member" };

/** unassignedRow is the built-in project's list row. */
const unassignedRow: ProjectSummary = {
  id: 1,
  name: "Unassigned",
  builtin: true,
  newrelic_app_count: 0,
  resource_group_count: 0,
  repository_count: 0,
  recipient_count: 1,
  alert_count: 0,
};

/** row builds a list row with sensible defaults. */
function row(over: Partial<ProjectSummary> = {}): ProjectSummary {
  return {
    id: 2,
    name: "atlas-storefront",
    builtin: false,
    newrelic_app_count: 3,
    resource_group_count: 1,
    repository_count: 2,
    recipient_count: 2,
    alert_count: 3,
    ...over,
  };
}

/** project builds a full project with sensible defaults. */
function project(over: Partial<Project> = {}): Project {
  return {
    id: 2,
    name: "atlas-storefront",
    builtin: false,
    newrelic_apps: ["checkout-api", "storefront-web"],
    resource_groups: ["rg-atlas-prod"],
    repositories: ["commerce/atlas-storefront"],
    recipients: ["khoa@example.test"],
    created_at: "2026-12-01T09:00:00Z",
    updated_at: "2026-12-01T09:00:00Z",
    ...over,
  };
}

/** unassigned is the built-in project. */
const unassigned = project({
  id: 1,
  name: "Unassigned",
  builtin: true,
  newrelic_apps: [],
  resource_groups: [],
  repositories: [],
  recipients: ["ops@example.test"],
  created_at: "1970-01-01T00:00:00Z",
  updated_at: "1970-01-01T00:00:00Z",
});

/** emptyStack is the answer of a stack nobody has declared yet. */
const emptyStack: Stack = { package_count: 0, display_tz: "UTC", files: [], packages: [] };

/** A recorded request with its parsed body. */
type Sent = { method: string; url: string; body: unknown };

/** Handler answers one request from its parsed body. */
type Handler = (body: unknown) => Response | Promise<Response>;

/**
 * serve stubs fetch: routes keyed "METHOD /path" answer; GET /api/projects
 * defaults to Unassigned and one project, GET of a project's stack to an
 * empty stack and GET /api/cve/projects to no counts; unknown requests
 * answer 404.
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
    if (method === "GET" && url === "/api/projects") {
      return json(200, { projects: [unassignedRow, row()] });
    }
    if (method === "GET" && /^\/api\/projects\/[1-9][0-9]*\/stack$/.test(url)) {
      return json(200, emptyStack);
    }
    if (method === "GET" && url === "/api/cve/projects") {
      return json(200, { projects: [] });
    }
    return json(404, { error: { code: "not_found", message: "not found" } });
  });
  return sent;
}

/** writes are the state-changing requests among sent. */
function writes(sent: Sent[]) {
  return sent.filter((s) => s.method !== "GET");
}

/** errorBody builds an /api error envelope with the optional field and entry. */
function errorBody(status: number, code: string, message: string, field?: string, entry?: string) {
  return json(status, { error: { code, message, field, entry } });
}

/** renderProjects renders the screen at path for user, in a memory router. */
function renderProjects(path = "/projects", user: Me = testMe) {
  queryClient.setQueryData(meQueryKey, user);
  const router = createMemoryRouter([{ path: "/projects", element: <Projects /> }], {
    initialEntries: [path],
  });
  render(
    <QueryClientProvider client={queryClient}>
      <UserProvider value={{ user, signOut: async () => {} }}>
        <RouterProvider router={router} />
      </UserProvider>
    </QueryClientProvider>,
  );
  return router;
}

/** The project list card. */
function listCard() {
  return screen.getByRole("region", { name: /^Projects/ });
}

/** The editor form. */
async function editor() {
  return screen.findByRole("form");
}

/** field finds an editor control by its label. */
function field(form: HTMLElement, label: RegExp) {
  return within(form).getByLabelText(label) as HTMLInputElement | HTMLTextAreaElement;
}

describe("Projects list", () => {
  it("lists Unassigned first, then each project with its counts, and New project", async () => {
    serve({
      "GET /api/projects": () =>
        json(200, {
          projects: [
            unassignedRow,
            row(),
            row({ id: 3, name: "nova-payments", newrelic_app_count: 1, resource_group_count: 2 }),
          ],
        }),
    });
    renderProjects();

    const card = listCard();
    const items = await within(card).findAllByRole("listitem");
    expect(items).toHaveLength(3);
    expect(items[0]).toHaveTextContent("Unassigned");
    expect(items[0]).toHaveTextContent("Alerts that match no project · no repositories");
    expect(items[1]).toHaveTextContent("atlas-storefront");
    expect(items[1]).toHaveTextContent("3 New Relic apps · 1 resource group");
    expect(items[2]).toHaveTextContent("1 New Relic app · 2 resource groups");
    expect(within(card).getByRole("heading", { level: 2 })).toHaveTextContent("Projects · 2");
    expect(within(card).getByRole("button", { name: "New project" })).toBeInTheDocument();
    expect(within(items[1]).getByRole("link")).toHaveAttribute("href", "/projects?project=2");
  });

  it.each([
    [0, "0 alerts"],
    [1, "1 alert"],
    [5, "5 alerts"],
  ])("shows alert_count %i on Unassigned as the tag %j, and no alert tag on a project", async (n, text) => {
    serve({
      "GET /api/projects": () =>
        json(200, { projects: [{ ...unassignedRow, alert_count: n }, row({ alert_count: 3 })] }),
    });
    renderProjects();

    const items = await within(listCard()).findAllByRole("listitem");
    const tags = items[0].querySelectorAll<HTMLElement>(".tag");
    expect(tags).toHaveLength(1);
    expect(tags[0].textContent).toBe(text);
    expect(within(tags[0]).getByText(String(n))).toHaveClass("mono");
    expect(items[1].querySelector(".tag")).toBeNull();
    expect(items[1]).not.toHaveTextContent(/alert/i);
  });

  it("shows each project's new CVEs from /api/cve/projects, and nothing at 0", async () => {
    const sent = serve({
      "GET /api/projects": () =>
        json(200, {
          projects: [
            unassignedRow,
            row(),
            row({ id: 3, name: "nova-payments" }),
            row({ id: 4, name: "quiet-service" }),
            row({ id: 5, name: "no-findings" }),
          ],
        }),
      "GET /api/cve/projects": () =>
        json(200, {
          projects: [
            { project_id: 2, open: 3, new: 2 },
            { project_id: 3, open: 1, new: 1 },
            { project_id: 4, open: 4, new: 0 },
          ],
        }),
    });
    renderProjects();

    const items = await within(listCard()).findAllByRole("listitem");
    await waitFor(() => expect(within(items[1]).getByText(/new CVE/).textContent).toBe("2 new CVEs"));
    const tag = items[1].querySelector<HTMLElement>(".tag");
    expect(tag?.textContent).toBe("2 new CVEs");
    expect(within(tag as HTMLElement).getByText("2")).toHaveClass("mono");
    expect(items[2].querySelector(".tag")?.textContent).toBe("1 new CVE");
    expect(items[3].querySelector(".tag")).toBeNull();
    expect(items[3]).not.toHaveTextContent(/CVE/);
    expect(items[4].querySelector(".tag")).toBeNull();
    expect(items[0]).not.toHaveTextContent(/CVE/);
    expect(sent.filter((s) => s.url === "/api/cve/projects")).toHaveLength(1);
    expect(within(listCard()).queryByText("New CVE counts could not be loaded.")).toBeNull();
  });

  it("shows the list without counts when /api/cve/projects fails", async () => {
    serve({ "GET /api/cve/projects": () => errorBody(403, "forbidden", "no (test)") });
    renderProjects();

    const items = await within(listCard()).findAllByRole("listitem");
    expect(items[1]).toHaveTextContent("atlas-storefront");
    expect(items[1]).not.toHaveTextContent(/CVE/);
    expect(await within(listCard()).findByText("New CVE counts could not be loaded.")).toBeInTheDocument();
    expect(within(listCard()).queryByRole("alert")).toBeNull();
  });

  it("asks to choose a project when none is chosen", async () => {
    serve();
    renderProjects();
    expect(await screen.findByText(/Choose a project to edit it/)).toBeInTheDocument();
    expect(screen.queryByRole("form")).toBeNull();
  });

  it("shows names as text, never as markup", async () => {
    serve({
      "GET /api/projects": () => json(200, { projects: [unassignedRow, row({ name: "<b>bold</b>" })] }),
    });
    renderProjects();
    expect(await within(listCard()).findByText("<b>bold</b>")).toBeInTheDocument();
    expect(listCard().querySelector("b")).toBeNull();
  });

  it("shows a load error with Retry", async () => {
    let fail = true;
    serve({
      "GET /api/projects": () =>
        fail
          ? errorBody(500, "internal", "the server failed")
          : json(200, { projects: [unassignedRow] }),
    });
    renderProjects();
    const alert = await within(listCard()).findByRole("alert", {}, { timeout: 3000 });
    expect(alert).toHaveTextContent("Could not load the projects");
    expect(alert).toHaveTextContent("the server failed");
    fail = false;
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await within(listCard()).findByText("Unassigned")).toBeInTheDocument();
  });

  it("marks the chosen project as the current one", async () => {
    serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");
    const link = await within(listCard()).findByRole("link", { name: /atlas-storefront/ });
    expect(link).toHaveAttribute("aria-current", "page");
    expect(within(listCard()).getByRole("link", { name: /Unassigned/ })).not.toHaveAttribute(
      "aria-current",
    );
  });
});

describe("Projects editor", () => {
  it("loads the chosen project into the fields, one entry per line", async () => {
    const sent = serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");

    const form = await editor();
    expect(form).toHaveAccessibleName("atlas-storefront · where to look");
    expect(field(form, /^Name/)).toHaveValue("atlas-storefront");
    expect(field(form, /^New Relic apps/)).toHaveValue("checkout-api\nstorefront-web");
    expect(field(form, /^Azure resource groups/)).toHaveValue("rg-atlas-prod");
    expect(field(form, /^Repositories/)).toHaveValue("commerce/atlas-storefront");
    expect(field(form, /^Report recipients/)).toHaveValue("khoa@example.test");
    expect(within(form).queryByText(/Declared stack/)).toBeNull();
    expect(sent.some((s) => s.url === "/api/projects/2")).toBe(true);
  });

  it("makes repositories and recipients read-only and Admin only for a member", async () => {
    serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2", member);

    const form = await editor();
    expect(field(form, /^Name/)).not.toHaveAttribute("readonly");
    expect(field(form, /^New Relic apps/)).not.toHaveAttribute("readonly");
    expect(field(form, /^Azure resource groups/)).not.toHaveAttribute("readonly");
    const repos = field(form, /^Repositories/);
    const recipients = field(form, /^Report recipients/);
    expect(repos).toHaveAttribute("readonly");
    expect(recipients).toHaveAttribute("readonly");
    expect(repos).toHaveAccessibleDescription(/Admin only/);
    expect(recipients).toHaveAccessibleDescription(/Admin only/);
    expect(recipients).toHaveAccessibleDescription(/Allowlisted emails only/);
  });

  it("lets an admin edit repositories and recipients, still marked Admin only", async () => {
    serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");

    const form = await editor();
    expect(field(form, /^Repositories/)).not.toHaveAttribute("readonly");
    const recipients = field(form, /^Report recipients/);
    expect(recipients).not.toHaveAttribute("readonly");
    expect(recipients).toHaveAccessibleDescription(/Admin only/);
    expect(recipients).toHaveAccessibleDescription(/Allowlisted emails only/);
  });

  it("member save sends only the core section", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () => json(200, project({ newrelic_apps: ["checkout-api"] })),
    });
    renderProjects("/projects?project=2", member);
    const user = userEvent.setup();

    const form = await editor();
    const apps = field(form, /^New Relic apps/);
    await user.clear(apps);
    await user.type(apps, "  checkout-api {Enter}{Enter}");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    expect(writes(sent)).toEqual([
      {
        method: "PUT",
        url: "/api/projects/2",
        body: { name: "atlas-storefront", newrelic_apps: ["checkout-api"], resource_groups: ["rg-atlas-prod"] },
      },
    ]);
    expect(apps).toHaveValue("checkout-api");
  });

  it("admin save sends each changed section in order, and nothing unchanged", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () => json(200, project({ name: "atlas" })),
      "PUT /api/projects/2/recipients": () =>
        json(200, project({ name: "atlas", recipients: ["khoa@example.test", "linh@example.test"] })),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.clear(field(form, /^Name/));
    await user.type(field(form, /^Name/), "atlas");
    await user.type(field(form, /^Report recipients/), "{Enter}Linh@Example.test");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    expect(writes(sent).map((s) => `${s.method} ${s.url}`)).toEqual([
      "PUT /api/projects/2",
      "PUT /api/projects/2/recipients",
    ]);
    expect(writes(sent)[1].body).toEqual({
      recipients: ["khoa@example.test", "Linh@Example.test"],
    });
    // The fields show what the server stored.
    expect(field(form, /^Report recipients/)).toHaveValue("khoa@example.test\nlinh@example.test");
    expect(form).toHaveAccessibleName("atlas · where to look");
  });

  it("says there is nothing to save when nothing changed", async () => {
    const sent = serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(await within(form).findByText("No changes to save.")).toBeInTheDocument();
    expect(writes(sent)).toEqual([]);
  });

  it("shows a duplicate next to the field the server names, and stops there", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () =>
        errorBody(
          409,
          "duplicate",
          'New Relic app "PAY-API" already belongs to project "nova-payments"',
          "newrelic_apps",
          "PAY-API",
        ),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    const apps = field(form, /^New Relic apps/);
    await user.type(apps, "{Enter}PAY-API");
    await user.type(field(form, /^Repositories/), "{Enter}commerce/other");
    // What the field says when it takes focus is what a screen reader reads.
    const atFocus: (string | null)[] = [];
    apps.addEventListener("focus", () => atFocus.push(apps.getAttribute("aria-invalid")));
    await user.click(within(form).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(apps).toHaveAttribute("aria-invalid", "true"));
    expect(apps).toHaveAccessibleDescription(/already belongs to project "nova-payments"/);
    expect(apps).toHaveFocus();
    expect(atFocus).toEqual(["true"]);
    expect(field(form, /^Azure resource groups/)).not.toHaveAttribute("aria-invalid");
    expect(writes(sent).map((s) => s.url)).toEqual(["/api/projects/2"]);
    expect(within(form).queryByText("Saved.")).toBeNull();
    expect(
      within(form).getByText("Not saved: name, New Relic apps and resource groups; repositories."),
    ).toBeInTheDocument();
  });

  it("says nothing more than the field error when the only section is refused", async () => {
    serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () =>
        errorBody(409, "duplicate", "taken by project nova (test)", "resource_groups", "rg-x"),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    const groups = field(form, /^Azure resource groups/);
    await user.type(groups, "{Enter}rg-x");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(groups).toHaveAttribute("aria-invalid", "true"));
    expect(within(form).getByRole("status")).toBeEmptyDOMElement();
  });

  it("moves focus to a refused field that another field's Enter submitted, and says nothing more", async () => {
    serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () =>
        errorBody(
          409,
          "duplicate",
          'New Relic app "PAY-API" already belongs to project "nova-payments" (test)',
          "newrelic_apps",
          "PAY-API",
        ),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    const apps = field(form, /^New Relic apps/);
    const name = field(form, /^Name/);
    await user.clear(name);
    await user.type(name, "nova-renamed{Enter}");

    await waitFor(() => expect(apps).toHaveAttribute("aria-invalid", "true"));
    expect(apps).toHaveFocus();
    expect(within(form).getByRole("status")).toBeEmptyDOMElement();
  });

  it("announces a refused field that already has focus in the status line", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () =>
        errorBody(
          409,
          "duplicate",
          'project name "nova-payments" is taken by project "nova-payments" (test)',
          "name",
          "nova-payments",
        ),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Repositories/), "{Enter}commerce/other");
    const name = field(form, /^Name/);
    await user.clear(name);
    await user.type(name, "nova-payments{Enter}");

    await waitFor(() => expect(name).toHaveAttribute("aria-invalid", "true"));
    expect(name).toHaveFocus();
    expect(within(form).getByRole("status").textContent).toBe(
      'Not saved: name, New Relic apps and resource groups; repositories. project name "nova-payments" is taken by project "nova-payments" (test)',
    );
    expect(writes(sent).map((s) => s.url)).toEqual(["/api/projects/2"]);
  });

  it("shows a refused recipient next to the recipients field", async () => {
    serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2/recipients": () =>
        errorBody(
          400,
          "bad_request",
          'report recipient "x@other.test": not an allowlisted email',
          "recipients",
          "x@other.test",
        ),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    const recipients = field(form, /^Report recipients/);
    await user.type(recipients, "{Enter}x@other.test");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(recipients).toHaveAttribute("aria-invalid", "true"));
    expect(recipients).toHaveAccessibleDescription(/"x@other.test": not an allowlisted email/);
  });

  it("shows an error that names no field above the fields", async () => {
    serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () => errorBody(500, "internal", "the server failed"),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Could not save: the server failed",
    );
  });

  it("disables Save while a save is in flight", async () => {
    serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () => never(),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(within(form).getByRole("button", { name: "Saving…" })).toBeDisabled();
  });

  it("makes every field read-only while a save is in flight, so nothing typed is replaced", async () => {
    let answer: (res: Response) => void = () => {};
    serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    const labels = [/^Name/, /^New Relic apps/, /^Azure resource groups/, /^Repositories/, /^Report recipients/];
    for (const label of labels) {
      expect(field(form, label)).toHaveAttribute("readonly");
    }
    const groups = field(form, /^Azure resource groups/);
    await user.type(groups, "{Enter}rg-typed");
    expect(groups).toHaveValue("rg-atlas-prod");

    answer(json(200, project({ name: "atlas-storefront-2" })));
    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    for (const label of labels) {
      expect(field(form, label)).not.toHaveAttribute("readonly");
    }
  });

  it("sends one save for two submits in the same tick", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () => never(),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    act(() => {
      fireEvent.submit(form);
      fireEvent.submit(form);
    });

    await waitFor(() => expect(writes(sent)).toHaveLength(1));
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(writes(sent)).toHaveLength(1);
  });

  it("never sends a member's repositories or recipients, even if their text changes", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": (body) => json(200, project({ ...(body as object) })),
    });
    renderProjects("/projects?project=2", member);
    const user = userEvent.setup();

    const form = await editor();
    // The fields are read-only; a change event still reaches the form.
    fireEvent.change(field(form, /^Repositories/), { target: { value: "commerce/other" } });
    fireEvent.change(field(form, /^Report recipients/), { target: { value: "x@example.test" } });
    await user.click(within(form).getByRole("button", { name: "Save" }));
    expect(await within(form).findByText("No changes to save.")).toBeInTheDocument();
    expect(writes(sent)).toEqual([]);

    await user.type(field(form, /^Name/), "-2");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    expect(writes(sent).map((s) => `${s.method} ${s.url}`)).toEqual(["PUT /api/projects/2"]);
  });

  it("does not send back a section someone else changed that this editor did not write", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      // Someone else replaced the recipients meanwhile; the core answer shows it.
      "PUT /api/projects/2": (body) =>
        json(200, project({ ...(body as object), recipients: ["other@example.test"] })),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    const name = field(form, /^Name/);
    await user.type(name, "-2");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    await user.type(name, "-3");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(writes(sent)).toHaveLength(2));
    expect(await within(form).findByText("Saved.")).toBeInTheDocument();

    expect(writes(sent).map((s) => s.url)).toEqual(["/api/projects/2", "/api/projects/2"]);
    expect(field(form, /^Report recipients/)).toHaveValue("khoa@example.test");
  });

  it("says which sections were stored when a later one is refused", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () => json(200, project({ name: "atlas" })),
      "PUT /api/projects/2/recipients": () =>
        errorBody(
          400,
          "bad_request",
          'report recipient "x@other.test": not an allowlisted email',
          "recipients",
          "x@other.test",
        ),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.clear(field(form, /^Name/));
    await user.type(field(form, /^Name/), "atlas");
    const recipients = field(form, /^Report recipients/);
    await user.type(recipients, "{Enter}x@other.test");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(
      await within(form).findByText(
        "Saved: name, New Relic apps and resource groups. Not saved: report recipients.",
      ),
    ).toBeInTheDocument();
    expect(recipients).toHaveAttribute("aria-invalid", "true");
    expect(recipients).toHaveAccessibleDescription(/not an allowlisted email/);
    expect(writes(sent).map((s) => s.url)).toEqual([
      "/api/projects/2",
      "/api/projects/2/recipients",
    ]);
    expect(form).toHaveAccessibleName("atlas · where to look");
  });

  it("clears a field's error and the status when that field is edited", async () => {
    serve({
      "GET /api/projects/2": () => json(200, project()),
      "PUT /api/projects/2": () =>
        errorBody(409, "duplicate", "taken by project nova", "resource_groups", "rg-x"),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.click(within(form).getByRole("button", { name: "Save" }));
    expect(await within(form).findByText("No changes to save.")).toBeInTheDocument();
    await user.type(field(form, /^Name/), "-2");
    expect(within(form).queryByText("No changes to save.")).toBeNull();

    const groups = field(form, /^Azure resource groups/);
    await user.type(groups, "{Enter}rg-x");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(groups).toHaveAttribute("aria-invalid", "true"));
    await user.type(groups, "y");
    expect(groups).not.toHaveAttribute("aria-invalid");
    expect(within(form).queryByText("taken by project nova")).toBeNull();
  });

  it("starts the form from a fresh answer, not from a cached one", async () => {
    queryClient.setQueryData(["projects", "project", 2], project({ name: "stale-name" }));
    let answer: (res: Response) => void = () => {};
    serve({
      "GET /api/projects/2": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    renderProjects("/projects?project=2");

    expect(await screen.findByText("Loading the project…")).toBeInTheDocument();
    expect(screen.queryByRole("form")).toBeNull();
    answer(json(200, project({ name: "fresh-name" })));
    const form = await editor();
    expect(field(form, /^Name/)).toHaveValue("fresh-name");
  });

  it("shows a load error, not a cached project, when the fetch fails", async () => {
    queryClient.setQueryData(["projects", "project", 2], project({ name: "stale-name" }));
    serve({ "GET /api/projects/2": () => errorBody(500, "internal", "down (test)") });
    renderProjects("/projects?project=2");

    // A 5xx is retried once, a second later, before the error shows.
    expect(await screen.findByText("down (test)", {}, { timeout: 4000 })).toBeInTheDocument();
    expect(screen.getByText("Could not load the project", { selector: "p" })).toBeInTheDocument();
    expect(screen.queryByRole("form")).toBeNull();
  });

  it("does not refetch the project when the network comes back", async () => {
    const sent = serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");

    await editor();
    act(() => {
      onlineManager.setOnline(false);
    });
    act(() => {
      onlineManager.setOnline(true);
    });

    // The list is refetched, so the reconnect was seen; the project is not.
    await waitFor(() => expect(sent.filter((s) => s.url === "/api/projects")).toHaveLength(2));
    expect(sent.filter((s) => s.url === "/api/projects/2")).toHaveLength(1);
    expect(screen.getByRole("form")).toBeInTheDocument();
  });

  it("shows an error about a field the form does not show above the fields", async () => {
    serve({
      "POST /api/projects": () =>
        errorBody(400, "bad_request", "recipients are not taken here", "recipients"),
    });
    renderProjects("/projects?project=new");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "nova");
    await user.click(within(form).getByRole("button", { name: "Create" }));

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Could not create the project: recipients are not taken here",
    );
  });

  it("says Project not found for an unknown id", async () => {
    serve();
    renderProjects("/projects?project=9");
    expect(await screen.findByText("Project not found")).toBeInTheDocument();
    expect(screen.queryByRole("form")).toBeNull();
  });

  it("says Project not found for a malformed id without asking the server", async () => {
    const sent = serve();
    renderProjects("/projects?project=abc");
    expect(await screen.findByText("Project not found")).toBeInTheDocument();
    expect(sent.map((s) => s.url).sort()).toEqual(["/api/cve/projects", "/api/projects"]);
  });
});

describe("Unassigned", () => {
  it("keeps its name and lists fixed and lets an admin edit its recipients", async () => {
    const sent = serve({
      "GET /api/projects/1": () => json(200, unassigned),
      "PUT /api/projects/1/recipients": () =>
        json(200, { ...unassigned, recipients: ["ops@example.test", "sre@example.test"] }),
    });
    renderProjects("/projects?project=1");
    const user = userEvent.setup();

    const form = await editor();
    expect(field(form, /^Name/)).toHaveAttribute("readonly");
    expect(within(form).queryByLabelText(/^New Relic apps/)).toBeNull();
    expect(within(form).queryByLabelText(/^Azure resource groups/)).toBeNull();
    expect(within(form).queryByLabelText(/^Repositories/)).toBeNull();
    expect(within(form).getByText(/no New Relic apps, resource groups or repositories/)).toBeInTheDocument();

    await user.type(field(form, /^Report recipients/), "{Enter}sre@example.test");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    expect(writes(sent)).toEqual([
      {
        method: "PUT",
        url: "/api/projects/1/recipients",
        body: { recipients: ["ops@example.test", "sre@example.test"] },
      },
    ]);
  });

  it("has nothing a member can save", async () => {
    serve({ "GET /api/projects/1": () => json(200, unassigned) });
    renderProjects("/projects?project=1", member);

    const form = await editor();
    expect(field(form, /^Report recipients/)).toHaveAttribute("readonly");
    expect(within(form).queryByRole("button", { name: "Save" })).toBeNull();
  });
});

describe("New project", () => {
  it("opens an empty form from New project and creates the project", async () => {
    const created = project({ id: 7, name: "nova-payments", newrelic_apps: ["pay-api"], repositories: [], recipients: [] });
    const sent = serve({
      "POST /api/projects": () => json(201, created),
      "GET /api/projects/7": () => json(200, created),
    });
    const router = renderProjects();
    const user = userEvent.setup();

    await user.click(await within(listCard()).findByRole("button", { name: "New project" }));
    expect(router.state.location.search).toBe("?project=new");

    const form = await editor();
    expect(form).toHaveAccessibleName("New project");
    expect(within(form).queryByLabelText(/^Repositories/)).toBeNull();
    expect(within(form).queryByLabelText(/^Report recipients/)).toBeNull();
    await user.type(field(form, /^Name/), "nova-payments");
    await user.type(field(form, /^New Relic apps/), "pay-api");
    await user.click(within(form).getByRole("button", { name: "Create" }));

    await waitFor(() => expect(router.state.location.search).toBe("?project=7"));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    const next = await screen.findByRole("form", { name: "nova-payments · where to look" });
    expect(within(next).getByText("Project created.")).toBeInTheDocument();
    expect(writes(sent)).toEqual([
      {
        method: "POST",
        url: "/api/projects",
        body: { name: "nova-payments", newrelic_apps: ["pay-api"], resource_groups: [] },
      },
    ]);
  });

  it("drops the Project created notice once another project is chosen before it loads", async () => {
    const created = project({ id: 7, name: "nova-payments", newrelic_apps: [], repositories: [], recipients: [] });
    let gets7 = 0;
    let land7: (res: Response) => void = () => {};
    serve({
      "POST /api/projects": () => json(201, created),
      "GET /api/projects/7": () => {
        gets7 += 1;
        if (gets7 === 1) {
          return new Promise<Response>((resolve) => {
            land7 = resolve;
          });
        }
        return json(200, created);
      },
      "GET /api/projects/2": () => json(200, project()),
    });
    const router = renderProjects("/projects?project=new");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "nova-payments");
    await user.click(within(form).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(router.state.location.search).toBe("?project=7"));
    expect(await screen.findByRole("region", { name: "Loading the project" })).toBeInTheDocument();

    // Project 7 has not loaded yet; choose project 2, then come back to 7.
    await act(async () => {
      await router.navigate("/projects?project=2");
    });
    expect(await screen.findByRole("form", { name: "atlas-storefront · where to look" })).toBeInTheDocument();
    expect(screen.queryByText("Project created.")).toBeNull();
    await act(async () => {
      await router.navigate("/projects?project=7");
    });
    await act(async () => {
      land7(json(200, created));
    });

    const back = await screen.findByRole("form", { name: "nova-payments · where to look" });
    expect(within(back).queryByText("Project created.")).toBeNull();
    expect(screen.queryByText("Project created.")).toBeNull();
  });

  it("shows a taken name next to the name field", async () => {
    serve({
      "POST /api/projects": () =>
        errorBody(409, "duplicate", 'project name "Atlas" is taken by project "atlas"', "name", "Atlas"),
    });
    renderProjects("/projects?project=new", member);
    const user = userEvent.setup();

    const form = await editor();
    const name = field(form, /^Name/);
    await user.type(name, "Atlas");
    await user.click(within(form).getByRole("button", { name: "Create" }));

    await waitFor(() => expect(name).toHaveAttribute("aria-invalid", "true"));
    expect(name).toHaveAccessibleDescription(/is taken by project "atlas"/);
  });

  it("announces a taken name in the status line when Enter submitted it from the name field", async () => {
    serve({
      "POST /api/projects": () =>
        errorBody(409, "duplicate", 'project name "Atlas" is taken by project "atlas"', "name", "Atlas"),
    });
    renderProjects("/projects?project=new", member);
    const user = userEvent.setup();

    const form = await editor();
    const name = field(form, /^Name/);
    await user.type(name, "Atlas{Enter}");

    await waitFor(() => expect(name).toHaveAttribute("aria-invalid", "true"));
    expect(name).toHaveFocus();
    expect(within(form).getByRole("status").textContent).toBe(
      'project name "Atlas" is taken by project "atlas"',
    );
  });
});

describe("Unsaved edits", () => {
  /** routes answer both projects, plus extra. */
  function routes(extra: Record<string, Handler> = {}): Record<string, Handler> {
    return {
      "GET /api/projects/2": () => json(200, project()),
      "GET /api/projects/1": () => json(200, unassigned),
      ...extra,
    };
  }

  /** listLink finds a project's link in the list. */
  function listLink(name: RegExp) {
    return within(listCard()).findByRole("link", { name });
  }

  /** dialog finds the discard confirmation. */
  function dialog() {
    return screen.findByRole("alertdialog", { name: "Discard unsaved edits?" });
  }

  /** beforeUnload dispatches a cancelable beforeunload and says whether it was cancelled. */
  function beforeUnload() {
    const before = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(before);
    return before.defaultPrevented;
  }

  it("asks before another project drops unsaved edits, and Cancel or Escape keeps them", async () => {
    const sent = serve(routes());
    const router = renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(await listLink(/Unassigned/));

    const confirm = await dialog();
    expect(confirm).toHaveAccessibleDescription(
      "Your edits to atlas-storefront are not saved. If you leave, they are lost.",
    );
    expect(within(confirm).getByRole("button", { name: "Cancel" })).toHaveFocus();
    expect(router.state.location.search).toBe("?project=2");

    await user.click(within(confirm).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(router.state.location.search).toBe("?project=2");
    expect(field(form, /^Name/)).toHaveValue("atlas-storefront-2");
    expect(screen.getByRole("heading", { name: "atlas-storefront · where to look" })).toHaveFocus();

    await user.click(await listLink(/Unassigned/));
    await dialog();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(router.state.location.search).toBe("?project=2");
    expect(sent.some((s) => s.url === "/api/projects/1")).toBe(false);
  });

  it("drops the edits and opens the other project once the admin confirms", async () => {
    serve(routes());
    const router = renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(await listLink(/Unassigned/));
    await user.click(within(await dialog()).getByRole("button", { name: "Discard edits" }));

    await waitFor(() => expect(router.state.location.search).toBe("?project=1"));
    expect(await screen.findByRole("form", { name: "Unassigned · where to look" })).toBeInTheDocument();
    expect(await listLink(/Unassigned/)).toHaveFocus();
  });

  it("answers a new blocked move that comes before a Cancel has rendered", async () => {
    serve(routes());
    const router = renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(await listLink(/Unassigned/));
    const cancel = within(await dialog()).getByRole("button", { name: "Cancel" });
    await act(async () => {
      fireEvent.click(cancel);
      await router.navigate("/projects?project=1");
    });
    expect(router.state.location.search).toBe("?project=2");

    await user.click(within(await dialog()).getByRole("button", { name: "Discard edits" }));
    await waitFor(() => expect(router.state.location.search).toBe("?project=1"));
  });

  it("answers a blocked move once, at the first of several clicks in the same tick", async () => {
    serve(routes());
    const router = renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(await listLink(/Unassigned/));
    const cancel = within(await dialog()).getByRole("button", { name: "Cancel" });
    act(() => {
      fireEvent.click(cancel);
      fireEvent.click(cancel);
    });
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(router.state.location.search).toBe("?project=2");

    await user.click(await listLink(/Unassigned/));
    const again = await dialog();
    const discard = within(again).getByRole("button", { name: "Discard edits" });
    const cancelAgain = within(again).getByRole("button", { name: "Cancel" });
    // The first answer wins: neither a second Discard nor a Cancel after it
    // answers the blocker again.
    act(() => {
      fireEvent.click(discard);
      fireEvent.click(discard);
      fireEvent.click(cancelAgain);
    });
    await waitFor(() => expect(router.state.location.search).toBe("?project=1"));
    expect(router.state.historyAction).toBe("PUSH");
  });

  it("asks before New project and before another page drop unsaved edits", async () => {
    serve(routes());
    const router = renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^New Relic apps/), "{Enter}pay-api");
    await user.click(within(listCard()).getByRole("button", { name: "New project" }));
    const confirm = await dialog();
    expect(router.state.location.search).toBe("?project=2");
    await user.click(within(confirm).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();

    await act(async () => {
      await router.navigate("/settings");
    });
    expect(await dialog()).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/projects");
  });

  it("asks before Back drops unsaved edits", async () => {
    serve(routes());
    const router = renderProjects("/projects?project=1");
    const user = userEvent.setup();

    await screen.findByRole("form", { name: "Unassigned · where to look" });
    await user.click(await listLink(/atlas-storefront/));
    const form = await screen.findByRole("form", { name: "atlas-storefront · where to look" });
    await user.type(field(form, /^Name/), "-2");
    await act(async () => {
      await router.navigate(-1);
    });
    const confirm = await dialog();
    expect(router.state.location.search).toBe("?project=2");

    await user.click(within(confirm).getByRole("button", { name: "Discard edits" }));
    await waitFor(() => expect(router.state.location.search).toBe("?project=1"));
  });

  it("does not ask for the project's own link, and keeps the text", async () => {
    serve(routes());
    const router = renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(await listLink(/atlas-storefront/));

    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(router.state.location.search).toBe("?project=2");
    expect(field(form, /^Name/)).toHaveValue("atlas-storefront-2");
  });

  it("still asks after a refused save", async () => {
    serve(
      routes({
        "PUT /api/projects/2": () =>
          errorBody(409, "duplicate", 'project name "x" is taken by project "y" (test)', "name", "x"),
      }),
    );
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(field(form, /^Name/)).toHaveAttribute("aria-invalid", "true"));
    await user.click(await listLink(/Unassigned/));

    expect(await dialog()).toBeInTheDocument();
  });

  it("asks before leaving a new project that has typed text", async () => {
    serve(routes());
    const router = renderProjects("/projects?project=new");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "nova");
    await user.click(await listLink(/atlas-storefront/));

    expect(await dialog()).toHaveAccessibleDescription(
      "This project has not been created. If you leave, what you typed is lost.",
    );
    expect(router.state.location.search).toBe("?project=new");
  });

  it("does not ask without edits, for blank lines alone, or once the edits are saved", async () => {
    serve(routes({ "PUT /api/projects/2": () => json(200, project({ name: "atlas-storefront-2" })) }));
    const router = renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^New Relic apps/), "{Enter}");
    await user.click(await listLink(/Unassigned/));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    await waitFor(() => expect(router.state.location.search).toBe("?project=1"));

    await act(async () => {
      await router.navigate("/projects?project=2");
    });
    const again = await screen.findByRole("form", { name: "atlas-storefront · where to look" });
    await user.type(field(again, /^Name/), "-2");
    await user.click(within(again).getByRole("button", { name: "Save" }));
    await within(again).findByText("Saved.");
    await user.click(await listLink(/Unassigned/));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    await waitFor(() => expect(router.state.location.search).toBe("?project=1"));
  });

  it("does not ask in-app while a save is in flight, but a reload still asks", async () => {
    serve(routes({ "PUT /api/projects/2": () => never() }));
    const router = renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.type(field(form, /^Name/), "-2");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    expect(beforeUnload()).toBe(true);
    await user.click(await listLink(/Unassigned/));

    expect(screen.queryByRole("alertdialog")).toBeNull();
    await waitFor(() => expect(router.state.location.search).toBe("?project=1"));
  });

  it("asks the browser before a reload drops unsaved edits", async () => {
    serve(routes());
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    expect(beforeUnload()).toBe(false);
    await user.type(field(form, /^Name/), "-2");
    expect(beforeUnload()).toBe(true);
  });
});

describe("Declared stack", () => {
  /** stackSection waits for the declared stack section of the shown project. */
  function stackSection() {
    return screen.findByRole("region", { name: /^Declared stack · / });
  }

  it("shows the section beside the editor of a project, outside its form", async () => {
    const sent = serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");

    const form = await editor();
    const card = await stackSection();
    expect(card).toHaveAccessibleName("Declared stack · 0 packages");
    expect(card.tagName).toBe("SECTION");
    expect(card).toHaveClass("glass");
    expect(form.contains(card)).toBe(false);
    expect(card.parentElement).toBe(form.parentElement);
    for (const button of within(card).getAllByRole("button")) {
      expect(button).toHaveAttribute("type", "button");
    }
    expect(sent.some((s) => s.url === "/api/projects/2/stack")).toBe(true);
  });

  it("links See findings to the project's CVE page", async () => {
    serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");

    const card = await stackSection();
    expect(within(card).getByRole("link", { name: "See findings" })).toHaveAttribute("href", "/cve/projects/2");
  });

  it("adds a hand entry on Enter in the add row and never saves the project", async () => {
    const sent = serve({
      "GET /api/projects/2": () => json(200, project()),
      "POST /api/projects/2/stack/packages": () =>
        json(201, {
          ...emptyStack,
          package_count: 1,
          packages: [{ id: 5, ecosystem: "npm", name: "react", version: "18.2.0", scanned: true }],
        }),
    });
    renderProjects("/projects?project=2");
    const user = userEvent.setup();

    const form = await editor();
    await user.clear(field(form, /^Name/));
    await user.type(field(form, /^Name/), "renamed");
    const card = await stackSection();
    await user.type(within(card).getByRole("textbox", { name: "Package name" }), "react");
    await user.type(within(card).getByRole("textbox", { name: "Version" }), "18.2.0{Enter}");

    expect(await within(card).findByRole("cell", { name: "react" })).toBeInTheDocument();
    expect(writes(sent)).toEqual([
      {
        method: "POST",
        url: "/api/projects/2/stack/packages",
        body: { ecosystem: "npm", name: "react", version: "18.2.0" },
      },
    ]);
    expect(within(form).queryByText("Saved.")).toBeNull();
    expect(field(form, /^Name/)).toHaveValue("renamed");
  });

  it("is not shown for Unassigned, and its stack is never asked for", async () => {
    const sent = serve({ "GET /api/projects/1": () => json(200, unassigned) });
    renderProjects("/projects?project=1");

    await editor();
    expect(screen.queryByRole("region", { name: /Declared stack/ })).toBeNull();
    expect(screen.queryByText(/Declared stack/)).toBeNull();
    expect(sent.some((s) => s.url.endsWith("/stack"))).toBe(false);
  });

  it("is not shown for a new project", async () => {
    const sent = serve();
    renderProjects("/projects?project=new");

    await editor();
    expect(screen.queryByText(/Declared stack/)).toBeNull();
    expect(sent.some((s) => s.url.endsWith("/stack"))).toBe(false);
  });

  it("cancels dragover and drop anywhere around the editor, uploading nothing", async () => {
    const sent = serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");

    const form = await editor();
    await stackSection();
    const near = new File(["{}"], "package.json");
    expect(fireEvent.dragOver(form, { dataTransfer: { files: [], types: ["Files"] } })).toBe(false);
    expect(fireEvent.drop(form, { dataTransfer: { files: [near], types: ["Files"] } })).toBe(false);
    const table = screen.getByRole("table");
    expect(fireEvent.drop(table, { dataTransfer: { files: [near], types: ["Files"] } })).toBe(false);

    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(writes(sent)).toEqual([]);
  });

  it("leaves a text drag and drop around the editor to the browser", async () => {
    serve({ "GET /api/projects/2": () => json(200, project()) });
    renderProjects("/projects?project=2");

    const form = await editor();
    await stackSection();
    const text = { files: [], types: ["text/plain"] };
    expect(fireEvent.dragOver(form, { dataTransfer: text })).toBe(true);
    expect(fireEvent.drop(form, { dataTransfer: text })).toBe(true);
  });
});

