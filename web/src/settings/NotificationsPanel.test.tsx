import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ChannelStatus, ChannelsResponse, Me, Project } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { json, mockFetch, never, testMe } from "../test/fetch";
import { channelsPollInterval, channelsPollMs } from "./api";
import { NotificationsPanel } from "./NotificationsPanel";

/** member is testMe with the member role. */
const member: Me = { ...testMe, role: "member" };

/** channel builds one channel of GET /api/notifications/channels. */
function channel(over: Partial<ChannelStatus> & Pick<ChannelStatus, "channel">): ChannelStatus {
  return {
    configured: true,
    target: null,
    state: "none",
    failed_attempts: 0,
    last_at: null,
    pending: false,
    ...over,
  };
}

/** channels is the default answer: email working, Chat retrying after one failure. */
function channels(over: Partial<ChannelsResponse> = {}): ChannelsResponse {
  return {
    channels: [
      channel({
        channel: "email",
        target: "smtp.example.com:587 · ops@example.com",
        state: "working",
        last_at: "2026-11-27T02:31:00Z",
      }),
      channel({ channel: "chat", target: "space AAAAexample", state: "retrying", failed_attempts: 1 }),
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

/** A recorded request with its parsed body and CSRF header. */
type Sent = { method: string; url: string; body: unknown; csrf: string | null };

/** Handler answers one request. */
type Handler = () => Response | Promise<Response>;

/**
 * serve stubs fetch: routes keyed "METHOD /path" answer; GET of the channels
 * and of project 1 have defaults; unknown requests answer 404.
 */
function serve(routes: Record<string, Handler> = {}) {
  const sent: Sent[] = [];
  mockFetch((url, init) => {
    const method = (init.method ?? "GET").toUpperCase();
    const body = typeof init.body === "string" ? (JSON.parse(init.body) as unknown) : undefined;
    sent.push({ method, url, body, csrf: new Headers(init.headers).get("X-CSRF-Token") });
    const route = routes[`${method} ${url}`];
    if (route) {
      return route();
    }
    if (method === "GET" && url === "/api/notifications/channels") {
      return json(200, channels());
    }
    if (method === "GET" && url === "/api/projects/1") {
      return json(200, unassigned);
    }
    return json(404, { error: { code: "not_found", message: "not found" } });
  });
  return sent;
}

/** errorBody builds an /api error envelope. */
function errorBody(status: number, code: string, message: string) {
  return json(status, { error: { code, message } });
}

/** renderPanel renders the panel for user. */
function renderPanel(user: Me = testMe) {
  queryClient.setQueryData(meQueryKey, user);
  render(
    <QueryClientProvider client={queryClient}>
      <NotificationsPanel admin={user.role === "admin"} />
    </QueryClientProvider>,
  );
}

/** panel is the Notifications region. */
function panel() {
  return screen.getByRole("region", { name: "Notifications" });
}

/** row waits for a channel's row and returns it. */
async function row(name: string) {
  const label = await within(panel()).findByText(name);
  const li = label.closest("li");
  if (li === null) {
    throw new Error(`no row for ${name}`);
  }
  return li;
}

/** channelGets counts the GETs of the channels. */
function channelGets(sent: Sent[]) {
  return sent.filter((s) => s.method === "GET" && s.url === "/api/notifications/channels").length;
}

afterEach(() => {
  vi.useRealTimers();
});

describe("NotificationsPanel for a member", () => {
  it("shows both channels with their targets and pills, no Send test and no recipients form", async () => {
    const sent = serve();
    renderPanel(member);

    const email = await row("Email (SMTP)");
    expect(within(email).getByText(/smtp\.example\.com:587 · ops@example\.com/)).toBeInTheDocument();
    expect(within(email).getByText("27 Nov 2026 09:31")).toBeInTheDocument();
    expect(within(email).getByText("Working")).toHaveClass("pill", "p-success");

    const chat = await row("Google Chat");
    expect(within(chat).getByText("space AAAAexample")).toBeInTheDocument();
    expect(within(chat).getByText("Retrying · 1 failed")).toHaveClass("pill", "p-warning");

    expect(within(panel()).queryByRole("button")).toBeNull();
    expect(screen.queryByLabelText("Recipients for the Unassigned project")).toBeNull();
    await waitFor(() => expect(channelGets(sent)).toBe(1));
    expect(sent.map((s) => `${s.method} ${s.url}`)).toEqual(["GET /api/notifications/channels"]);
  });
});

describe("NotificationsPanel pills", () => {
  it.each([
    [{ state: "working" } as const, "Working", "p-success"],
    [{ state: "retrying", failed_attempts: 3 } as const, "Retrying · 3 failed", "p-warning"],
    [{ state: "failed", failed_attempts: 4 } as const, "Failed", "p-danger"],
    [{ state: "none" } as const, "No sends yet", "p-neutral"],
    [{ state: "not_configured", configured: false, target: null } as const, "Not configured", "p-neutral"],
  ])("shows %o as %s", async (over, text, cls) => {
    serve({
      "GET /api/notifications/channels": () =>
        json(
          200,
          channels({
            channels: [
              channel({ channel: "email", target: "smtp.example.com:465", ...over }),
              channel({ channel: "chat", configured: false, state: "not_configured" }),
            ],
          }),
        ),
    });
    renderPanel(member);

    const email = await row("Email (SMTP)");
    expect(within(email).getByText(text)).toHaveClass("pill", cls);
  });

  it("shows an unknown state as its raw text in a neutral pill", async () => {
    serve({
      "GET /api/notifications/channels": () =>
        json(
          200,
          channels({
            channels: [
              channel({
                channel: "email",
                target: "smtp.example.com:465",
                state: "paused" as unknown as ChannelStatus["state"],
              }),
              channel({ channel: "chat", configured: false, state: "not_configured" }),
            ],
          }),
        ),
    });
    renderPanel(member);

    const email = await row("Email (SMTP)");
    expect(within(email).getByText("paused")).toHaveClass("pill", "p-neutral");
    expect(within(email).queryByText("Not configured")).toBeNull();
  });

  it("renders the target as text, never as markup", async () => {
    serve({
      "GET /api/notifications/channels": () =>
        json(
          200,
          channels({
            channels: [
              channel({ channel: "email", target: "<b>smtp.example.com</b>:587" }),
              channel({ channel: "chat", configured: false, state: "not_configured" }),
            ],
          }),
        ),
    });
    renderPanel(member);

    const email = await row("Email (SMTP)");
    expect(within(email).getByText("<b>smtp.example.com</b>:587")).toBeInTheDocument();
    expect(email.querySelector("b")).toBeNull();
  });
});

describe("NotificationsPanel for an admin", () => {
  it("offers Send test on configured channels only, and the recipients form", async () => {
    serve({
      "GET /api/notifications/channels": () =>
        json(
          200,
          channels({
            channels: [
              channel({ channel: "email", target: "smtp.example.com:587", state: "working" }),
              channel({ channel: "chat", configured: false, state: "not_configured" }),
            ],
          }),
        ),
    });
    renderPanel();

    const email = await row("Email (SMTP)");
    expect(within(email).getByRole("button", { name: "Send test to Email (SMTP)" })).toHaveTextContent(
      "Send test",
    );
    const chat = await row("Google Chat");
    expect(within(chat).getByText("Not configured")).toBeInTheDocument();
    expect(within(chat).queryByRole("button")).toBeNull();
    expect(await screen.findByLabelText("Recipients for the Unassigned project")).toHaveValue(
      "ops@example.test",
    );
  });

  it("queues a test with the CSRF header, says so and refetches the channels", async () => {
    const user = userEvent.setup();
    const sent = serve({
      "POST /api/notifications/test": () => json(202, { send_id: 42 }),
    });
    renderPanel();

    const email = await row("Email (SMTP)");
    await waitFor(() => expect(channelGets(sent)).toBe(1));
    await user.click(within(email).getByRole("button", { name: "Send test to Email (SMTP)" }));

    expect(await within(email).findByRole("status")).toHaveTextContent("Test queued.");
    const posts = sent.filter((s) => s.method === "POST");
    expect(posts).toEqual([
      { method: "POST", url: "/api/notifications/test", body: { channel: "email" }, csrf: "csrf-test-token" },
    ]);
    await waitFor(() => expect(channelGets(sent)).toBe(2));
  });

  it("disables Send test while its request is in flight", async () => {
    const user = userEvent.setup();
    serve({ "POST /api/notifications/test": () => never() });
    renderPanel();

    const chat = await row("Google Chat");
    const button = within(chat).getByRole("button", { name: "Send test to Google Chat" });
    await user.click(button);
    expect(button).toBeDisabled();
    const email = await row("Email (SMTP)");
    expect(within(email).getByRole("button", { name: "Send test to Email (SMTP)" })).toBeEnabled();
  });

  it("shows the server's message on 409", async () => {
    const user = userEvent.setup();
    serve({
      "POST /api/notifications/test": () =>
        errorBody(409, "duplicate", "a test send on this channel is still queued or retrying (test)"),
    });
    renderPanel();

    const chat = await row("Google Chat");
    await user.click(within(chat).getByRole("button", { name: "Send test to Google Chat" }));

    expect(await within(chat).findByRole("alert")).toHaveTextContent(
      "a test send on this channel is still queued or retrying (test)",
    );
    expect(within(chat).getByRole("status")).toHaveTextContent("");
    expect(within(chat).getByRole("button", { name: "Send test to Google Chat" })).toBeEnabled();
  });

  it("shows a load error with Retry and keeps the recipients form", async () => {
    const user = userEvent.setup();
    let gets = 0;
    serve({
      "GET /api/notifications/channels": () => {
        gets += 1;
        return gets <= 2 ? errorBody(500, "internal", "down (test)") : json(200, channels());
      },
    });
    renderPanel();

    // A 5xx is retried once, a second later, before the error shows.
    expect(await within(panel()).findByText("down (test)", {}, { timeout: 4000 })).toBeInTheDocument();
    expect(screen.getByLabelText("Recipients for the Unassigned project")).toBeInTheDocument();
    await user.click(within(panel()).getByRole("button", { name: "Retry" }));
    expect(await row("Google Chat")).toBeInTheDocument();
  });
});

describe("NotificationsPanel refresh", () => {
  it("polls every 5 s only while a channel is pending", () => {
    expect(channelsPollMs).toBe(5000);
    expect(channelsPollInterval(undefined)).toBe(false);
    expect(channelsPollInterval(channels())).toBe(false);
    expect(
      channelsPollInterval(
        channels({ channels: [channel({ channel: "email", pending: true }), channel({ channel: "chat" })] }),
      ),
    ).toBe(5000);
  });

  it("fetches again while pending and stops once nothing is", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const pending = channels({
      channels: [channel({ channel: "email", pending: true }), channel({ channel: "chat" })],
    });
    const answers = [pending, pending, channels()];
    const sent = serve({
      "GET /api/notifications/channels": () =>
        json(200, answers.length > 1 ? answers.shift() : answers[0]),
    });
    renderPanel(member);

    await row("Email (SMTP)");
    expect(channelGets(sent)).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(channelsPollMs));
    expect(channelGets(sent)).toBe(2);
    await act(() => vi.advanceTimersByTimeAsync(channelsPollMs));
    expect(channelGets(sent)).toBe(3);

    await act(() => vi.advanceTimersByTimeAsync(channelsPollMs * 3));
    expect(channelGets(sent)).toBe(3);
  });
});
