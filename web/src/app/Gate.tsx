import { useMemo, type ReactNode } from "react";
import { ApiError, apiFetch, resetMe } from "../api/client";
import { UserProvider, type SignedIn } from "../auth/UserContext";
import { useMe } from "../auth/useMe";
import { SignIn } from "../pages/SignIn";

/**
 * signOut ends the session with POST /api/auth/signout, then drops the cached
 * person so the gate shows SignIn. A 401 means the session had already ended:
 * apiFetch has reset me, and resetMe here is a no-op. Any other failure
 * rejects, so the Sidebar can say so; the person stays signed in.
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

/** Loading is the neutral screen shown while /api/me is in flight. */
function Loading() {
  return (
    <div className="oc-root oc-gate" role="status">
      <span className="sr">Loading…</span>
    </div>
  );
}

/** Unreachable is the panel for any /api/me failure other than 401. */
function Unreachable({ retrying, onRetry }: { retrying: boolean; onRetry: () => void }) {
  return (
    <div className="oc-root oc-gate">
      <section className="glass oc-gate-panel" role="alert" aria-labelledby="oc-gate-h">
        <div className="state">
          <p className="state-title" id="oc-gate-h">
            Cannot reach the server
          </p>
          <p className="state-body">Ops Copilot did not answer. Check your connection and try again.</p>
          <button className="btn btn-primary" type="button" onClick={onRetry} disabled={retrying}>
            Retry
          </button>
        </div>
      </section>
    </div>
  );
}

/**
 * Gate decides what the SPA shows from GET /api/me (ADR 0007 §6): a neutral
 * screen while it loads, SignIn on 401, a Retry panel for any other failure,
 * and the app with the signed-in person otherwise. An error wins over data
 * kept from an earlier success.
 */
export function Gate({ children }: { children: ReactNode }) {
  const me = useMe();
  const user = me.data;
  const signedIn = useMemo<SignedIn | null>(
    () => (user === undefined ? null : { user, signOut }),
    [user],
  );

  if (me.status === "error") {
    if (me.error instanceof ApiError && me.error.status === 401) {
      return <SignIn />;
    }
    return <Unreachable retrying={me.isFetching} onRetry={() => void me.refetch()} />;
  }
  if (me.status === "pending" || signedIn === null) {
    return <Loading />;
  }
  return <UserProvider value={signedIn}>{children}</UserProvider>;
}
