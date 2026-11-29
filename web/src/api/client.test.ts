import { describe, expect, it } from "vitest";
import { meQueryKey, queryClient } from "../app/queryClient";
import { apiError, json, mockFetch, never, noContent, testMe } from "../test/fetch";
import { ApiError, apiFetch } from "./client";

/** Puts a successful me into the cache, as the gate does after /api/me. */
function cacheMe() {
  queryClient.setQueryData(meQueryKey, testMe);
}

describe("apiFetch", () => {
  it("returns the JSON body of a GET, same-origin, without a CSRF header", async () => {
    cacheMe();
    const calls = mockFetch(() => json(200, { ok: true }));

    await expect(apiFetch<{ ok: boolean }>("/api/thing")).resolves.toEqual({ ok: true });

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe("/api/thing");
    expect(calls[0].method).toBe("GET");
    expect(calls[0].headers.get("Accept")).toBe("application/json");
    expect(calls[0].headers.has("X-CSRF-Token")).toBe(false);
    const fetchMock = globalThis.fetch as unknown as { mock: { calls: [string, RequestInit][] } };
    expect(fetchMock.mock.calls[0][1].credentials).toBe("same-origin");
  });

  it.each(["HEAD", "OPTIONS", "get"])("sends no CSRF header on %s", async (method) => {
    cacheMe();
    const calls = mockFetch(() => noContent());
    await apiFetch("/api/thing", { method });
    expect(calls[0].headers.has("X-CSRF-Token")).toBe(false);
  });

  it.each(["POST", "PUT", "PATCH", "DELETE", "post"])(
    "sends the cached CSRF token on %s",
    async (method) => {
      cacheMe();
      const calls = mockFetch(() => noContent());
      await apiFetch("/api/thing", { method });
      expect(calls[0].headers.get("X-CSRF-Token")).toBe("csrf-test-token");
    },
  );

  it("sends a JSON body with its content type", async () => {
    cacheMe();
    const calls = mockFetch(() => noContent());
    await apiFetch("/api/thing", { method: "POST", body: JSON.stringify({ a: 1 }) });
    expect(calls[0].headers.get("Content-Type")).toBe("application/json");
  });

  it("returns undefined for 204", async () => {
    mockFetch(() => noContent());
    await expect(apiFetch("/api/thing", { method: "POST" })).resolves.toBeUndefined();
  });

  it("throws ApiError with the envelope's code", async () => {
    mockFetch(() => apiError(403, "forbidden"));
    const err = await apiFetch("/api/thing").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 403, code: "forbidden" });
  });

  it("throws ApiError with code unknown when the body is not an envelope", async () => {
    mockFetch(() => new Response("<html>bad gateway</html>", { status: 502 }));
    const err = await apiFetch("/api/thing").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 502, code: "unknown" });
  });

  it("throws ApiError with status 0 when the network fails", async () => {
    mockFetch(() => Promise.reject(new TypeError("Failed to fetch")));
    const err = await apiFetch("/api/thing").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 0, code: "network" });
  });

  it("resets me on a 401 from another route when me succeeded", async () => {
    cacheMe();
    const calls = mockFetch((url) =>
      url === "/api/me" ? never() : apiError(401, "unauthenticated"),
    );

    await expect(apiFetch("/api/thing")).rejects.toMatchObject({ status: 401 });

    expect(queryClient.getQueryState(meQueryKey)?.status).toBe("pending");
    expect(queryClient.getQueryData(meQueryKey)).toBeUndefined();
    // No gate observes me here, so nothing refetches it.
    expect(calls.map((c) => c.url)).toEqual(["/api/thing"]);
  });

  it("does not reset me on a 401 from /api/me itself", async () => {
    cacheMe();
    mockFetch(() => apiError(401, "unauthenticated"));

    await expect(apiFetch("/api/me")).rejects.toMatchObject({ status: 401 });

    expect(queryClient.getQueryData(meQueryKey)).toEqual(testMe);
  });

  it("marks me stale on a 403 csrf so the next attempt gets a fresh token", async () => {
    cacheMe();
    mockFetch(() => apiError(403, "csrf"));

    await expect(apiFetch("/api/thing", { method: "POST" })).rejects.toMatchObject({
      status: 403,
      code: "csrf",
    });

    const state = queryClient.getQueryState(meQueryKey);
    expect(state?.isInvalidated).toBe(true);
    expect(state?.status).toBe("success");
    expect(queryClient.getQueryData(meQueryKey)).toEqual(testMe);
  });

  it("leaves me alone on a 403 forbidden", async () => {
    cacheMe();
    mockFetch(() => apiError(403, "forbidden"));
    await expect(apiFetch("/api/thing", { method: "POST" })).rejects.toMatchObject({
      code: "forbidden",
    });
    expect(queryClient.getQueryState(meQueryKey)?.isInvalidated).toBe(false);
  });

  it.each(["/oauth/google/result", "api/thing", "//evil.example.com/api/x", "/apix", "https://example.com/api/x"])(
    "refuses the path %s without calling fetch",
    async (path) => {
      const calls = mockFetch(() => noContent());
      await expect(apiFetch(path)).rejects.toThrow("apiFetch: path must start with /api/");
      expect(calls).toHaveLength(0);
    },
  );

  it("throws ApiError bad_response for a 200 that is not JSON", async () => {
    mockFetch(() => new Response("<html>login</html>", { status: 200 }));
    const err = await apiFetch("/api/thing").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 200, code: "bad_response" });
  });

  it("keeps an Accept header the caller set", async () => {
    const calls = mockFetch(() => noContent());
    await apiFetch("/api/thing", { headers: { Accept: "text/plain" } });
    expect(calls[0].headers.get("Accept")).toBe("text/plain");
  });

  it("does not touch me on a 401 when me has not succeeded", async () => {
    mockFetch(() => apiError(401, "unauthenticated"));
    await expect(apiFetch("/api/thing")).rejects.toMatchObject({ status: 401 });
    expect(queryClient.getQueryState(meQueryKey)).toBeUndefined();
  });
});
