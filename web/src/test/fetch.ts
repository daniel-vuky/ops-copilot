// Test helpers for code that calls the global fetch: a recording stub and
// JSON responses. setup.ts restores the real fetch after every test.
import { vi } from "vitest";
import type { Me, StatusResponse } from "../api/types";

/** FetchCall is one request the stub received. */
export type FetchCall = { url: string; method: string; headers: Headers };

/** FetchHandler answers one request; it may return a promise that never settles. */
export type FetchHandler = (url: string, init: RequestInit) => Response | Promise<Response>;

/** mockFetch replaces the global fetch with handler and returns the recorded calls. */
export function mockFetch(handler: FetchHandler): FetchCall[] {
  const calls: FetchCall[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
      const url =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      calls.push({
        url,
        method: (init.method ?? "GET").toUpperCase(),
        headers: new Headers(init.headers),
      });
      return handler(url, init);
    }),
  );
  return calls;
}

/**
 * mockPageFetch is mockFetch for a test of a page inside the shell: the
 * shell's own GET /api/status is never answered and not recorded, so handler
 * and the calls are the page's. Layout.test.tsx covers that request.
 */
export function mockPageFetch(handler: FetchHandler): FetchCall[] {
  const pageCalls = mockFetch(handler);
  const pageFetch = globalThis.fetch;
  vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) =>
    input === "/api/status" ? never() : pageFetch(input, init),
  );
  return pageCalls;
}

/** json builds a JSON response with status. */
export function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

/** noContent builds a 204 response. */
export function noContent(): Response {
  return new Response(null, { status: 204 });
}

/** apiError builds an /api error envelope response. */
export function apiError(status: number, code: string): Response {
  return json(status, { error: { code, message: `${code} (test)` } });
}

/** testMe is the signed-in person most tests use. */
export const testMe: Me = {
  email: "ada.lovelace@example.com",
  name: "Ada Lovelace",
  role: "admin",
  csrfToken: "csrf-test-token",
  publicUrl: "https://ops.example.test",
};

/** testStatus is an answer of GET /api/status with every part healthy and no badge. */
export const testStatus: StatusResponse = {
  display_tz: "Asia/Ho_Chi_Minh",
  investigator: { state: "ready", mode: "cli" },
  scheduler: { state: "running", last_run_at: "2026-12-25T02:38:00Z" },
  company_mcp: { state: "reachable" },
  secret_filter: { state: "on" },
  badges: { investigating: 0, new_urgent_findings: 0 },
};

/** never is a response that never arrives (a request still in flight). */
export function never(): Promise<Response> {
  return new Promise(() => {});
}
