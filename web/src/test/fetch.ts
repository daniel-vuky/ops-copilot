// Test helpers for code that calls the global fetch: a recording stub and
// JSON responses. setup.ts restores the real fetch after every test.
import { vi } from "vitest";
import type { Me } from "../api/types";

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

/** never is a response that never arrives (a request still in flight). */
export function never(): Promise<Response> {
  return new Promise(() => {});
}
