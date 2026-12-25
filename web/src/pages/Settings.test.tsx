import { QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  ApiKey,
  ApiKeysResponse,
  ChannelsResponse,
  ConnectionsResponse,
  McpConnection,
  Me,
  Project,
  ServerConfigResponse,
  Webhook,
  WebhooksResponse,
} from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { UserProvider } from "../auth/UserContext";
import { resetMissed } from "../settings/missedWebhooks";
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

/** notificationChannels is the default answer of GET /api/notifications/channels. */
const notificationChannels: ChannelsResponse = {
  channels: [
    {
      channel: "email",
      configured: true,
      target: "smtp.example.com:587 · ops@example.com",
      state: "working",
      failed_attempts: 0,
      last_at: "2026-11-27T02:31:00Z",
      pending: false,
    },
    {
      channel: "chat",
      configured: false,
      target: null,
      state: "not_configured",
      failed_attempts: 0,
      last_at: null,
      pending: false,
    },
  ],
  display_tz: "Asia/Ho_Chi_Minh",
};

/** serverConfig is the default answer of GET /api/settings/server. */
const serverConfig: ServerConfigResponse = {
  allowed_people: 18,
  allowed_domains: [],
  admins: ["ada.lovelace@example.com"],
  investigator: { mode: "cli", cli_version: "2.1.326" },
  model: "claude-opus-5-5",
  budget: { tokens: 200000, turns: 30, minutes: 10 },
  concurrency: { running: 2, waiting: 20 },
  company_mcp: { token_set: true, allowed_tools: 4 },
  zero_wire: { enabled: true, last_fetched_at: null },
  display_tz: "Asia/Ho_Chi_Minh",
};

/** connection builds one item of GET /api/connections. */
function connection(over: Partial<McpConnection> & Pick<McpConnection, "id">): McpConnection {
  return {
    app: "Claude Code",
    redirect_host: "127.0.0.1:53172",
    loopback: true,
    email: "ada.lovelace@example.com",
    created_at: "2026-11-20T02:00:00Z",
    last_used_at: "2026-11-27T02:34:00Z",
    expires_at: "2026-12-20T02:00:00Z",
    ...over,
  };
}

/** connections is the default answer of GET /api/connections: one local app and one web app. */
function connections(over: Partial<ConnectionsResponse> = {}): ConnectionsResponse {
  return {
    connections: [
      connection({ id: 7 }),
      connection({
        id: 8,
        app: "claude.ai",
        redirect_host: "claude.ai",
        loopback: false,
        email: "grace.hopper@example.com",
        created_at: "2026-11-22T03:00:00Z",
        last_used_at: null,
        expires_at: "2026-12-22T03:00:00Z",
      }),
    ],
    display_tz: "Asia/Ho_Chi_Minh",
    ...over,
  };
}

/** apiKey builds one item of GET /api/keys. */
function apiKey(over: Partial<ApiKey> & Pick<ApiKey, "id">): ApiKey {
  return {
    name: "ci-docs-sync",
    owner: "ada.lovelace@example.com",
    prefix: "oc_c19d",
    scope: "docs:read",
    created_at: "2026-11-01T03:00:00Z",
    last_used_at: "2026-11-24T03:00:00Z",
    expires_at: "2027-01-31T03:00:00Z",
    ...over,
  };
}

/** apiKeys is the default answer of GET /api/keys: one used key and one never used. */
function apiKeys(over: Partial<ApiKeysResponse> = {}): ApiKeysResponse {
  return {
    keys: [
      apiKey({ id: 3 }),
      apiKey({
        id: 4,
        name: "notebook-search",
        owner: "grace.hopper@example.com",
        prefix: "oc_88e2",
        last_used_at: null,
        expires_at: "2027-02-27T03:00:00Z",
      }),
    ],
    display_tz: "Asia/Ho_Chi_Minh",
    ...over,
  };
}

/** A synthetic one-time API key: "oc_" and 43 made-up characters. */
const newKey = "oc_c3ludGhldGljLXRlc3Qtb25seS1rZXktbm90LXJlYWw";
/** newKeySecret is the part of newKey after its displayed prefix. */
const newKeySecret = newKey.slice(7);

/** A recorded request with its parsed body. */
type Sent = { method: string; url: string; body: unknown };

/** Handler answers one request from its parsed body; init carries its headers. */
type Handler = (body: unknown, init: RequestInit) => Response | Promise<Response>;

/** csrfOf is the X-CSRF-Token header a request was sent with, or null. */
function csrfOf(init: RequestInit): string | null {
  return new Headers(init.headers).get("X-CSRF-Token");
}

/**
 * serve stubs fetch: routes keyed "METHOD /path" answer; GET /api/webhooks,
 * GET /api/projects/1, GET /api/connections, GET /api/keys,
 * GET /api/notifications/channels and GET /api/settings/server have
 * defaults; unknown requests answer 404.
 */
function serve(routes: Record<string, Handler> = {}) {
  const sent: Sent[] = [];
  mockFetch((url, init) => {
    const method = (init.method ?? "GET").toUpperCase();
    const body = typeof init.body === "string" ? (JSON.parse(init.body) as unknown) : undefined;
    sent.push({ method, url, body });
    const route = routes[`${method} ${url}`];
    if (route) {
      return route(body, init);
    }
    if (method === "GET" && url === "/api/connections") {
      return json(200, connections());
    }
    if (method === "GET" && url === "/api/keys") {
      return json(200, apiKeys());
    }
    if (method === "GET" && url === "/api/webhooks") {
      return json(200, webhooks());
    }
    if (method === "GET" && url === "/api/projects/1") {
      return json(200, unassigned);
    }
    if (method === "GET" && url === "/api/settings/server") {
      return json(200, serverConfig);
    }
    if (method === "GET" && url === "/api/notifications/channels") {
      return json(200, notificationChannels);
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

/**
 * enabledButton is the named button of the Webhooks panel once it is enabled:
 * a panel left with a request in flight refetches the list when it settles.
 */
async function enabledButton(name: string) {
  await waitFor(() => expect(within(hooksPanel()).getByRole("button", { name })).toBeEnabled());
  return within(hooksPanel()).getByRole("button", { name });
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
  afterEach(() => {
    resetMissed();
  });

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

  it("drops the URL of a create answered after the panel has gone, says so on return, and the next create clears the note", async () => {
    const user = userEvent.setup();
    let answer: (res: Response) => void = () => {};
    let posts = 0;
    serve({
      "POST /api/webhooks/newrelic": () => {
        posts += 1;
        if (posts === 1) {
          return new Promise<Response>((resolve) => {
            answer = resolve;
          });
        }
        return json(200, { url: newURL });
      },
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

    renderSettings();
    expect(await within(hooksPanel()).findByRole("alert")).toHaveTextContent(
      "The New Relic webhook URL was created after you left Settings, so it was not shown. Rotate its token to get a URL.",
    );
    expect(document.body.innerHTML).not.toContain("Zm9v");

    await user.click(await enabledButton("Create New Relic webhook URL"));
    expect(within(hooksPanel()).queryByText(/after you left Settings/)).toBeNull();
    const dialog = await screen.findByRole("dialog", { name: "New Relic webhook URL" });
    expect(within(dialog).getByText(newURL)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Done" }));
  });

  it("says at once, in a panel reopened before the answer, that a rotate after leaving stopped the old URL", async () => {
    const user = userEvent.setup();
    let answer: (res: Response) => void = () => {};
    let posts = 0;
    serve({
      "POST /api/webhooks/azure": () => {
        posts += 1;
        if (posts === 1) {
          return new Promise<Response>((resolve) => {
            answer = resolve;
          });
        }
        return json(200, { url: rotatedURL });
      },
    });
    const view = renderSettings();

    const az = await sourceRow("Azure Monitor");
    await user.click(within(az).getByRole("button", { name: "Rotate Azure Monitor token" }));
    view.unmount();
    renderSettings();
    await sourceRow("Azure Monitor");
    await act(async () => {
      answer(json(200, { url: rotatedURL }));
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    expect(await within(hooksPanel()).findByRole("alert")).toHaveTextContent(
      "The Azure Monitor token was rotated after you left Settings, so the new URL was not shown and the old URL has stopped working. Rotate its token again to get a URL.",
    );
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.body.innerHTML).not.toContain("dGVzdC1v");

    await user.click(await enabledButton("Rotate Azure Monitor token"));
    expect(within(hooksPanel()).queryByText(/after you left Settings/)).toBeNull();
    const dialog = await screen.findByRole("dialog", { name: "New Azure Monitor webhook URL" });
    expect(within(dialog).getByText(rotatedURL)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Done" }));
  });

  it("says on return why a create that failed after leaving may have set a token", async () => {
    const user = userEvent.setup();
    let fail: (err: unknown) => void = () => {};
    let posts = 0;
    serve({
      "POST /api/webhooks/newrelic": () => {
        posts += 1;
        if (posts === 1) {
          return new Promise<Response>((_resolve, reject) => {
            fail = reject;
          });
        }
        return json(200, { url: newURL });
      },
    });
    const view = renderSettings();

    const nr = await sourceRow("New Relic");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));
    view.unmount();
    await act(async () => {
      fail(new TypeError("network down (test)"));
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    renderSettings();
    expect(await within(hooksPanel()).findByRole("alert")).toHaveTextContent(
      "After you left Settings: Could not create the New Relic URL: The server could not be reached. If it now shows as set, rotate its token to get a URL.",
    );

    await user.click(await enabledButton("Create New Relic webhook URL"));
    expect(within(hooksPanel()).queryByText(/after you left Settings/i)).toBeNull();
    const dialog = await screen.findByRole("dialog", { name: "New Relic webhook URL" });
    expect(within(dialog).getByText(newURL)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Done" }));
  });

  it("keeps one source's note through another source's create, and Dismiss removes it", async () => {
    const user = userEvent.setup();
    let answer: (res: Response) => void = () => {};
    serve({
      "POST /api/webhooks/azure": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
      "POST /api/webhooks/newrelic": () => json(200, { url: newURL }),
    });
    const view = renderSettings();

    const az = await sourceRow("Azure Monitor");
    await user.click(within(az).getByRole("button", { name: "Rotate Azure Monitor token" }));
    view.unmount();
    await act(async () => {
      answer(json(200, { url: rotatedURL }));
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    renderSettings();
    const azureNote =
      "The Azure Monitor token was rotated after you left Settings, so the new URL was not shown and the old URL has stopped working. Rotate its token again to get a URL.";
    expect(await within(hooksPanel()).findByRole("alert")).toHaveTextContent(azureNote);

    await user.click(await enabledButton("Create New Relic webhook URL"));
    const dialog = await screen.findByRole("dialog", { name: "New Relic webhook URL" });
    await user.click(within(dialog).getByRole("button", { name: "Done" }));
    expect(within(hooksPanel()).getByRole("alert")).toHaveTextContent(azureNote);

    await user.click(within(hooksPanel()).getByRole("button", { name: "Dismiss the Azure Monitor note" }));
    expect(within(hooksPanel()).queryByRole("alert")).toBeNull();
    expect(within(hooksPanel()).getByRole("heading", { name: "Webhooks" })).toHaveFocus();
  });

  it("shows a note only to the admin who started the request", async () => {
    const user = userEvent.setup();
    let answer: (res: Response) => void = () => {};
    serve({
      "POST /api/webhooks/newrelic": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    const view = renderSettings();

    const nr = await sourceRow("New Relic");
    await user.click(within(nr).getByRole("button", { name: "Create New Relic webhook URL" }));
    view.unmount();
    await act(async () => {
      answer(json(200, { url: newURL }));
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    const grace = renderSettings({ ...testMe, email: "grace.hopper@example.com", name: "Grace Hopper" });
    await sourceRow("New Relic");
    expect(within(hooksPanel()).queryByText(/after you left Settings/)).toBeNull();
    grace.unmount();

    renderSettings();
    expect(await within(hooksPanel()).findByRole("alert")).toHaveTextContent(
      "The New Relic webhook URL was created after you left Settings, so it was not shown. Rotate its token to get a URL.",
    );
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
    expect(within(form).getByRole("status")).toBeEmptyDOMElement();
    expect(field).toHaveValue("ops@example.test\nstranger@elsewhere.test");
  });

  it("announces a refused recipient in the status line when the field already has focus", async () => {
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
    await user.type(field, "{Enter}x@other.test");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await user.click(field);
    await act(async () => {
      answer(errorBody(400, "bad_request", "x@other.test is not allowlisted (test)", "recipients", "x@other.test"));
    });

    await waitFor(() => expect(field).toHaveAttribute("aria-invalid", "true"));
    expect(field).toHaveFocus();
    expect(within(form).getByRole("status").textContent).toBe("x@other.test is not allowlisted (test)");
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
  it("shows their own connections and keys, the channels and the server configuration, no Webhooks, Send test or Unassigned recipients, and asks for none of them", async () => {
    const sent = serve();
    renderSettings(member);

    expect(await screen.findByRole("heading", { name: "Your MCP connections" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Your API keys" })).toBeInTheDocument();
    expect(screen.queryByText(/set by admins/)).toBeNull();
    expect(screen.queryByRole("region", { name: /^Webhooks/ })).toBeNull();
    const notifications = screen.getByRole("region", { name: "Notifications" });
    expect(await within(notifications).findByText("Email (SMTP)")).toBeInTheDocument();
    expect(within(notifications).getByText("Working")).toBeInTheDocument();
    expect(within(notifications).getByText("Not configured")).toBeInTheDocument();
    expect(within(notifications).queryByRole("button")).toBeNull();
    expect(screen.queryByLabelText("Recipients for the Unassigned project")).toBeNull();
    await waitFor(() =>
      expect(sent.map((s) => `${s.method} ${s.url}`).sort()).toEqual([
        "GET /api/connections",
        "GET /api/keys",
        "GET /api/notifications/channels",
        "GET /api/settings/server",
      ]),
    );
  });

  it("shows the read-only server configuration", async () => {
    serve();
    renderSettings(member);

    const server = screen.getByRole("region", { name: "Server configuration" });
    expect(within(server).getByText("Set in env · restart to change")).toBeInTheDocument();
    expect(await within(server).findByText("18")).toBeInTheDocument();
    expect(within(server).getByText("ada.lovelace@example.com")).toBeInTheDocument();
    expect(within(server).getByText("cli · claude -p, Claude Code 2.1.326")).toBeInTheDocument();
    expect(within(server).getByText("On · not fetched yet")).toBeInTheDocument();
    expect(within(server).queryByRole("button")).toBeNull();
  });
});

describe("Settings while the server configuration has not answered", () => {
  it("shows the other panels without waiting for it", async () => {
    serve({ "GET /api/settings/server": () => never() });
    renderSettings(member);

    const server = screen.getByRole("region", { name: "Server configuration" });
    expect(within(server).getByText("Loading the server configuration…")).toBeInTheDocument();
    expect(await connectionRow("Claude Code")).toBeInTheDocument();
    const notifications = screen.getByRole("region", { name: "Notifications" });
    expect(await within(notifications).findByText("Email (SMTP)")).toBeInTheDocument();
    expect(within(server).getByText("Loading the server configuration…")).toBeInTheDocument();
  });
});

describe("Settings server configuration for an admin", () => {
  it("shows the same read-only panel, last", async () => {
    serve();
    renderSettings();

    const server = screen.getByRole("region", { name: "Server configuration" });
    expect(await within(server).findByText("18")).toBeInTheDocument();
    expect(within(server).queryByRole("button")).toBeNull();
    const regions = screen.getAllByRole("region");
    expect(regions[regions.length - 1]).toBe(server);
  });
});

describe("Settings notifications for an admin", () => {
  it("shows the channels with Send test on the configured one and the recipients in the same panel", async () => {
    serve();
    renderSettings();

    const notifications = screen.getByRole("region", { name: "Notifications" });
    expect(
      await within(notifications).findByRole("button", { name: "Send test to Email (SMTP)" }),
    ).toBeInTheDocument();
    expect(within(notifications).queryByRole("button", { name: "Send test to Google Chat" })).toBeNull();
    expect(
      await within(notifications).findByLabelText("Recipients for the Unassigned project"),
    ).toHaveValue("ops@example.test");
  });
});

/** The MCP connections panel. */
function connectionsPanel() {
  return screen.getByRole("region", { name: /MCP connections/ });
}

/** The table row that holds text in the MCP connections panel. */
async function connectionRow(text: string) {
  const cell = await within(connectionsPanel()).findByText(text);
  const tr = cell.closest("tr");
  if (tr === null) {
    throw new Error(`no row for ${text}`);
  }
  return tr;
}

describe("Settings MCP connections", () => {
  it("titles the panel for an admin and shows each connection's app, host, person and times in DISPLAY_TZ", async () => {
    serve();
    renderSettings();

    expect(
      await screen.findByRole("heading", { name: "MCP connections · everyone" }),
    ).toBeInTheDocument();
    const local = await connectionRow("Claude Code");
    expect(within(local).getByText("127.0.0.1:53172")).toBeInTheDocument();
    expect(local).toHaveTextContent("127.0.0.1:53172 (local app)");
    expect(within(local).getByText("ada.lovelace@example.com")).toBeInTheDocument();
    expect(within(local).getByText("20 Nov 2026 09:00")).toBeInTheDocument();
    expect(within(local).getByText("27 Nov 2026 09:34")).toBeInTheDocument();
    expect(within(local).getByText("20 Dec 2026 09:00")).toBeInTheDocument();
    expect(
      within(local).getByRole("button", { name: "Revoke Claude Code for ada.lovelace@example.com" }),
    ).toHaveAccessibleDescription("127.0.0.1:53172 20 Nov 2026 09:00");

    const web = await connectionRow("grace.hopper@example.com");
    expect(web).not.toHaveTextContent("(local app)");
    expect(within(web).getByText("grace.hopper@example.com")).toBeInTheDocument();
    expect(within(web).getByText("never used")).toBeInTheDocument();
    expect(within(web).getByText("22 Dec 2026 10:00")).toBeInTheDocument();
  });

  it("titles the panel for a member", async () => {
    serve({
      "GET /api/connections": () =>
        json(200, connections({ connections: [connection({ id: 7 })] })),
    });
    renderSettings(member);

    expect(await screen.findByRole("heading", { name: "Your MCP connections" })).toBeInTheDocument();
    expect(await connectionRow("Claude Code")).toBeInTheDocument();
  });

  it("says when there is no live connection", async () => {
    serve({ "GET /api/connections": () => json(200, connections({ connections: [] })) });
    renderSettings(member);

    expect(await within(connectionsPanel()).findByText("No live connections")).toBeInTheDocument();
  });

  it("names an app that gave no name, and still labels its Revoke button", async () => {
    serve({
      "GET /api/connections": () =>
        json(
          200,
          connections({
            connections: [
              connection({ id: 9, app: "", redirect_host: "app.example.test", loopback: false }),
            ],
          }),
        ),
    });
    renderSettings();

    const row = await connectionRow("The app gave no name");
    expect(
      within(row).getByRole("button", {
        name: "Revoke the unnamed app at app.example.test for ada.lovelace@example.com",
      }),
    ).toBeInTheDocument();
  });

  it("renders an app's name as text", async () => {
    serve({
      "GET /api/connections": () =>
        json(200, connections({ connections: [connection({ id: 7, app: "<b>Bold</b> app" })] })),
    });
    renderSettings();

    const row = await connectionRow("<b>Bold</b> app");
    expect(row.querySelector("b")).toBeNull();
    expect(
      within(row).getByRole("button", {
        name: "Revoke <b>Bold</b> app for ada.lovelace@example.com",
      }),
    ).toBeInTheDocument();
  });

  it("asks before revoking, naming the app and the person, and Cancel sends nothing", async () => {
    const user = userEvent.setup();
    const sent = serve();
    renderSettings();

    const row = await connectionRow("Claude Code");
    const revoke = within(row).getByRole("button", {
      name: "Revoke Claude Code for ada.lovelace@example.com",
    });
    await user.click(revoke);

    const dialog = await screen.findByRole("alertdialog", {
      name: "Revoke Claude Code for ada.lovelace@example.com?",
    });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(dialog).toHaveAccessibleDescription(/loses access at once/);
    const cancel = within(dialog).getByRole("button", { name: "Cancel" });
    expect(cancel).toHaveFocus();
    expect(row.closest("body > *")).toHaveAttribute("inert");

    await user.click(cancel);
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(revoke).toHaveFocus();
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(0);
  });

  it("closes the confirmation with Escape", async () => {
    const user = userEvent.setup();
    const sent = serve();
    renderSettings();

    const row = await connectionRow("Claude Code");
    await user.click(
      within(row).getByRole("button", { name: "Revoke Claude Code for ada.lovelace@example.com" }),
    );
    await screen.findByRole("alertdialog");
    await user.keyboard("{Escape}");

    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(0);
  });

  it("revokes with the CSRF token once confirmed and refreshes the list", async () => {
    const user = userEvent.setup();
    let gets = 0;
    let csrf: string | null = null;
    const sent = serve({
      "GET /api/connections": () => {
        gets += 1;
        return json(
          200,
          gets === 1 ? connections() : connections({ connections: connections().connections.slice(1) }),
        );
      },
      "POST /api/connections/7/revoke": (_body, init) => {
        csrf = csrfOf(init);
        return new Response(null, { status: 204 });
      },
    });
    renderSettings();

    const row = await connectionRow("Claude Code");
    await user.click(
      within(row).getByRole("button", { name: "Revoke Claude Code for ada.lovelace@example.com" }),
    );
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Revoke" }));

    expect(
      await within(connectionsPanel()).findByText("Revoked Claude Code for ada.lovelace@example.com."),
    ).toBeInTheDocument();
    expect(sent.filter((s) => s.method === "POST")).toEqual([
      { method: "POST", url: "/api/connections/7/revoke", body: undefined },
    ]);
    expect(csrf).toBe("csrf-test-token");
    await waitFor(() => expect(within(connectionsPanel()).queryByText("Claude Code")).toBeNull());
    expect(gets).toBe(2);
    expect(screen.getByRole("heading", { name: "MCP connections · everyone" })).toHaveFocus();
  });

  it("keeps Revoke disabled until the list refetch after the revoke lands", async () => {
    const user = userEvent.setup();
    let gets = 0;
    let land: (res: Response) => void = () => {};
    const sent = serve({
      "GET /api/connections": () => {
        gets += 1;
        if (gets === 1) {
          return json(200, connections());
        }
        return new Promise<Response>((resolve) => {
          land = resolve;
        });
      },
      "POST /api/connections/7/revoke": () => new Response(null, { status: 204 }),
    });
    renderSettings();

    const row = await connectionRow("Claude Code");
    const revoke = within(row).getByRole("button", {
      name: "Revoke Claude Code for ada.lovelace@example.com",
    });
    await user.click(revoke);
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }),
    );
    expect(
      await within(connectionsPanel()).findByText("Revoked Claude Code for ada.lovelace@example.com."),
    ).toBeInTheDocument();
    await waitFor(() => expect(gets).toBe(2));
    expect(revoke).toBeDisabled();

    await act(async () => {
      land(json(200, connections({ connections: connections().connections.slice(1) })));
    });
    await waitFor(() => expect(within(connectionsPanel()).queryByText("Claude Code")).toBeNull());
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);
  });

  it("sends one POST for two confirms in the same tick", async () => {
    const sent = serve({ "POST /api/connections/7/revoke": () => never() });
    renderSettings();

    const row = await connectionRow("Claude Code");
    fireEvent.click(
      within(row).getByRole("button", { name: "Revoke Claude Code for ada.lovelace@example.com" }),
    );
    const confirm = within(await screen.findByRole("alertdialog")).getByRole("button", {
      name: "Revoke",
    });
    // One act, so React does not re-render between the clicks: only the
    // panel's own guard stops the second one.
    act(() => {
      fireEvent.click(confirm);
      fireEvent.click(confirm);
    });

    await waitFor(() => expect(sent.filter((s) => s.method === "POST")).toHaveLength(1));
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);
  });

  it("shows a refused revoke", async () => {
    const user = userEvent.setup();
    serve({
      "POST /api/connections/7/revoke": () => errorBody(404, "not_found", "connection not found"),
    });
    renderSettings();

    const row = await connectionRow("Claude Code");
    await user.click(
      within(row).getByRole("button", { name: "Revoke Claude Code for ada.lovelace@example.com" }),
    );
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }),
    );

    expect(await within(connectionsPanel()).findByRole("alert")).toHaveTextContent(
      "Could not revoke Claude Code for ada.lovelace@example.com: connection not found",
    );
  });

  it("shows a load error with Retry", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/connections": () => {
        gets += 1;
        // The query retries a 5xx once by itself; both tries fail.
        return gets <= 2
          ? errorBody(500, "internal", "storage failed (test)")
          : json(200, connections());
      },
    });
    renderSettings(member);

    // A 5xx is retried once, a second later, before the error shows.
    const alert = await within(connectionsPanel()).findByRole("alert", {}, { timeout: 4000 });
    expect(alert).toHaveTextContent("Could not load the connections");
    expect(alert).toHaveTextContent("storage failed (test)");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await connectionRow("Claude Code")).toBeInTheDocument();
  });

  it("keeps the list and says it may be out of date when the refetch after a revoke fails", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/connections": () => {
        gets += 1;
        // The refetch and its one retry both fail.
        return gets === 1 ? json(200, connections()) : errorBody(500, "internal", "storage failed (test)");
      },
      "POST /api/connections/7/revoke": () => new Response(null, { status: 204 }),
    });
    renderSettings();

    const row = await connectionRow("Claude Code");
    expect(
      within(connectionsPanel()).queryByText("Could not refresh the list; it may be out of date."),
    ).toBeNull();
    await user.click(
      within(row).getByRole("button", { name: "Revoke Claude Code for ada.lovelace@example.com" }),
    );
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }),
    );

    expect(
      await within(connectionsPanel()).findByText(
        "Could not refresh the list; it may be out of date.",
        {},
        { timeout: 4000 },
      ),
    ).toBeInTheDocument();
    expect(gets).toBe(3);
    expect(within(connectionsPanel()).getByText("Claude Code")).toBeInTheDocument();
  });
});

/** The API keys panel. */
function keysPanel() {
  return screen.getByRole("region", { name: /API keys/ });
}

/** The row of a key in the API keys panel. */
async function keyRow(name: string) {
  const label = await within(keysPanel()).findByText(name);
  const li = label.closest("li");
  if (li === null) {
    throw new Error(`no row for ${name}`);
  }
  return li;
}

/** openCreate opens the create dialog and returns it. */
async function openCreate(user: ReturnType<typeof userEvent.setup>) {
  await keyRow("ci-docs-sync");
  await user.click(within(keysPanel()).getByRole("button", { name: "Create key" }));
  return screen.findByRole("dialog", { name: "Create an API key" });
}

describe("Settings API keys", () => {
  it("titles the panel for an admin and shows each key's name, owner, prefix, last use and expiry", async () => {
    serve();
    renderSettings();

    expect(await screen.findByRole("heading", { name: "API keys · everyone" })).toBeInTheDocument();
    const used = await keyRow("ci-docs-sync");
    expect(used).toHaveTextContent("ada.lovelace@example.com · last used 24 Nov 2026 10:00");
    expect(within(used).getByText("oc_c19d…")).toBeInTheDocument();
    expect(used).toHaveTextContent("Expires 31 Jan 2027 10:00");
    expect(within(used).getByRole("button", { name: "Revoke key ci-docs-sync" })).toHaveAccessibleDescription(
      "ada.lovelace@example.com oc_c19d…",
    );

    const unused = await keyRow("notebook-search");
    expect(unused).toHaveTextContent("grace.hopper@example.com · never used");
    expect(within(unused).getByText("oc_88e2…")).toBeInTheDocument();
  });

  it("titles the panel for a member and says what keys can do", async () => {
    serve();
    renderSettings(member);

    expect(await screen.findByRole("heading", { name: "Your API keys" })).toBeInTheDocument();
    const panel = keysPanel();
    expect(panel).toHaveTextContent(
      "Keys read documents only (docs:read) and expire within 365 days. Send one as Authorization: Bearer or x-api-key.",
    );
  });

  it("says when there is no live key", async () => {
    serve({ "GET /api/keys": () => json(200, apiKeys({ keys: [] })) });
    renderSettings(member);

    expect(await within(keysPanel()).findByText("No live keys")).toBeInTheDocument();
  });

  it("asks before revoking a key, then revokes it with the CSRF token", async () => {
    const user = userEvent.setup();
    let csrf: string | null = null;
    const sent = serve({
      "POST /api/keys/3/revoke": (_body, init) => {
        csrf = csrfOf(init);
        return new Response(null, { status: 204 });
      },
    });
    renderSettings();

    const row = await keyRow("ci-docs-sync");
    await user.click(within(row).getByRole("button", { name: "Revoke key ci-docs-sync" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Revoke key ci-docs-sync?" });
    expect(dialog).toHaveTextContent("ada.lovelace@example.com");
    expect(dialog).toHaveTextContent("(oc_c19d…)");
    await user.click(within(dialog).getByRole("button", { name: "Revoke" }));

    expect(await within(keysPanel()).findByText("Revoked key ci-docs-sync.")).toBeInTheDocument();
    expect(sent.filter((s) => s.method === "POST")).toEqual([
      { method: "POST", url: "/api/keys/3/revoke", body: undefined },
    ]);
    expect(csrf).toBe("csrf-test-token");
  });

  it("creates a key, shows it once with Copy key, and Done clears it from the page and every cache", async () => {
    const user = userEvent.setup();
    let csrf: string | null = null;
    let gets = 0;
    const sent = serve({
      "GET /api/keys": () => {
        gets += 1;
        return json(200, apiKeys());
      },
      "POST /api/keys": (_body, init) => {
        csrf = csrfOf(init);
        return json(201, {
          ...apiKey({
            id: 5,
            name: "notebook",
            prefix: newKey.slice(0, 7),
            last_used_at: null,
            expires_at: "2027-12-01T03:00:00Z",
          }),
          key: newKey,
        });
      },
    });
    renderSettings(member);

    const create = within(keysPanel()).getByRole("button", { name: "Create key" });
    const form = await openCreate(user);
    expect(form).toHaveAttribute("aria-modal", "true");
    const name = within(form).getByLabelText("Name");
    expect(name).toHaveFocus();
    const expiry = within(form).getByLabelText("Expires in");
    expect(
      within(expiry)
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual(["30 days", "90 days", "180 days", "365 days"]);
    await user.type(name, "notebook");
    await user.selectOptions(expiry, "365");
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    const dialog = await screen.findByRole("dialog", { name: "Copy your new key now" });
    expect(within(dialog).getByText(newKey)).toBeInTheDocument();
    expect(dialog).toHaveTextContent("It will not be shown again");
    expect(dialog).toHaveTextContent("notebook");
    expect(dialog).toHaveTextContent("01 Dec 2027 10:00");
    expect(sent.filter((s) => s.method === "POST")).toEqual([
      { method: "POST", url: "/api/keys", body: { name: "notebook", expires_in_days: 365 } },
    ]);
    expect(csrf).toBe("csrf-test-token");
    // Shown, the key is still in no cache: it lives only in the panel's state.
    expect(cachedText()).not.toContain(newKeySecret);
    expect(queryClient.getMutationCache().getAll()).toHaveLength(0);
    expect(document.title).not.toContain(newKeySecret);
    expect(window.location.href).not.toContain(newKeySecret);
    await waitFor(() => expect(gets).toBe(2));

    const writeText = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue(undefined);
    const copy = within(dialog).getByRole("button", { name: "Copy key" });
    expect(copy).toHaveFocus();
    await user.click(copy);
    expect(writeText).toHaveBeenCalledWith(newKey);
    expect(await within(dialog).findByText("Copied.")).toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "Done" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.body.innerHTML).not.toContain(newKeySecret);
    expect(cachedText()).not.toContain(newKeySecret);
    expect(queryCacheText()).not.toContain(newKeySecret);
    expect(create).toHaveFocus();
  });

  it("selects the key when it could not be copied", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/keys": () => json(201, { ...apiKey({ id: 5 }), key: newKey }) });
    renderSettings(member);
    const writeText = vi
      .spyOn(navigator.clipboard, "writeText")
      .mockRejectedValue(new Error("denied (test)"));

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));
    const dialog = await screen.findByRole("dialog", { name: "Copy your new key now" });
    await user.click(within(dialog).getByRole("button", { name: "Copy key" }));

    expect(
      await within(dialog).findByText("Could not copy. The key is selected: copy it with Ctrl+C or Cmd+C."),
    ).toBeInTheDocument();
    expect(writeText).toHaveBeenCalledWith(newKey);
    expect(window.getSelection()?.toString()).toBe(newKey);
  });

  it("empties and refills the copy status on every click, so a second copy is announced", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/keys": () => json(201, { ...apiKey({ id: 5 }), key: newKey }) });
    renderSettings(member);
    vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue(undefined);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));
    const dialog = await screen.findByRole("dialog", { name: "Copy your new key now" });
    const copy = within(dialog).getByRole("button", { name: "Copy key" });
    await user.click(copy);
    const first = await within(dialog).findByText("Copied.");

    await user.click(copy);
    const second = await within(dialog).findByText("Copied.");
    expect(second).not.toBe(first);
    expect(first).not.toBeInTheDocument();
  });

  it("keeps Tab inside the create dialog and Cancel sends nothing", async () => {
    const user = userEvent.setup();
    const sent = serve();
    renderSettings(member);

    const page = (await keyRow("ci-docs-sync")).closest("body > *");
    const form = await openCreate(user);
    expect(page).toHaveAttribute("inert");
    const name = within(form).getByLabelText("Name");
    const cancel = within(form).getByRole("button", { name: "Cancel" });
    const submit = within(form).getByRole("button", { name: "Create key" });
    expect(name).toHaveFocus();
    await user.tab({ shift: true });
    expect(submit).toHaveFocus();
    await user.tab();
    expect(name).toHaveFocus();

    await user.click(cancel);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(page).not.toHaveAttribute("inert");
    expect(within(keysPanel()).getByRole("button", { name: "Create key" })).toHaveFocus();
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(0);
  });

  it("asks for a name before sending anything", async () => {
    const user = userEvent.setup();
    const sent = serve();
    renderSettings(member);

    const form = await openCreate(user);
    const name = within(form).getByLabelText("Name");
    await user.type(name, "   ");
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    expect(name).toHaveAccessibleDescription(/Enter a name/);
    expect(name).toHaveAttribute("aria-invalid", "true");
    expect(name).toHaveFocus();
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(0);
  });

  it("shows the server's message for a 409 and keeps the form", async () => {
    const user = userEvent.setup();
    serve({
      "POST /api/keys": () =>
        errorBody(
          409,
          "duplicate",
          "you already have 20 live API keys, the most allowed; revoke one first",
        ),
    });
    renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "one more");
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Could not create the key: you already have 20 live API keys, the most allowed; revoke one first",
    );
    expect(screen.queryByRole("dialog", { name: "Copy your new key now" })).toBeNull();
    expect(within(form).getByLabelText("Name")).toHaveValue("one more");
  });

  it("shows the server's reason for a refused name", async () => {
    const user = userEvent.setup();
    const reason =
      "a key name must be 1 to 100 characters without control, format, line separator or paragraph separator characters";
    serve({ "POST /api/keys": () => errorBody(400, "bad_request", reason) });
    renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      `Could not create the key: ${reason}`,
    );
    expect(within(form).getByRole("alert")).not.toHaveTextContent(/revoke it/);
  });

  it("refuses a name over 100 characters before sending anything", async () => {
    const user = userEvent.setup();
    const sent = serve();
    renderSettings(member);

    const form = await openCreate(user);
    const name = within(form).getByLabelText("Name");
    fireEvent.change(name, { target: { value: "é".repeat(101) } });
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    expect(name).toHaveAccessibleDescription(/Use at most 100 characters/);
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(0);
  });

  it("says a create that got no answer may have made a key", async () => {
    const user = userEvent.setup();
    serve({
      "POST /api/keys": () => {
        throw new TypeError("network down (test)");
      },
    });
    renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Could not create the key: The server could not be reached. If a new key shows in the list, revoke it and create another.",
    );
  });

  it("says a create answered by a 500 may have made a key", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/keys": () => errorBody(500, "internal", "storage failed (test)") });
    renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Could not create the key: storage failed (test). If a new key shows in the list, revoke it and create another.",
    );
    expect(screen.queryByRole("dialog", { name: "Copy your new key now" })).toBeNull();
  });

  it.each([
    ["an empty body", () => new Response(null, { status: 201 })],
    ["a body without the key", () => json(201, apiKey({ id: 5 }))],
  ])("says a 2xx create with %s may have made a key, and shows no key dialog", async (_what, answer) => {
    const user = userEvent.setup();
    serve({ "POST /api/keys": answer });
    renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Could not create the key: The server answered without the key. If a new key shows in the list, revoke it and create another.",
    );
    expect(screen.queryByRole("dialog", { name: "Copy your new key now" })).toBeNull();
    expect(within(form).getByLabelText("Name")).toHaveValue("x");
  });

  it("sends one POST for two submits in the same tick", async () => {
    const user = userEvent.setup();
    const sent = serve({ "POST /api/keys": () => never() });
    renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    const submit = within(form).getByRole("button", { name: "Create key" });
    // One act, so React does not re-render between the clicks: only the
    // panel's own guard stops the second one.
    act(() => {
      fireEvent.click(submit);
      fireEvent.click(submit);
    });

    await waitFor(() => expect(sent.filter((s) => s.method === "POST")).toHaveLength(1));
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);
    expect(submit).toHaveAttribute("aria-disabled", "true");
    expect(within(form).getByRole("button", { name: "Cancel" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
  });

  it("leaves no key in the page or the caches when the answer arrives after the panel has gone", async () => {
    const user = userEvent.setup();
    let answer: (res: Response) => void = () => {};
    serve({
      "POST /api/keys": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    const errors = vi.spyOn(console, "error");
    const view = renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));
    view.unmount();
    await act(async () => {
      answer(json(201, { ...apiKey({ id: 5 }), key: newKey }));
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    expect(document.body.innerHTML).not.toContain(newKeySecret);
    expect(cachedText()).not.toContain(newKeySecret);
    expect(errors).not.toHaveBeenCalled();
  });

  it("keeps the key dialog open on Escape", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/keys": () => json(201, { ...apiKey({ id: 5 }), key: newKey }) });
    renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));
    const dialog = await screen.findByRole("dialog", { name: "Copy your new key now" });
    await user.keyboard("{Escape}");

    expect(dialog).toBeInTheDocument();
    expect(within(dialog).getByText(newKey)).toBeInTheDocument();
  });

  it("ignores Escape and Cancel while the create is in flight", async () => {
    const user = userEvent.setup();
    let answer: (res: Response) => void = () => {};
    serve({
      "POST /api/keys": () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    });
    renderSettings(member);

    const form = await openCreate(user);
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));
    // aria-disabled, not disabled: the clicked button keeps focus, so the
    // dialog still hears the keyboard.
    expect(within(form).getByRole("button", { name: "Creating…" })).toHaveFocus();
    await user.keyboard("{Escape}");
    await user.click(within(form).getByRole("button", { name: "Cancel" }));
    expect(form).toBeInTheDocument();

    await act(async () => {
      answer(json(201, { ...apiKey({ id: 5 }), key: newKey }));
    });
    const dialog = await screen.findByRole("dialog", { name: "Copy your new key now" });
    expect(within(dialog).getByText(newKey)).toBeInTheDocument();
  });

  it("brings Tab, Shift+Tab and Escape back into the create dialog after a click beside it", async () => {
    const user = userEvent.setup();
    serve();
    renderSettings(member);

    const form = await openCreate(user);
    const overlay = form.parentElement;
    if (overlay === null) {
      throw new Error("no overlay");
    }
    await user.click(overlay);
    expect(document.activeElement).toBe(document.body);
    // Tab and Shift+Tab from <body> land inside the dialog, not just Escape.
    await user.tab();
    expect(within(form).getByLabelText("Name")).toHaveFocus();
    await user.click(overlay);
    await user.tab({ shift: true });
    expect(within(form).getByRole("button", { name: "Create key" })).toHaveFocus();
    await user.click(overlay);
    await user.keyboard("{Escape}");

    expect(screen.queryByRole("dialog")).toBeNull();
    expect(within(keysPanel()).getByRole("button", { name: "Create key" })).toHaveFocus();
  });

  it("clears the name's error once the name is edited", async () => {
    const user = userEvent.setup();
    serve();
    renderSettings(member);

    const form = await openCreate(user);
    const name = within(form).getByLabelText("Name");
    await user.click(within(form).getByRole("button", { name: "Create key" }));
    expect(name).toHaveAccessibleDescription(/Enter a name/);

    await user.type(name, "x");
    expect(name).not.toHaveAttribute("aria-invalid");
    expect(name).not.toHaveAccessibleDescription(/Enter a name/);
  });

  it("accepts a name of 100 characters outside the Basic Multilingual Plane", async () => {
    const user = userEvent.setup();
    const sent = serve({ "POST /api/keys": () => never() });
    renderSettings(member);

    const form = await openCreate(user);
    const name = "\u{1F511}".repeat(100);
    fireEvent.change(within(form).getByLabelText("Name"), { target: { value: name } });
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    await waitFor(() =>
      expect(sent.filter((s) => s.method === "POST")).toEqual([
        { method: "POST", url: "/api/keys", body: { name, expires_in_days: 90 } },
      ]),
    );
  });

  it("writes UTC after the expiry while the list has not loaded", async () => {
    const user = userEvent.setup();
    serve({
      "GET /api/keys": () => never(),
      "POST /api/keys": () =>
        json(201, { ...apiKey({ id: 5, expires_at: "2027-12-01T03:00:00Z" }), key: newKey }),
    });
    renderSettings(member);

    await user.click(within(keysPanel()).getByRole("button", { name: "Create key" }));
    const form = await screen.findByRole("dialog", { name: "Create an API key" });
    await user.type(within(form).getByLabelText("Name"), "x");
    await user.click(within(form).getByRole("button", { name: "Create key" }));

    const dialog = await screen.findByRole("dialog", { name: "Copy your new key now" });
    expect(dialog).toHaveTextContent("01 Dec 2027 03:00 UTC");
  });

  it("refreshes the list after a key revoke and moves focus to the panel's title", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/keys": () => {
        gets += 1;
        return json(200, gets === 1 ? apiKeys() : apiKeys({ keys: apiKeys().keys.slice(1) }));
      },
      "POST /api/keys/3/revoke": () => new Response(null, { status: 204 }),
    });
    renderSettings();

    const row = await keyRow("ci-docs-sync");
    await user.click(within(row).getByRole("button", { name: "Revoke key ci-docs-sync" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }),
    );

    await waitFor(() => expect(within(keysPanel()).queryByText("ci-docs-sync")).toBeNull());
    expect(gets).toBe(2);
    expect(screen.getByRole("heading", { name: "API keys · everyone" })).toHaveFocus();
  });

  it("keeps a key's Revoke disabled until the list refetch after the revoke lands", async () => {
    const user = userEvent.setup();
    let gets = 0;
    let land: (res: Response) => void = () => {};
    const sent = serve({
      "GET /api/keys": () => {
        gets += 1;
        if (gets === 1) {
          return json(200, apiKeys());
        }
        return new Promise<Response>((resolve) => {
          land = resolve;
        });
      },
      "POST /api/keys/3/revoke": () => new Response(null, { status: 204 }),
    });
    renderSettings();

    const row = await keyRow("ci-docs-sync");
    const revoke = within(row).getByRole("button", { name: "Revoke key ci-docs-sync" });
    await user.click(revoke);
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }),
    );
    expect(await within(keysPanel()).findByText("Revoked key ci-docs-sync.")).toBeInTheDocument();
    await waitFor(() => expect(gets).toBe(2));
    expect(revoke).toBeDisabled();

    await act(async () => {
      land(json(200, apiKeys({ keys: apiKeys().keys.slice(1) })));
    });
    await waitFor(() => expect(within(keysPanel()).queryByText("ci-docs-sync")).toBeNull());
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);
  });

  it("returns focus to the key's Revoke button on Cancel", async () => {
    const user = userEvent.setup();
    const sent = serve();
    renderSettings();

    const row = await keyRow("notebook-search");
    const revoke = within(row).getByRole("button", { name: "Revoke key notebook-search" });
    await user.click(revoke);
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Cancel" }),
    );

    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(revoke).toHaveFocus();
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(0);
  });

  it("sends one POST for two key revoke confirms in the same tick", async () => {
    const sent = serve({ "POST /api/keys/3/revoke": () => never() });
    renderSettings();

    const row = await keyRow("ci-docs-sync");
    fireEvent.click(within(row).getByRole("button", { name: "Revoke key ci-docs-sync" }));
    const confirm = within(await screen.findByRole("alertdialog")).getByRole("button", {
      name: "Revoke",
    });
    // One act, so React does not re-render between the clicks: only the
    // panel's own guard stops the second one.
    act(() => {
      fireEvent.click(confirm);
      fireEvent.click(confirm);
    });

    await waitFor(() => expect(sent.filter((s) => s.method === "POST")).toHaveLength(1));
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(sent.filter((s) => s.method === "POST")).toHaveLength(1);
  });

  it("shows a refused key revoke", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/keys/3/revoke": () => errorBody(404, "not_found", "key not found") });
    renderSettings();

    const row = await keyRow("ci-docs-sync");
    await user.click(within(row).getByRole("button", { name: "Revoke key ci-docs-sync" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }),
    );

    expect(await within(keysPanel()).findByRole("alert")).toHaveTextContent(
      "Could not revoke key ci-docs-sync: key not found",
    );
  });

  it("shows a load error with Retry", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/keys": () => {
        gets += 1;
        // The query retries a 5xx once by itself; both tries fail.
        return gets <= 2 ? errorBody(500, "internal", "storage failed (test)") : json(200, apiKeys());
      },
    });
    renderSettings(member);

    // A 5xx is retried once, a second later, before the error shows.
    const alert = await within(keysPanel()).findByRole("alert", {}, { timeout: 4000 });
    expect(alert).toHaveTextContent("Could not load the keys");
    expect(alert).toHaveTextContent("storage failed (test)");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await keyRow("ci-docs-sync")).toBeInTheDocument();
  });

  it("keeps the list and says it may be out of date when the refetch after a revoke fails", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/keys": () => {
        gets += 1;
        // The refetch and its one retry both fail.
        return gets === 1 ? json(200, apiKeys()) : errorBody(500, "internal", "storage failed (test)");
      },
      "POST /api/keys/3/revoke": () => new Response(null, { status: 204 }),
    });
    renderSettings();

    const row = await keyRow("ci-docs-sync");
    expect(
      within(keysPanel()).queryByText("Could not refresh the list; it may be out of date."),
    ).toBeNull();
    await user.click(within(row).getByRole("button", { name: "Revoke key ci-docs-sync" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }),
    );

    expect(
      await within(keysPanel()).findByText(
        "Could not refresh the list; it may be out of date.",
        {},
        { timeout: 4000 },
      ),
    ).toBeInTheDocument();
    expect(gets).toBe(3);
    expect(within(keysPanel()).getByText("ci-docs-sync")).toBeInTheDocument();
  });
});
