import { QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { describe, expect, it, vi } from "vitest";
import type { Me, Project, Webhook, WebhooksResponse } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { UserProvider } from "../auth/UserContext";
import { json, mockFetch, never, testMe } from "../test/fetch";
import { Settings } from "./Settings";

/** member is testMe with the member role. */
const member: Me = { ...testMe, role: "member" };

/** A synthetic one-time URL; the token is made up. */
const newURL = "https://ops.example.test/hooks/newrelic/Zm9vYmFyLXRlc3QtdG9rZW4tbm90LXJlYWwtMDAwMTk2";
const rotatedURL = "https://ops.example.test/hooks/azure/dGVzdC1vbmx5LXRva2VuLWZvci1yb3RhdGlvbi1hYmNk";

/** hook builds one source of GET /api/webhooks. */
function hook(over: Partial<Webhook> & Pick<Webhook, "source">): Webhook {
  return { state: "not_set", path_hint: null, last_accepted_at: null, ...over };
}

/** webhooks is the default answer: New Relic not set, Azure set and used. */
function webhooks(over: Partial<WebhooksResponse> = {}): WebhooksResponse {
  return {
    webhooks: [
      hook({ source: "newrelic" }),
      hook({
        source: "azure",
        state: "set",
        path_hint: "/hooks/azure/•••••02fe",
        last_accepted_at: "2026-11-27T02:31:00Z",
      }),
    ],
    display_tz: "Asia/Ho_Chi_Minh",
    ...over,
  };
}

/** unassigned is the built-in project with one recipient. */
const unassigned: Project = {
  id: 1,
  name: "Unassigned",
  builtin: true,
  newrelic_apps: [],
  resource_groups: [],
  repositories: [],
  recipients: ["ops@example.test"],
  created_at: "1970-01-01T00:00:00Z",
  updated_at: "1970-01-01T00:00:00Z",
};

/** A recorded request with its parsed body. */
type Sent = { method: string; url: string; body: unknown };

/** Handler answers one request from its parsed body. */
type Handler = (body: unknown) => Response | Promise<Response>;

/**
 * serve stubs fetch: routes keyed "METHOD /path" answer; GET /api/webhooks
 * and GET /api/projects/1 have defaults; unknown requests answer 404.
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
    if (method === "GET" && url === "/api/webhooks") {
      return json(200, webhooks());
    }
    if (method === "GET" && url === "/api/projects/1") {
      return json(200, unassigned);
    }
    return json(404, { error: { code: "not_found", message: "not found" } });
  });
  return sent;
}

/** errorBody builds an /api error envelope with the optional field and entry. */
function errorBody(status: number, code: string, message: string, field?: string, entry?: string) {
  return json(status, { error: { code, message, field, entry } });
}

/** renderSettings renders the screen for user in a memory router. */
function renderSettings(user: Me = testMe) {
  queryClient.setQueryData(meQueryKey, user);
  const router = createMemoryRouter([{ path: "/settings", element: <Settings /> }], {
    initialEntries: ["/settings"],
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <UserProvider value={{ user, signOut: async () => {} }}>
        <RouterProvider router={router} />
      </UserProvider>
    </QueryClientProvider>,
  );
}

/** The Webhooks panel. */
function hooksPanel() {
  return screen.getByRole("region", { name: /^Webhooks/ });
}

/** The row of a source in the Webhooks panel. */
async function sourceRow(name: string) {
  const panel = hooksPanel();
  const label = await within(panel).findByText(name);
  const li = label.closest("li");
  if (li === null) {
    throw new Error(`no row for ${name}`);
  }
  return li;
}

/** queryCacheText is everything the query cache holds, as text. */
function queryCacheText(): string {
  return JSON.stringify(queryClient.getQueryCache().getAll().map((q) => q.state.data));
}

/** cachedText is everything the query and mutation caches hold, as text. */
function cachedText(): string {
  const queries = queryClient.getQueryCache().getAll().map((q) => q.state.data);
  const mutations = queryClient
    .getMutationCache()
    .getAll()
    .map((m) => [m.state.data, m.state.variables]);
  return JSON.stringify([queries, mutations]);
}

describe("Settings webhooks", () => {
  it("shows each source: not set with Create, or the masked path, last accepted time and Rotate token", async () => {
    serve();
    renderSettings();

    const nr = await sourceRow("New Relic");
    expect(within(nr).getByText("Not set")).toBeInTheDocument();
    expect(within(nr).getByRole("button", { name: "Create New Relic webhook URL" })).toHaveTextContent(
      "Create",
    );

    const az = await sourceRow("Azure Monitor");
    expect(within(az).getByText("Set")).toBeInTheDocument();
    expect(within(az).getByText("/hooks/azure/•••••02fe")).toBeInTheDocument();
    expect(within(az).getByText("27 Nov 2026 09:31")).toBeInTheDocument();
    expect(within(az).getByRole("button", { name: "Rotate Azure Monitor token" })).toHaveTextContent(
      "Rotate token",
    );

    expect(within(hooksPanel()).getByText(/Rotating stops the old URL at once/)).toBeInTheDocument();
  });

  it("says when a set source has accepted nothing yet", async () => {
    serve({
      "GET /api/webhooks": () =>
        json(
          200,
          webhooks({
            webhooks: [
              hook({ source: "newrelic", state: "set", path_hint: "/hooks/newrelic/•••••a91c" }),
              hook({ source: "azure" }),
            ],
          }),
        ),
    });
    renderSettings();

    const nr = await sourceRow("New Relic");
    expect(within(nr).getByText(/nothing accepted yet/)).toBeInTheDocument();
  });

  it("creates a URL with an empty last4, shows it once, copies it, and Done clears it", async () => {
    const user = userEvent.setup();
    const sent = serve({ "POST /api/webhooks/newrelic": () => json(200, { url: newURL }) });
    renderSettings();

    const nr = await sourceRow("New Relic");
    const create = within(nr).getByRole("button", { name: "Create New Relic webhook URL" });
    await user.click(create);

    const dialog = await screen.findByRole("dialog", { name: "New Relic webhook URL" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(within(dialog).getByText(newURL)).toBeInTheDocument();
    // Shown, the URL is still in no cache: it lives only in the panel's state.
    expect(cachedText()).not.toContain("Zm9v");
    expect(queryClient.getMutationCache().getAll()).toHaveLength(0);
    expect(within(dialog).getByText(/shown only once/)).toBeInTheDocument();
    expect(document.title).not.toContain(newURL);
    expect(window.location.href).not.toContain("Zm9v");
    expect(sent.filter((s) => s.method === "POST")).toEqual([
      { method: "POST", url: "/api/webhooks/newrelic", body: { last4: "" } },
    ]);

    await user.click(within(dialog).getByRole("button", { name: "Copy URL" }));
    expect(await navigator.clipboard.readText()).toBe(newURL);
    expect(within(dialog).getByText("Copied.")).toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "Done" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.body.textContent).not.toContain(newURL);
    expect(document.body.innerHTML).not.toContain("Zm9v");
    expect(cachedText()).not.toContain("Zm9v");
    expect(create).toHaveFocus();
  });

  it("drops the URL of an answer that arrives after the panel has gone", async () => {
    const user = userEvent.setup();
    let answer: (res: Response) => void = () => {};
    serve({
      "POST /api/webhooks/newrelic": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    const errors = vi.spyOn(console, "error");
    const view = renderSettings();

    const nr = await sourceRow("New Relic");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));
    view.unmount();
    await act(async () => {
      answer(json(200, { url: newURL }));
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    expect(document.body.innerHTML).not.toContain("Zm9v");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(cachedText()).not.toContain("Zm9v");
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });

  it("shows the URL at once even when the list refetch stalls", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/webhooks": () => {
        gets += 1;
        return gets === 1 ? json(200, webhooks()) : never();
      },
      "POST /api/webhooks/newrelic": () => json(200, { url: newURL }),
    });
    renderSettings();

    const nr = await sourceRow("New Relic");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));

    const dialog = await screen.findByRole("dialog", { name: "New Relic webhook URL" });
    expect(within(dialog).getByText(newURL)).toBeInTheDocument();
    expect(gets).toBe(2);
  });

  it("sends one POST for two clicks in the same tick", async () => {
    const sent = serve({ "POST /api/webhooks/newrelic": () => json(200, { url: newURL }) });
    renderSettings();

    const nr = await sourceRow("New Relic");
    const create = within(nr).getByRole("button", { name: "Create New Relic webhook URL" });
    fireEvent.click(create);
    fireEvent.click(create);

    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);
  });

  it("keeps focus in the dialog and makes the page behind it inert", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/webhooks/newrelic": () => json(200, { url: newURL }) });
    renderSettings();

    const nr = await sourceRow("New Relic");
    const page = nr.closest("body > *");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));

    const dialog = await screen.findByRole("dialog");
    const copy = within(dialog).getByRole("button", { name: "Copy URL" });
    const done = within(dialog).getByRole("button", { name: "Done" });
    expect(copy).toHaveFocus();
    expect(page).toHaveAttribute("inert");
    expect(dialog.closest("[inert]")).toBeNull();

    await user.tab({ shift: true });
    expect(done).toHaveFocus();
    await user.tab();
    expect(copy).toHaveFocus();

    await user.click(within(dialog).getByText(newURL));
    expect(dialog).toHaveFocus();
    await user.tab();
    expect(copy).toHaveFocus();

    await user.click(done);
    expect(page).not.toHaveAttribute("inert");
  });

  it("says when the URL could not be copied", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/webhooks/newrelic": () => json(200, { url: newURL }) });
    renderSettings();
    const writeText = vi
      .spyOn(navigator.clipboard, "writeText")
      .mockRejectedValue(new Error("denied (test)"));

    const nr = await sourceRow("New Relic");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Copy URL" }));

    expect(writeText).toHaveBeenCalledWith(newURL);
    expect(
      await within(dialog).findByText("Could not copy. The URL is selected: copy it with Ctrl+C or Cmd+C."),
    ).toBeInTheDocument();
    expect(within(dialog).queryByText("Copied.")).toBeNull();
    expect(window.getSelection()?.toString()).toBe(newURL);
  });

  it("rotates with the last4 the admin saw and refreshes the masked path", async () => {
    const user = userEvent.setup();
    let gets = 0;
    const sent = serve({
      "GET /api/webhooks": () => {
        gets += 1;
        if (gets === 1) {
          return json(200, webhooks());
        }
        return json(
          200,
          webhooks({
            webhooks: [
              hook({ source: "newrelic" }),
              hook({ source: "azure", state: "set", path_hint: "/hooks/azure/•••••abcd" }),
            ],
          }),
        );
      },
      "POST /api/webhooks/azure": () => json(200, { url: rotatedURL }),
    });
    renderSettings();

    const az = await sourceRow("Azure Monitor");
    await user.click(within(az).getByRole("button", { name: "Rotate Azure Monitor token" }));

    const dialog = await screen.findByRole("dialog", { name: "New Azure Monitor webhook URL" });
    expect(within(dialog).getByText(rotatedURL)).toBeInTheDocument();
    expect(within(dialog).getByText(/old URL has stopped working/)).toBeInTheDocument();
    expect(sent.filter((s) => s.method === "POST")).toEqual([
      { method: "POST", url: "/api/webhooks/azure", body: { last4: "02fe" } },
    ]);
    expect(await within(hooksPanel()).findByText("/hooks/azure/•••••abcd")).toBeInTheDocument();
    expect(queryCacheText()).not.toContain("dGVzdC1v");

    await user.click(within(dialog).getByRole("button", { name: "Done" }));
    expect(document.body.textContent).not.toContain(rotatedURL);
    await waitFor(() => expect(queryClient.getMutationCache().getAll()).toHaveLength(0));
    expect(cachedText()).not.toContain("dGVzdC1v");
  });

  it("says a 409 means already rotated, refreshes the list and shows no URL", async () => {
    const user = userEvent.setup();
    let gets = 0;
    const sent = serve({
      "GET /api/webhooks": () => {
        gets += 1;
        return json(200, webhooks());
      },
      "POST /api/webhooks/azure": () =>
        errorBody(409, "duplicate", "this webhook URL was already rotated; reload to see the current one"),
    });
    renderSettings();

    const az = await sourceRow("Azure Monitor");
    await user.click(within(az).getByRole("button", { name: "Rotate Azure Monitor token" }));

    const alert = await within(hooksPanel()).findByRole("alert");
    expect(alert).toHaveTextContent(
      "Azure Monitor changed since the list loaded, so nothing was done. The list now shows its current state.",
    );
    expect(alert).not.toHaveTextContent(/someone else/);
    await waitFor(() => expect(gets).toBe(2));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);
  });

  it("shows any other refusal and keeps the list", async () => {
    const user = userEvent.setup();
    serve({
      "POST /api/webhooks/newrelic": () => errorBody(400, "bad_request", "something is wrong (test)"),
    });
    renderSettings();

    const nr = await sourceRow("New Relic");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));

    const alert = await within(hooksPanel()).findByRole("alert");
    expect(alert).toHaveTextContent(/^Could not create the New Relic URL: something is wrong \(test\)$/);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("says a rotate that got no answer may have stopped the old URL, and refreshes the list", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/webhooks": () => {
        gets += 1;
        return json(200, webhooks());
      },
      "POST /api/webhooks/azure": () => {
        throw new TypeError("network down (test)");
      },
    });
    renderSettings();

    const az = await sourceRow("Azure Monitor");
    await user.click(within(az).getByRole("button", { name: "Rotate Azure Monitor token" }));

    expect(await within(hooksPanel()).findByRole("alert")).toHaveTextContent(
      "Could not rotate the Azure Monitor URL: The server could not be reached. If its masked path has changed, the old URL has stopped working: rotate again to get a new one.",
    );
    await waitFor(() => expect(gets).toBe(2));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("says a create that got no answer may have set a token", async () => {
    const user = userEvent.setup();
    serve({
      "POST /api/webhooks/newrelic": () => {
        throw new TypeError("network down (test)");
      },
    });
    renderSettings();

    const nr = await sourceRow("New Relic");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));

    expect(await within(hooksPanel()).findByRole("alert")).toHaveTextContent(
      "Could not create the New Relic URL: The server could not be reached. If it now shows as set, rotate its token to get a URL.",
    );
  });

  it("says a rotate answered by a 504 may have stopped the old URL, and refreshes the list", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/webhooks": () => {
        gets += 1;
        if (gets === 1) {
          return json(200, webhooks());
        }
        return json(
          200,
          webhooks({
            webhooks: [
              hook({ source: "newrelic" }),
              hook({ source: "azure", state: "set", path_hint: "/hooks/azure/•••••abcd" }),
            ],
          }),
        );
      },
      "POST /api/webhooks/azure": () =>
        new Response("<html>Gateway Timeout</html>", {
          status: 504,
          headers: { "Content-Type": "text/html" },
        }),
    });
    renderSettings();

    const az = await sourceRow("Azure Monitor");
    await user.click(within(az).getByRole("button", { name: "Rotate Azure Monitor token" }));

    expect(await within(hooksPanel()).findByRole("alert")).toHaveTextContent(
      "Could not rotate the Azure Monitor URL: HTTP 504. If its masked path has changed, the old URL has stopped working: rotate again to get a new one.",
    );
    expect(await within(hooksPanel()).findByText("/hooks/azure/•••••abcd")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("keeps the row buttons disabled until the list refetch after a rotate lands", async () => {
    const user = userEvent.setup();
    let gets = 0;
    let land: (res: Response) => void = () => {};
    const sent = serve({
      "GET /api/webhooks": () => {
        gets += 1;
        if (gets === 1) {
          return json(200, webhooks());
        }
        return new Promise<Response>((resolve) => {
          land = resolve;
        });
      },
      "POST /api/webhooks/azure": () => json(200, { url: rotatedURL }),
    });
    renderSettings();

    const az = await sourceRow("Azure Monitor");
    const rotate = within(az).getByRole("button", { name: "Rotate Azure Monitor token" });
    await user.click(rotate);
    const dialog = await screen.findByRole("dialog", { name: "New Azure Monitor webhook URL" });
    await user.click(within(dialog).getByRole("button", { name: "Done" }));

    // The list still shows the old masked path: a rotate now would send a
    // stale last4 and be refused, so the buttons wait for the refetch.
    expect(gets).toBe(2);
    expect(rotate).toBeDisabled();
    fireEvent.click(rotate);
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);

    await act(async () => {
      land(
        json(
          200,
          webhooks({
            webhooks: [
              hook({ source: "newrelic" }),
              hook({ source: "azure", state: "set", path_hint: "/hooks/azure/•••••abcd" }),
            ],
          }),
        ),
      );
    });
    expect(await within(hooksPanel()).findByText("/hooks/azure/•••••abcd")).toBeInTheDocument();
    expect(rotate).toBeEnabled();
    expect(rotate).toHaveFocus();
  });

  it("leaves focus where the admin moved it while the list refetch after Done was in flight", async () => {
    const user = userEvent.setup();
    let gets = 0;
    let land: (res: Response) => void = () => {};
    const sent = serve({
      "GET /api/webhooks": () => {
        gets += 1;
        if (gets === 1) {
          return json(200, webhooks());
        }
        return new Promise<Response>((resolve) => {
          land = resolve;
        });
      },
      "POST /api/webhooks/azure": () => json(200, { url: rotatedURL }),
    });
    renderSettings();

    const az = await sourceRow("Azure Monitor");
    const rotate = within(az).getByRole("button", { name: "Rotate Azure Monitor token" });
    await user.click(rotate);
    const dialog = await screen.findByRole("dialog", { name: "New Azure Monitor webhook URL" });
    await user.click(within(dialog).getByRole("button", { name: "Done" }));
    expect(gets).toBe(2);

    const field = await screen.findByLabelText("Recipients for the Unassigned project");
    await user.click(field);
    expect(field).toHaveFocus();

    await act(async () => {
      land(
        json(
          200,
          webhooks({
            webhooks: [
              hook({ source: "newrelic" }),
              hook({ source: "azure", state: "set", path_hint: "/hooks/azure/•••••abcd" }),
            ],
          }),
        ),
      );
    });
    expect(await within(hooksPanel()).findByText("/hooks/azure/•••••abcd")).toBeInTheDocument();
    expect(rotate).toBeEnabled();
    expect(field).toHaveFocus();
    expect(rotate).not.toHaveFocus();

    // A key press now goes to the field, not to Rotate token.
    await user.keyboard("{Enter}");
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);
  });

  it("disables every action while a create or rotate is in flight", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/webhooks/newrelic": () => never() });
    renderSettings();

    const nr = await sourceRow("New Relic");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));

    for (const button of within(hooksPanel()).getAllByRole("button")) {
      expect(button).toBeDisabled();
    }
  });

  it("shows a load error with Retry", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/webhooks": () => {
        gets += 1;
        return gets <= 2 ? errorBody(500, "internal", "down (test)") : json(200, webhooks());
      },
    });
    renderSettings();

    const panel = hooksPanel();
    // A 5xx is retried once, a second later, before the error shows.
    expect(await within(panel).findByText("down (test)", {}, { timeout: 4000 })).toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: "Retry" }));
    expect(await sourceRow("Azure Monitor")).toBeInTheDocument();
  });
});

describe("Settings Unassigned recipients", () => {
  /** The recipients form. */
  async function recipientsForm() {
    return screen.findByRole("form", { name: /Notifications/ });
  }

  it("loads the Unassigned project's recipients, one per line, noting allowlisted emails only", async () => {
    serve({
      "GET /api/projects/1": () => json(200, { ...unassigned, recipients: ["a@example.test", "b@example.test"] }),
    });
    renderSettings();

    const form = await recipientsForm();
    const field = within(form).getByLabelText("Recipients for the Unassigned project");
    await waitFor(() => expect(field).toHaveValue("a@example.test\nb@example.test"));
    expect(field).toHaveAccessibleDescription(/Allowlisted emails only/);
  });

  it("saves the recipients of project 1 and shows what the server stored", async () => {
    const user = userEvent.setup();
    const sent = serve({
      "PUT /api/projects/1/recipients": () =>
        json(200, { ...unassigned, recipients: ["ops@example.test", "khoa@example.test"] }),
    });
    renderSettings();

    const form = await recipientsForm();
    const field = within(form).getByLabelText("Recipients for the Unassigned project");
    await waitFor(() => expect(field).toHaveValue("ops@example.test"));
    await user.clear(field);
    await user.type(field, " ops@example.test {Enter}{Enter}Khoa@Example.test");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    expect(sent.filter((s) => s.method !== "GET")).toEqual([
      {
        method: "PUT",
        url: "/api/projects/1/recipients",
        body: { recipients: ["ops@example.test", "Khoa@Example.test"] },
      },
    ]);
    expect(field).toHaveValue("ops@example.test\nkhoa@example.test");
  });

  it("starts the form from a fresh answer, not from a cached one", async () => {
    // The cache misses a recipient another admin has added since.
    queryClient.setQueryData(["projects", "project", 1], unassigned);
    let answer: (res: Response) => void = () => {};
    serve({
      "GET /api/projects/1": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    renderSettings();

    expect(await screen.findByText("Loading the recipients…")).toBeInTheDocument();
    expect(screen.queryByLabelText("Recipients for the Unassigned project")).toBeNull();
    answer(json(200, { ...unassigned, recipients: ["ops@example.test", "sre@example.test"] }));
    const form = await recipientsForm();
    expect(within(form).getByLabelText("Recipients for the Unassigned project")).toHaveValue(
      "ops@example.test\nsre@example.test",
    );
  });

  it("shows a load error, not cached recipients, when the fetch fails", async () => {
    queryClient.setQueryData(["projects", "project", 1], unassigned);
    serve({ "GET /api/projects/1": () => errorBody(500, "internal", "down (test)") });
    renderSettings();

    // A 5xx is retried once, a second later, before the error shows.
    expect(await screen.findByText("down (test)", {}, { timeout: 4000 })).toBeInTheDocument();
    expect(screen.queryByLabelText("Recipients for the Unassigned project")).toBeNull();
  });

  it("makes the field read-only while a save is in flight, so nothing typed is replaced", async () => {
    const user = userEvent.setup();
    let answer: (res: Response) => void = () => {};
    serve({
      "PUT /api/projects/1/recipients": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    renderSettings();

    const form = await recipientsForm();
    const field = within(form).getByLabelText("Recipients for the Unassigned project");
    await waitFor(() => expect(field).toHaveValue("ops@example.test"));
    await user.type(field, "{Enter}b@example.test");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(field).toHaveAttribute("readonly"));
    await user.type(field, "{Enter}typed@example.test");
    expect(field).toHaveValue("ops@example.test\nb@example.test");

    answer(json(200, { ...unassigned, recipients: ["ops@example.test", "b@example.test"] }));
    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    expect(field).not.toHaveAttribute("readonly");
  });

  it("clears the field's error and the status when the field is edited", async () => {
    const user = userEvent.setup();
    serve({
      "PUT /api/projects/1/recipients": () =>
        errorBody(400, "bad_request", "x@other.test is not allowlisted (test)", "recipients", "x@other.test"),
    });
    renderSettings();

    const form = await recipientsForm();
    const field = within(form).getByLabelText("Recipients for the Unassigned project");
    await waitFor(() => expect(field).toHaveValue("ops@example.test"));
    await user.click(within(form).getByRole("button", { name: "Save" }));
    expect(await within(form).findByText("No changes to save.")).toBeInTheDocument();
    await user.type(field, "{Enter}x@other.test");
    expect(within(form).queryByText("No changes to save.")).toBeNull();

    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(field).toHaveAttribute("aria-invalid", "true"));
    await user.type(field, "y");
    expect(field).not.toHaveAttribute("aria-invalid");
    expect(within(form).queryByText(/is not allowlisted/)).toBeNull();
  });

  it("says there is nothing to save when nothing changed", async () => {
    const user = userEvent.setup();
    const sent = serve();
    renderSettings();

    const form = await recipientsForm();
    await waitFor(() =>
      expect(within(form).getByLabelText("Recipients for the Unassigned project")).toHaveValue(
        "ops@example.test",
      ),
    );
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(await within(form).findByText("No changes to save.")).toBeInTheDocument();
    expect(sent.filter((s) => s.method !== "GET")).toHaveLength(0);
  });

  it("shows a refused recipient next to the field", async () => {
    const user = userEvent.setup();
    serve({
      "PUT /api/projects/1/recipients": () =>
        errorBody(
          400,
          "bad_request",
          "stranger@elsewhere.test is not allowlisted",
          "recipients",
          "stranger@elsewhere.test",
        ),
    });
    renderSettings();

    const form = await recipientsForm();
    const field = within(form).getByLabelText("Recipients for the Unassigned project");
    await waitFor(() => expect(field).toHaveValue("ops@example.test"));
    await user.type(field, "{Enter}stranger@elsewhere.test");
    // What the field says when it takes focus is what a screen reader reads.
    const atFocus: (string | null)[] = [];
    field.addEventListener("focus", () => atFocus.push(field.getAttribute("aria-invalid")));
    await user.click(within(form).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(field).toHaveAttribute("aria-invalid", "true"));
    expect(field).toHaveAccessibleDescription(/stranger@elsewhere.test is not allowlisted/);
    expect(field).toHaveFocus();
    expect(atFocus).toEqual(["true"]);
    expect(field).toHaveValue("ops@example.test\nstranger@elsewhere.test");
  });

  it("shows an error that names no field above the field", async () => {
    const user = userEvent.setup();
    serve({
      "PUT /api/projects/1/recipients": () => errorBody(500, "internal", "storage failed (test)"),
    });
    renderSettings();

    const form = await recipientsForm();
    const field = within(form).getByLabelText("Recipients for the Unassigned project");
    await waitFor(() => expect(field).toHaveValue("ops@example.test"));
    await user.type(field, "{Enter}b@example.test");
    await user.click(within(form).getByRole("button", { name: "Save" }));

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Could not save: storage failed (test)",
    );
  });
});

describe("Settings for a member", () => {
  it("shows no Webhooks or Unassigned recipients panel and asks for neither", async () => {
    const sent = serve();
    renderSettings(member);

    expect(await screen.findByText(/set by admins/)).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /^Webhooks/ })).toBeNull();
    expect(screen.queryByLabelText("Recipients for the Unassigned project")).toBeNull();
    expect(sent).toHaveLength(0);
  });
});
