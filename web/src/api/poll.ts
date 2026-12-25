// The refresh rules GET /api/status and GET /api/dashboard share (ADR 0031
// decision 14).
import { focusManager } from "@tanstack/react-query";
import { ApiError } from "./client";

/** failedPollMs is the pace after a failed fetch, until one succeeds. */
const failedPollMs = 60_000;

/** deadlineMs is how long a fetch may take before it counts as failed. */
const deadlineMs = 10_000;

/**
 * pollEvery is when to fetch again after a fetch that ended with error (null
 * or undefined: it succeeded, or none ended yet): never after a 4xx, which
 * fetching again does not change, every 60 seconds after any other failure,
 * else every baseMs.
 */
export function pollEvery(baseMs: number, error: unknown): number | false {
  if (error === null || error === undefined) {
    return baseMs;
  }
  if (error instanceof ApiError && error.status >= 400 && error.status < 500) {
    return false;
  }
  return failedPollMs;
}

/**
 * whileVisible is the enabled of a polled query: nothing is fetched while the
 * tab is hidden, the first fetch of a page opened in the background included
 * (ADR 0031 decision 14). Showing the tab fetches through
 * refetchOnWindowFocus, which reads it again.
 */
export function whileVisible(): boolean {
  return focusManager.isFocused();
}

/**
 * withDeadline is a signal that aborts with signal, or after ms. It uses
 * setTimeout, not AbortSignal.timeout, so fake timers drive it in tests.
 */
export function withDeadline(signal: AbortSignal, ms: number = deadlineMs): AbortSignal {
  const controller = new AbortController();
  if (signal.aborted) {
    controller.abort(signal.reason);
    return controller.signal;
  }
  const timer = setTimeout(() => {
    controller.abort(new DOMException("The server took too long to answer", "TimeoutError"));
  }, ms);
  signal.addEventListener(
    "abort",
    () => {
      clearTimeout(timer);
      controller.abort(signal.reason);
    },
    { once: true, signal: controller.signal },
  );
  return controller.signal;
}
