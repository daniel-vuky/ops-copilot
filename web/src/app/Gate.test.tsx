import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { apiFetch } from "../api/client";
import {
  apiError,
  json,
  mockFetch,
  never,
  noContent,
  testMe,
  type FetchHandler,
} from "../test/fetch";
import { App } from "./App";

/** Answers /oauth/google/result with "none" and everything else with handler. */
function withResult(handler: FetchHandler): FetchHandler {
  return (url, init) =>
    url === "/oauth/google/result" ? json(200, { state: "none" }) : handler(url, init);
}

/** The main navigation of the shell. */
function nav() {
  return screen.getByRole("navigation", { name: "Main navigation" });
}

/** Waits for the sign-in screen. */
async function findSignIn() {
  return screen.findByRole("heading", { level: 1, name: "Sign in to Ops Copilot" });
}

describe("Gate", () => {
  it("shows a neutral loading screen while /api/me is in flight", () => {
    mockFetch(() => never());
    render(<App />);

    expect(screen.getByRole("status")).toHaveTextContent("Loading");
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("shows SignIn on 401 after exactly one /api/me request", async () => {
    const calls = mockFetch(withResult(() => apiError(401, "unauthenticated")));
    render(<App />);

    await findSignIn();
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/oauth/google/result")).toBe(true),
    );
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(1);
  });

  it("shows Cannot reach the server with Retry on 500, then the shell after a retry", async () => {
    let meAnswer = () => apiError(500, "internal");
    const calls = mockFetch(withResult(() => meAnswer()));
    const user = userEvent.setup();
    render(<App />);

    const panel = await screen.findByRole("alert");
    expect(panel).toHaveTextContent("Cannot reach the server");
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(screen.queryByRole("link", { name: "Sign in with Google" })).toBeNull();
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(1);

    meAnswer = () => json(200, testMe);
    await user.click(within(panel).getByRole("button", { name: "Retry" }));

    expect(await screen.findByRole("navigation", { name: "Main navigation" })).toBeInTheDocument();
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(2);
  });

  it("shows Cannot reach the server when the network fails", async () => {
    mockFetch(withResult(() => Promise.reject(new TypeError("Failed to fetch"))));
    render(<App />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Cannot reach the server");
  });

  it("shows the shell with the person's name, role and initials", async () => {
    mockFetch(withResult(() => json(200, testMe)));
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
    mockFetch(withResult(() => json(200, { ...testMe, role: "member" })));
    render(<App />);
    expect(await within(await screen.findByRole("navigation")).findByText("Member")).toBeInTheDocument();
  });

  it("shows SignIn when another /api call answers 401 after a successful me", async () => {
    let meAnswer = () => json(200, testMe);
    const calls = mockFetch(
      withResult((url) => (url === "/api/me" ? meAnswer() : apiError(401, "unauthenticated"))),
    );
    render(<App />);
    await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => apiError(401, "unauthenticated");
    await act(async () => {
      await apiFetch("/api/thing").catch(() => undefined);
    });

    await findSignIn();
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(2);
  });

  it("signs out with the CSRF header and shows SignIn", async () => {
    let meAnswer = () => json(200, testMe);
    const calls = mockFetch(
      withResult((url) => (url === "/api/me" ? meAnswer() : noContent())),
    );
    const user = userEvent.setup();
    render(<App />);
    const sidebar = await screen.findByRole("navigation", { name: "Main navigation" });

    meAnswer = () => apiError(401, "unauthenticated");
    await user.click(within(sidebar).getByRole("button", { name: "Sign out" }));

    await findSignIn();
    const signout = calls.filter((c) => c.url === "/api/auth/signout");
    expect(signout).toHaveLength(1);
    expect(signout[0].method).toBe("POST");
    expect(signout[0].headers.get("X-CSRF-Token")).toBe("csrf-test-token");
    expect(calls.filter((c) => c.url === "/api/me")).toHaveLength(2);
  });

  it("shows SignIn when sign-out answers 401", async () => {
    let meAnswer = () => json(200, testMe);
    const calls = mockFetch(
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
    const calls = mockFetch(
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
