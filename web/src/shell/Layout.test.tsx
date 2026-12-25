import { onlineManager, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { queryClient } from "../app/queryClient";
import { UserProvider } from "../auth/UserContext";
import {
  apiError,
  json,
  mockFetch,
  never,
  testMe,
  testStatus,
  type FetchHandler,
} from "../test/fetch";
import { Layout } from "./Layout";

// 10:00 on 25 December in Ho Chi Minh City, testStatus's zone.
const now = new Date("2026-12-25T03:00:00Z");

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(now);
});
afterEach(() => {
  onlineManager.setOnline(true);
  vi.useRealTimers();
});

/**
 * Lets ms pass, with the requests and renders that fall due. TanStack Query
 * tells React of an answer in a zero timer, which the fake clock runs 1 ms
 * later, so an answer that comes at the last moment needs that much more.
 */
async function pass(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
    await vi.advanceTimersByTimeAsync(1);
  });
}

/** Renders the Layout with GET /api/status answered by handler; returns the requests. */
async function renderLayout(handler: FetchHandler) {
  const calls = mockFetch(handler);
  const router = createMemoryRouter([{ path: "*", element: <Layout /> }]);
  render(
    <QueryClientProvider client={queryClient}>
      <UserProvider value={{ user: testMe, signOut: async () => {} }}>
        <RouterProvider router={router} />
      </UserProvider>
    </QueryClientProvider>,
  );
  await pass(0);
  return calls;
}

/** Hides or shows the tab, as the browser reports it. */
async function setVisible(visible: boolean) {
  vi.spyOn(document, "visibilityState", "get").mockReturnValue(visible ? "visible" : "hidden");
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
    await vi.advanceTimersByTimeAsync(0);
  });
}

/** Sends the window's online or offline event. */
async function sendEvent(name: "online" | "offline") {
  await act(async () => {
    window.dispatchEvent(new Event(name));
    await vi.advanceTimersByTimeAsync(0);
  });
}

/** The text of the four System values. */
function systemValues() {
  const panel = screen.getByRole("region", { name: "System" });
  return [...panel.querySelectorAll(".oc-sys-value")].map((v) => v.textContent);
}

const healthy = ["Ready · cli", "Running · 09:38", "Reachable", "On"];
const unknown = ["Unknown", "Unknown", "Unknown", "Unknown"];

/** A fetch that fails when its signal aborts and never answers otherwise. */
const hung: FetchHandler = (_url, init) =>
  new Promise((_resolve, reject) => {
    init.signal?.addEventListener("abort", () => reject(init.signal?.reason));
  });

describe("Layout's live state", () => {
  it("shows the server's state from GET /api/status", async () => {
    const badges = { investigating: 1, new_urgent_findings: 2 };
    const calls = await renderLayout(() => json(200, { ...testStatus, badges }));

    expect(calls.map((c) => [c.method, c.url])).toEqual([["GET", "/api/status"]]);
    expect(systemValues()).toEqual(healthy);
    const nav = screen.getByRole("navigation", { name: "Main navigation" });
    expect(
      within(nav).getByRole("link", { name: "Investigations, 1 investigating" }),
    ).toBeInTheDocument();
    expect(screen.getByText("POC · cli")).toHaveClass("mode");
    expect(screen.getByText("Asia/Ho_Chi_Minh · UTC+7")).toBeInTheDocument();
  });

  it("claims nothing before the first answer", async () => {
    await renderLayout(() => never());
    expect(systemValues()).toEqual(Array(4).fill("—loading"));
    expect(document.querySelector(".mode")).toBeNull();
    expect(screen.queryByText(/All times are in/)).toBeNull();
  });

  it("fetches again every 15 seconds", async () => {
    const calls = await renderLayout(() => json(200, testStatus));
    await pass(14_000);
    expect(calls).toHaveLength(1);
    await pass(1_000);
    expect(calls).toHaveLength(2);
    await pass(15_000);
    expect(calls).toHaveLength(3);
  });

  it("shows the day of the last run once midnight passes, though the answer is the same", async () => {
    vi.setSystemTime(new Date("2026-12-25T16:59:50Z"));
    await renderLayout(() => json(200, testStatus));
    expect(systemValues()[1]).toBe("Running · 09:38");
    await pass(15_000);
    expect(systemValues()[1]).toBe("Running · 25 Dec");
  });

  it("fetches every 60 seconds after a failure, then every 15 once one succeeds", async () => {
    let answer = () => json(200, testStatus);
    const calls = await renderLayout(() => answer());

    answer = () => apiError(500, "internal");
    await pass(15_000);
    expect(calls).toHaveLength(2);
    expect(systemValues()).toEqual(unknown);

    await pass(59_000);
    expect(calls).toHaveLength(2);
    answer = () => json(200, testStatus);
    await pass(1_000);
    expect(calls).toHaveLength(3);
    expect(systemValues()).toEqual(healthy);

    await pass(15_000);
    expect(calls).toHaveLength(4);
  });

  it("keeps the chip and the time zone note after a failed fetch, not the badges", async () => {
    let answer = () =>
      json(200, { ...testStatus, badges: { investigating: 1, new_urgent_findings: 2 } });
    await renderLayout(() => answer());
    expect(document.querySelectorAll(".nav-badge")).toHaveLength(2);

    answer = () => apiError(500, "internal");
    await pass(15_000);
    expect(systemValues()).toEqual(unknown);
    expect(document.querySelectorAll(".nav-badge")).toHaveLength(0);
    expect(screen.getByText("POC · cli")).toHaveClass("mode");
    expect(screen.getByText("Asia/Ho_Chi_Minh · UTC+7")).toBeInTheDocument();
  });

  it("stays Unknown while a server that never answered is asked again", async () => {
    let handler: FetchHandler = () => apiError(500, "internal");
    const calls = await renderLayout((url, init) => handler(url, init));
    expect(systemValues()).toEqual(unknown);
    expect(document.querySelector(".mode")).toBeNull();

    handler = hung;
    await pass(60_000);
    expect(calls).toHaveLength(2);
    expect(systemValues()).toEqual(unknown);
  });

  it("stops after a 4xx, also when the tab is shown again", async () => {
    let answer = () => json(200, testStatus);
    const calls = await renderLayout(() => answer());
    answer = () => apiError(403, "forbidden");
    await pass(15_000);
    expect(calls).toHaveLength(2);
    expect(systemValues()).toEqual(unknown);

    await pass(300_000);
    await setVisible(false);
    await setVisible(true);
    await pass(300_000);
    expect(calls).toHaveLength(2);
  });

  it("sends nothing when the browser comes back online after a 4xx", async () => {
    const calls = await renderLayout(() => apiError(403, "forbidden"));
    expect(calls).toHaveLength(1);
    await sendEvent("offline");
    await sendEvent("online");
    await pass(60_000);
    expect(calls).toHaveLength(1);
  });

  it("does not fetch while the tab is hidden, and fetches at once when it is shown", async () => {
    const calls = await renderLayout(() => json(200, testStatus));
    await setVisible(false);
    await pass(120_000);
    expect(calls).toHaveLength(1);

    await setVisible(true);
    expect(calls).toHaveLength(2);
    await pass(15_000);
    expect(calls).toHaveLength(3);
  });

  it("sends nothing from a page opened in a hidden tab until it is shown", async () => {
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    const calls = await renderLayout(() => json(200, testStatus));
    await pass(120_000);
    expect(calls).toHaveLength(0);
    expect(systemValues()).toEqual(Array(4).fill("—loading"));

    await setVisible(true);
    expect(calls).toHaveLength(1);
    await pass(0);
    expect(systemValues()).toEqual(healthy);
    await pass(15_000);
    expect(calls).toHaveLength(2);
  });

  it("fetches at once when the tab is shown after a 500, then every 60 seconds", async () => {
    const calls = await renderLayout(() => apiError(500, "internal"));
    await setVisible(false);
    await pass(120_000);
    expect(calls).toHaveLength(1);

    await setVisible(true);
    expect(calls).toHaveLength(2);
    await pass(59_000);
    expect(calls).toHaveLength(2);
    await pass(1_000);
    expect(calls).toHaveLength(3);
  });

  it("gives up on a fetch with no answer after 10 seconds", async () => {
    let handler: FetchHandler = () => json(200, testStatus);
    const calls = await renderLayout((url, init) => handler(url, init));
    handler = hung;
    await pass(15_000);
    expect(calls).toHaveLength(2);
    await pass(9_000);
    expect(systemValues()).toEqual(healthy);
    await pass(1_000);
    expect(systemValues()).toEqual(unknown);
    await pass(60_000);
    expect(calls).toHaveLength(3);
  });

  it("still polls while the browser says it is offline, and shows the failure", async () => {
    let answer: () => Response | Promise<Response> = () => json(200, testStatus);
    const calls = await renderLayout(() => answer());
    answer = () => Promise.reject(new TypeError("Failed to fetch"));
    await sendEvent("offline");
    expect(calls).toHaveLength(1);
    await pass(15_000);
    expect(calls).toHaveLength(2);
    expect(systemValues()).toEqual(unknown);
  });
});
