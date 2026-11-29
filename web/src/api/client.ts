// The one way the SPA calls /api (ADR 0007 §5–6): same-origin cookies, JSON,
// the CSRF header on state-changing methods, and errors as ApiError.
import { meQueryKey, queryClient } from "../app/queryClient";
import type { ErrorEnvelope, Me } from "./types";

/** ApiError is a failed /api call. status 0 means the request never got an answer. */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

/** Methods that never change state, so they carry no CSRF token (ADR 0007 §5). */
const safeMethods = new Set(["GET", "HEAD", "OPTIONS"]);

/** The path of the request that loads the signed-in person. */
const mePath = "/api/me";

/**
 * resetMe drops the cached person so the gate refetches /api/me, which then
 * answers 401 and shows SignIn. It acts only while me is a success, so a 401
 * during that refetch (or a second 401 elsewhere) cannot start a loop.
 * resetQueries, unlike clear or removeQueries, notifies the gate.
 */
export function resetMe(): Promise<void> {
  if (queryClient.getQueryState(meQueryKey)?.status !== "success") {
    return Promise.resolve();
  }
  return queryClient.resetQueries({ queryKey: meQueryKey });
}

/** isErrorEnvelope reports whether body is the /api error envelope. */
function isErrorEnvelope(body: unknown): body is ErrorEnvelope {
  if (typeof body !== "object" || body === null) {
    return false;
  }
  const error = (body as { error?: unknown }).error;
  return (
    typeof error === "object" &&
    error !== null &&
    typeof (error as { code?: unknown }).code === "string"
  );
}

/** toApiError reads the error envelope of a failed response, if it has one. */
async function toApiError(res: Response): Promise<ApiError> {
  let body: unknown;
  try {
    body = await res.json();
  } catch {
    body = undefined;
  }
  if (isErrorEnvelope(body)) {
    const message = typeof body.error.message === "string" ? body.error.message : "";
    return new ApiError(res.status, body.error.code, message || `HTTP ${res.status}`);
  }
  return new ApiError(res.status, "unknown", `HTTP ${res.status}`);
}

/**
 * apiFetch calls an /api path and returns its JSON body, or undefined for an
 * empty answer such as 204. A non-GET request carries the cached person's
 * CSRF token. A 401 from any route but /api/me ends the session in the SPA
 * (resetMe); the gate then shows SignIn. A 403 csrf marks me stale, so the
 * gate refetches it in the background and the next attempt carries a fresh
 * token. Only same-origin /api/ paths are accepted; anything else throws
 * before a request is made.
 */
export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  if (!path.startsWith("/api/")) {
    throw new Error("apiFetch: path must start with /api/");
  }
  const method = (init.method ?? "GET").toUpperCase();
  const headers = new Headers(init.headers);
  if (!headers.has("Accept")) {
    headers.set("Accept", "application/json");
  }
  if (typeof init.body === "string" && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  if (!safeMethods.has(method)) {
    const csrfToken = queryClient.getQueryData<Me>(meQueryKey)?.csrfToken;
    if (csrfToken) {
      headers.set("X-CSRF-Token", csrfToken);
    }
  }

  let res: Response;
  try {
    res = await fetch(path, { ...init, method, headers, credentials: "same-origin" });
  } catch {
    throw new ApiError(0, "network", "The server could not be reached");
  }

  if (!res.ok) {
    const err = await toApiError(res);
    if (res.status === 401 && path !== mePath) {
      void resetMe();
    } else if (res.status === 403 && err.code === "csrf") {
      void queryClient.invalidateQueries({ queryKey: meQueryKey });
    }
    throw err;
  }
  if (res.status === 204) {
    return undefined as T;
  }
  const text = await res.text();
  if (text === "") {
    return undefined as T;
  }
  try {
    return JSON.parse(text) as T;
  } catch {
    throw new ApiError(res.status, "bad_response", "The server answered with something other than JSON");
  }
}
