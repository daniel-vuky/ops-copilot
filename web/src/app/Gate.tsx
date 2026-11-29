import { useEffect, useMemo, useState, type ReactNode } from "react";
import { ApiError, apiFetch, resetMe } from "../api/client";
import { UserProvider, type SignedIn } from "../auth/UserContext";
import { useMe } from "../auth/useMe";
import { SignIn } from "../pages/SignIn";

/**
 * signOut ends the session with POST /api/auth/signout, then drops the cached
 * person so the gate shows SignIn. A 401 means the session had already ended:
 * apiFetch has reset me, and resetMe here is a no-op. Any other failure
 * rejects, so the Sidebar can say so; the person stays signed in.
 *
 * Only me is cached today. Once screens cache their own data, sign-out (and
 * the 401 path in apiFetch) must also remove those queries, so the next
 * person in this tab never sees the previous person's data.
 */
async function signOut(): Promise<void> {
  try {
    await apiFetch<void>("/api/auth/signout", { method: "POST" });
  } catch (err) {
    if (!(err instanceof ApiError && err.status === 401)) {
      throw err;
    }
  }
  await resetMe();
}

/** isUnauthenticated reports whether err is the 401 of /api/me. */
function isUnauthenticated(err: unknown): boolean {
  return err instanceof ApiError && err.status === 401;
}

/** Loading is the neutral screen shown while /api/me is in flight. */
function Loading() {
  return (
    <div className="oc-root oc-gate" role="status">
      <span className="sr">Loading…</span>
    </div>
  );
}

/**
 * Unreachable is the screen for any /api/me failure other than 401. Retry
 * stays mounted and focusable while a retry runs (aria-disabled, not
 * disabled), so keyboard focus never drops to the page.
 */
function Unreachable({ retrying, onRetry }: { retrying: boolean; onRetry: () => void }) {
  useEffect(() => {
    document.title = "Cannot reach the server · Ops Copilot";
  }, []);

  return (
    <div className="oc-root oc-gate">
      <main className="glass oc-gate-panel">
        <div className="state">
          <div className="oc-gate-text" role="alert">
            <h1 className="state-title">Cannot reach the server</h1>
            <p className="state-body">
              Ops Copilot did not answer. Check your connection and try again.
            </p>
          </div>
          <button
            className="btn btn-primary"
            type="button"
            aria-disabled={retrying ? "true" : undefined}
            onClick={() => {
              if (!retrying) {
                onRetry();
              }
            }}
          >
            Retry
          </button>
        </div>
      </main>
    </div>
  );
}

/**
 * Gate decides what the SPA shows from GET /api/me (ADR 0007 §6): a neutral
 * screen while it loads, SignIn on 401, a Retry panel for any other failure,
 * and the app with the signed-in person otherwise. An error wins over data
 * kept from an earlier success, so a failed refetch never leaves the shell up.
 */
export function Gate({ children }: { children: ReactNode }) {
  const me = useMe();
  const user = me.data;
  const signedIn = useMemo<SignedIn | null>(
    () => (user === undefined ? null : { user, signOut }),
    [user],
  );

  // Facts about earlier settled answers, adjusted during render (no effect).
  // failed: the last settled answer was a non-401 failure, so a retry, which
  // drops the query back to pending, keeps the Retry panel instead of the
  // loading screen. shellShown: the shell was shown in this tab, so SignIn
  // replacing it (sign-out, expiry) takes focus.
  const settled = me.status !== "pending";
  const failedNow = me.status === "error" && !isUnauthenticated(me.error);
  const [failed, setFailed] = useState(false);
  if (settled && failed !== failedNow) {
    setFailed(failedNow);
  }
  const [shellShown, setShellShown] = useState(false);
  if (me.status === "success" && !shellShown) {
    setShellShown(true);
  }

  const retry = () => void me.refetch();

  if (me.status === "error") {
    if (isUnauthenticated(me.error)) {
      return <SignIn focusTitle={shellShown} />;
    }
    return <Unreachable retrying={me.isFetching} onRetry={retry} />;
  }
  if (me.status === "pending") {
    return failed ? <Unreachable retrying onRetry={retry} /> : <Loading />;
  }
  if (signedIn === null) {
    return <Loading />;
  }
  return <UserProvider value={signedIn}>{children}</UserProvider>;
}
