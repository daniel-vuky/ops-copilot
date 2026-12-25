import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./client";
import { pollEvery, withDeadline } from "./poll";

describe("pollEvery", () => {
  it("keeps the base pace after a fetch that succeeded, or before the first one", () => {
    expect(pollEvery(15000, null)).toBe(15000);
    expect(pollEvery(5000, undefined)).toBe(5000);
  });

  it.each([400, 401, 403, 404, 499])("stops after a %d", (status) => {
    expect(pollEvery(15000, new ApiError(status, "refused", "refused (test)"))).toBe(false);
  });

  it.each<[string, unknown]>([
    ["a 500", new ApiError(500, "internal", "internal (test)")],
    ["a 503", new ApiError(503, "unavailable", "unavailable (test)")],
    ["a network error or an abort", new ApiError(0, "network", "network (test)")],
    ["an answer that is not JSON", new ApiError(200, "bad_response", "bad (test)")],
    ["an abort while the body is read", new DOMException("aborted", "AbortError")],
  ])("slows down to 60 seconds after %s", (_name, error) => {
    expect(pollEvery(15000, error)).toBe(60000);
    expect(pollEvery(5000, error)).toBe(60000);
  });
});

describe("withDeadline", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("aborts after 10 seconds", () => {
    const signal = withDeadline(new AbortController().signal);
    vi.advanceTimersByTime(9999);
    expect(signal.aborted).toBe(false);
    vi.advanceTimersByTime(1);
    expect(signal.aborted).toBe(true);
  });

  it("aborts after the given time", () => {
    const signal = withDeadline(new AbortController().signal, 200);
    vi.advanceTimersByTime(199);
    expect(signal.aborted).toBe(false);
    vi.advanceTimersByTime(1);
    expect(signal.aborted).toBe(true);
  });

  it("aborts with its parent and leaves no timer behind", () => {
    const parent = new AbortController();
    const signal = withDeadline(parent.signal);
    expect(signal.aborted).toBe(false);
    parent.abort();
    expect(signal.aborted).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("is aborted from the start when its parent is", () => {
    const parent = new AbortController();
    parent.abort();
    expect(withDeadline(parent.signal).aborted).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
  });
});
