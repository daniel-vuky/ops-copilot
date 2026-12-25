import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { apiFetch } from "../api/client";
import {
  apiError,
  json,
  mockFetch,
  mockPageFetch,
  never,
  noContent,
  testMe,
  type FetchHandler,
} from "../test/fetch";
import { App } from "./App";
import { meQueryKey, queryClient } from "./queryClient";

/**
 * Answers /oauth/google/result with "none" and everything else with handler,
 * but for the dashboard, the page behind the gate, whose request is never
 * answered.
 */
function withResult(handler: FetchHandler): FetchHandler {
  return (url, init) => {
    switch (url) {
      case "/oauth/google/result":
        return json(200, { state: "none" });
      case "/api/dashboard":
        return never();
      default:
        return handler(url, init);
    }
  };
}

/** The main navigation of the shell. */
function nav() {
  return screen.getByRole("navigation", { name: "Main navigation" });
}

/** Waits for the Cannot reach the server screen and returns its parts. */
async function findUnreachable() {
  const title = await screen.findByRole("heading", { level: 1, name: "Cannot reach the server" });
  const main = screen.getByRole("main");
  return {
    title,
    main,
    alert: within(main).getByRole("alert"),
    retry: within(main).getByRole("button", { name: "Retry" }),
  };
}

/** Counts the /api/me requests. */
function meCalls(calls: { url: string }[]) {
  return calls.filter((c) => c.url === "/api/me").length;
}

/** Refetches me as a background refresh would. */
async function refetchMe() {
  await act(async () => {
    await queryClient.refetchQueries({ queryKey: meQueryKey });
  });
}

/** Waits for the sign-in screen. */
async function findSignIn() {
  return screen.findByRole("heading", { level: 1, name: "Sign in to Ops Copilot" });
}

describe("Gate", () => {
  it("shows a neutral loading screen while /api/me is in flight", () => {
    mockPageFetch(() => never());
    render(<App />);

    expect(screen.getByRole("status")).toHaveTextContent("Loading");
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("shows SignIn on 401 after exactly one /api/me request", async () => {
    const calls = mockPageFetch(withResult(() => apiError(401, "unauthenticated")));
    render(<App />);

    const title = await findSignIn();
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/oauth/google/result")).toBe(true),
    );
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(title).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(1);
  });

  it("shows Cannot reach the server with Retry on 500, then the shell after a retry", async () => {
    let meAnswer = () => apiError(500, "internal");
    const calls = mockPageFetch(withResult(() => meAnswer()));
    const user = userEvent.setup();
    render(<App />);

    const { alert, retry } = await findUnreachable();
    expect(alert).toHaveTextContent("Cannot reach the server");
    expect(alert).not.toContainElement(retry);
    expect(document.title).toBe("Cannot reach the server · Ops Copilot");
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(screen.queryByRole("link", { name: "Sign in with Google" })).toBeNull();
    expect(meCalls(calls)).toBe(1);

    meAnswer = () => json(200, testMe);
    await user.click(retry);

    expect(await screen.findByRole("navigation", { name: "Main navigation" })).toBeInTheDocument();
    expect(meCalls(calls)).toBe(2);
  });

  it("keeps the panel and focus on Retry while a retry is in flight", async () => {
    let meAnswer: () => Response | Promise<Response> = () => apiError(500, "internal");
    const calls = mockPageFetch(withResult(() => meAnswer()));
    const user = userEvent.setup();
    render(<App />);
    const { retry } = await findUnreachable();

    meAnswer = () => never();
    await user.click(retry);

    const again = await findUnreachable();
    expect(again.retry).toBe(retry);
    expect(retry).toHaveFocus();
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(screen.queryByRole("status")).toBeNull();
    expect(meCalls(calls)).toBe(2);

    await user.click(retry);
    expect(meCalls(calls)).toBe(2);
  });

  it("shows the panel again when the retry fails too", async () => {
    const calls = mockPageFetch(withResult(() => apiError(500, "internal")));
    const user = userEvent.setup();
    render(<App />);
    const { retry } = await findUnreachable();

    await user.click(retry);

    await waitFor(() => expect(meCalls(calls)).toBe(2));
    await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled", "true"));
    expect((await findUnreachable()).retry).toBe(retry);
  });

  it("shows Cannot reach the server when the network fails", async () => {
    mockPageFetch(withResult(() => Promise.reject(new TypeError("Failed to fetch"))));
    render(<App />);
    const { alert } = await findUnreachable();
    expect(alert).toHaveTextContent("Cannot reach the server");
  });

  it("replaces the shell with the Retry panel when a refetch of me answers 500", async () => {
    let meAnswer = () => json(200, testMe);
    mockPageFetch(withResult(() => meAnswer()));
    render(<App />);
    await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => apiError(500, "internal");
    await refetchMe();

    await findUnreachable();
    expect(screen.queryByRole("navigation")).toBeNull();
  });

  it("replaces the shell with SignIn when a refetch of me answers 401", async () => {
    let meAnswer = () => json(200, testMe);
    mockPageFetch(withResult(() => meAnswer()));
    render(<App />);
    await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => apiError(401, "unauthenticated");
    await refetchMe();

    await findSignIn();
    expect(screen.queryByRole("navigation")).toBeNull();
  });

  it("does not refetch me when the browser comes back online", async () => {
    const calls = mockPageFetch(withResult(() => json(200, testMe)));
    render(<App />);
    await screen.findByRole("navigation", { name: "Main navigation" });

    await act(async () => {
      window.dispatchEvent(new Event("offline"));
      window.dispatchEvent(new Event("online"));
    });

    expect(meCalls(calls)).toBe(1);
  });

  it("refreshes the CSRF token after a 403 csrf and keeps the shell", async () => {
    let meAnswer = () => json(200, testMe);
    let postAnswer = () => apiError(403, "csrf");
    const calls = mockPageFetch(
      withResult((url) => (url === "/api/me" ? meAnswer() : postAnswer())),
    );
    render(<App />);
    await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => json(200, { ...testMe, csrfToken: "csrf-fresh-token" });
    await act(async () => {
      await apiFetch("/api/thing", { method: "POST" }).catch(() => undefined);
    });
    await waitFor(() => expect(meCalls(calls)).toBe(2));
    expect(screen.getByRole("navigation", { name: "Main navigation" })).toBeInTheDocument();

    postAnswer = () => noContent();
    await waitFor(() =>
      expect(queryClient.getQueryState(meQueryKey)?.fetchStatus).toBe("idle"),
    );
    await act(async () => {
      await apiFetch("/api/thing", { method: "POST" });
    });
    // The first call retried once with the fresh token and was refused
    // again; the next call carries the fresh token from the start.
    const posts = calls.filter((c) => c.url === "/api/thing");
    expect(posts.map((c) => c.headers.get("X-CSRF-Token"))).toEqual([
      "csrf-test-token",
      "csrf-fresh-token",
      "csrf-fresh-token",
    ]);
  });

  it("shows the shell with the person's name, role and initials", async () => {
    mockPageFetch(withResult(() => json(200, testMe)));
    render(<App />);

    expect(await screen.findByRole("heading", { level: 1, name: "Dashboard" })).toBeInTheDocument();
    const sidebar = nav();
    expect(within(sidebar).getByText("Ada Lovelace")).toBeInTheDocument();
    expect(within(sidebar).getByText("Admin")).toBeInTheDocument();
    const avatars = document.querySelectorAll(".avatar");
    expect(avatars).toHaveLength(2);
    for (const avatar of avatars) {
      expect(avatar.textContent).toBe("AL");
    }
    expect(screen.getByText("Signed in as Ada Lovelace")).toHaveClass("sr");
    expect(document.body.textContent).not.toContain("csrf-test-token");
  });

  it("shows Member for a member", async () => {
    mockPageFetch(withResult(() => json(200, { ...testMe, role: "member" })));
    render(<App />);
    expect(await within(await screen.findByRole("navigation")).findByText("Member")).toBeInTheDocument();
  });

  it("shows SignIn when another /api call answers 401 after a successful me", async () => {
    let meAnswer = () => json(200, testMe);
    const calls = mockPageFetch(
      withResult((url) => (url === "/api/me" ? meAnswer() : apiError(401, "unauthenticated"))),
    );
    render(<App />);
    await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => apiError(401, "unauthenticated");
    await act(async () => {
      await apiFetch("/api/thing").catch(() => undefined);
    });

    expect(await findSignIn()).toHaveFocus();
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(2);
  });

  it("shows SignIn when the shell's own poll answers 401, and stops polling", async () => {
    let meAnswer = () => json(200, testMe);
    const calls = mockFetch(
      withResult((url) => {
        if (url === "/api/me") {
          return meAnswer();
        }
        meAnswer = () => apiError(401, "unauthenticated");
        return apiError(401, "unauthenticated");
      }),
    );
    render(<App />);

    await findSignIn();
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(meCalls(calls)).toBe(2);
    expect(calls.filter((c) => c.url === "/api/status")).toHaveLength(1);
  });

  it("signs out with the CSRF header and shows SignIn", async () => {
    let meAnswer = () => json(200, testMe);
    const calls = mockPageFetch(
      withResult((url) => (url === "/api/me" ? meAnswer() : noContent())),
    );
    const user = userEvent.setup();
    render(<App />);
    const sidebar = await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => apiError(401, "unauthenticated");
    await user.click(within(sidebar).getByRole("button", { name: "Sign out" }));

    expect(await findSignIn()).toHaveFocus();
    const signout = calls.filter((c) => c.url === "/api/auth/signout");
    expect(signout).toHaveLength(1);
    expect(signout[0].method).toBe("POST");
    expect(signout[0].headers.get("X-CSRF-Token")).toBe("csrf-test-token");
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(2);
  });

  it("drops the cached document list on sign-out", async () => {
    let meAnswer = () => json(200, testMe);
    mockPageFetch(withResult((url) => (url === "/api/me" ? meAnswer() : noContent())));
    const user = userEvent.setup();
    render(<App />);
    const sidebar = await screen.findByRole("navigation", { name: "Main navigation" });
    queryClient.setQueryData(["documents"], { documents: [], usage: {}, display_tz: "UTC" });

    meAnswer = () => apiError(401, "unauthenticated");
    await user.click(within(sidebar).getByRole("button", { name: "Sign out" }));

    await findSignIn();
    expect(queryClient.getQueryCache().find({ queryKey: ["documents"] })).toBeUndefined();
  });

  it("signs out on the first click after a re-login in another tab", async () => {
    // Another tab signed in again: the server now holds a new session, so the
    // cached token is stale and only the fresh one is accepted.
    let signedOut = false;
    let meAnswer = () => json(200, testMe);
    const calls = mockPageFetch(
      withResult((url, init) => {
        if (url === "/api/me") {
          return signedOut ? apiError(401, "unauthenticated") : meAnswer();
        }
        const token = new Headers(init.headers).get("X-CSRF-Token");
        if (token !== "csrf-fresh-token") {
          return apiError(403, "csrf");
        }
        signedOut = true;
        return noContent();
      }),
    );
    const user = userEvent.setup();
    render(<App />);
    const sidebar = await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => json(200, { ...testMe, csrfToken: "csrf-fresh-token" });
    await user.click(within(sidebar).getByRole("button", { name: "Sign out" }));

    await findSignIn();
    const signout = calls.filter((c) => c.url === "/api/auth/signout");
    expect(signout.map((c) => c.headers.get("X-CSRF-Token"))).toEqual([
      "csrf-test-token",
      "csrf-fresh-token",
    ]);
  });

  it("shows SignIn when sign-out answers 401", async () => {
    let meAnswer = () => json(200, testMe);
    const calls = mockPageFetch(
      withResult((url) =>
        url === "/api/me" ? meAnswer() : apiError(401, "unauthenticated"),
      ),
    );
    const user = userEvent.setup();
    render(<App />);
    const sidebar = await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => apiError(401, "unauthenticated");
    await user.click(within(sidebar).getByRole("button", { name: "Sign out" }));

    await findSignIn();
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(2);
  });

  it("stays signed in and says so when sign-out fails", async () => {
    const calls = mockPageFetch(
      withResult((url) => (url === "/api/me" ? json(200, testMe) : apiError(500, "internal"))),
    );
    const user = userEvent.setup();
    render(<App />);
    const sidebar = await screen.findByRole("navigation", { name: "Main navigation" });

    await user.click(within(sidebar).getByRole("button", { name: "Sign out" }));

    expect(await within(sidebar).findByRole("alert")).toHaveTextContent(
      "Sign-out failed. Try again.",
    );
    expect(within(sidebar).getByRole("button", { name: "Sign out" })).toBeEnabled();
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(1);
  });
});
