// The one way the SPA calls /api (ADR 0007 §5–6): same-origin cookies, JSON,
// the CSRF header on state-changing methods, and errors as ApiError.
import { meQueryKey, queryClient } from "../app/queryClient";
import type { ErrorEnvelope, Me } from "./types";

/**
 * ApiError is a failed /api call. status 0 means the request never got an
 * answer. field and entry are the optional members of the envelope that name
 * the request member and the refused value (ADR 0012 §4), when the server
 * sent them as strings.
 */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly field?: string;
  readonly entry?: string;

  constructor(
    status: number,
    code: string,
    message: string,
    detail: { field?: string; entry?: string } = {},
  ) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.field = detail.field;
    this.entry = detail.entry;
  }
}

/**
 * errorText is the message to show for a failed call: the server's message
 * for an ApiError, a generic one for anything else.
 */
export function errorText(err: unknown): string {
  return err instanceof ApiError ? err.message : "something went wrong";
}

/**
 * retryUnlessRefused is the retry rule of the SPA's reads: a failed read is
 * retried once, but never a 4xx, since a missing or refused resource does
 * not change on a second try.
 */
export function retryUnlessRefused(failures: number, err: unknown): boolean {
  if (err instanceof ApiError && err.status >= 400 && err.status < 500) {
    return false;
  }
  return failures < 1;
}

/** Methods that never change state, so they carry no CSRF token (ADR 0007 §5). */
const safeMethods = new Set(["GET", "HEAD", "OPTIONS"]);

/** The path of the request that loads the signed-in person. */
const mePath = "/api/me";

/** isMeKey reports whether queryKey is exactly the key of me. */
function isMeKey(queryKey: readonly unknown[]): boolean {
  return queryKey.length === meQueryKey.length && queryKey[0] === meQueryKey[0];
}

/**
 * resetMe drops the cached person so the gate refetches /api/me, which then
 * answers 401 and shows SignIn. Every other cached query (documents, ...) is
 * removed first, so the next person in this tab never sees the previous
 * person's data. It acts only while me is a success, so a 401 during that
 * refetch (or a second 401 elsewhere) cannot start a loop. resetQueries,
 * unlike clear or removeQueries, notifies the gate.
 */
export function resetMe(): Promise<void> {
  if (queryClient.getQueryState(meQueryKey)?.status !== "success") {
    return Promise.resolve();
  }
  queryClient.removeQueries({ predicate: (query) => !isMeKey(query.queryKey) });
  return queryClient.resetQueries({ queryKey: meQueryKey, exact: true });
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
    const { message, field, entry } = body.error;
    const text = typeof message === "string" ? message : "";
    return new ApiError(res.status, body.error.code, text || `HTTP ${res.status}`, {
      field: typeof field === "string" ? field : undefined,
      entry: typeof entry === "string" ? entry : undefined,
    });
  }
  return new ApiError(res.status, "unknown", `HTTP ${res.status}`);
}

/**
 * fetchMe loads the signed-in person. It is the query function of me, used
 * by the gate (useMe) and by the CSRF refresh below.
 */
export function fetchMe(): Promise<Me> {
  return apiFetch<Me>(mePath);
}

/**
 * refreshMe fetches me again now, even if it is cached and fresh, and puts the
 * answer in the cache so the gate sees it. A fetch already in flight is
 * shared. It rejects with the fetch's error; a 401 then lands in me, and the
 * gate shows SignIn.
 */
function refreshMe(): Promise<Me> {
  return queryClient.fetchQuery({
    queryKey: meQueryKey,
    queryFn: fetchMe,
    staleTime: 0,
    retry: false,
  });
}

/**
 * apiFetch calls an /api path and returns its JSON body, or undefined for an
 * empty answer such as 204. A non-GET request carries the cached person's
 * CSRF token. A 401 from any route but /api/me ends the session in the SPA
 * (resetMe); the gate then shows SignIn. A 403 csrf (the session changed, for
 * example after a sign-in in another tab) refetches me and retries the
 * request once with the fresh token; a second 403, or a failed refetch,
 * throws. A retried request is sent again with the same init, so its body
 * must be a string or another body that can be sent twice. Only same-origin
 * /api/ paths are accepted; anything else throws before a request is made.
 */
export function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  return send<T>(path, init, false);
}

/** send is apiFetch; retried says whether a 403 csrf was already retried. */
async function send<T>(path: string, init: RequestInit, retried: boolean): Promise<T> {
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
    } else if (res.status === 403 && err.code === "csrf" && !retried) {
      await refreshMe();
      return send<T>(path, init, true);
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
