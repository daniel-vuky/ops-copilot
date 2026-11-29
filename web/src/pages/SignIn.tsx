import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import type { SigninResult } from "../api/types";

/**
 * fetchSigninResult reads the outcome of the last refused or failed sign-in
 * (ADR 0007 §2–3). The route is public and outside /api, so it is a plain
 * fetch. Anything unexpected counts as no outcome.
 */
async function fetchSigninResult(): Promise<SigninResult> {
  const res = await fetch("/oauth/google/result", {
    credentials: "same-origin",
    headers: { Accept: "application/json" },
  });
  if (!res.ok) {
    return { state: "none" };
  }
  const body: unknown = await res.json();
  if (typeof body !== "object" || body === null) {
    return { state: "none" };
  }
  const { state, email } = body as { state?: unknown; email?: unknown };
  if (state === "refused" && typeof email === "string" && email !== "") {
    return { state: "refused", email };
  }
  if (state === "failed") {
    return { state: "failed" };
  }
  return { state: "none" };
}

/** The Google "G" mark, as in design/ui/SignIn.dc.html. */
function GoogleMark() {
  return (
    <svg width="18" height="18" viewBox="0 0 48 48" aria-hidden="true">
      <path
        fill="#EA4335"
        d="M24 9.5c3.54 0 6.71 1.22 9.21 3.6l6.85-6.85C35.9 2.38 30.47 0 24 0 14.62 0 6.51 5.38 2.56 13.22l7.98 6.19C12.43 13.72 17.74 9.5 24 9.5z"
      ></path>
      <path
        fill="#4285F4"
        d="M46.98 24.55c0-1.57-.15-3.09-.38-4.55H24v9.02h12.94c-.58 2.96-2.26 5.48-4.78 7.18l7.73 6c4.51-4.18 7.09-10.36 7.09-17.65z"
      ></path>
      <path
        fill="#FBBC05"
        d="M10.53 28.59c-.48-1.45-.76-2.99-.76-4.59s.27-3.14.76-4.59l-7.98-6.19C.92 16.46 0 20.12 0 24c0 3.88.92 7.54 2.56 10.78l7.97-6.19z"
      ></path>
      <path
        fill="#34A853"
        d="M24 48c6.48 0 11.93-2.13 15.89-5.81l-7.73-6c-2.15 1.45-4.92 2.3-8.16 2.3-6.26 0-11.57-4.22-13.47-9.91l-7.98 6.19C6.51 42.62 14.62 48 24 48z"
      ></path>
    </svg>
  );
}

/** OutcomeBanner tells a refused or failed person what happened. */
function OutcomeBanner({ result }: { result: SigninResult | undefined }) {
  if (result?.state === "refused") {
    return (
      <div className="banner" role="alert">
        <strong>Not on the allowlist.</strong>{" "}
        <span className="small">
          {`${result.email} can't sign in. Ask an admin to add this email, or sign in with another account.`}
        </span>
      </div>
    );
  }
  if (result?.state === "failed") {
    return (
      <div className="banner" role="alert">
        <strong>Sign-in didn't finish.</strong> <span className="small">Try again.</span>
      </div>
    );
  }
  return null;
}

/** SignInProps: focusTitle is set when SignIn replaces a shell that was shown. */
export type SignInProps = { focusTitle?: boolean };

/**
 * SignIn is the screen for a browser without a session
 * (design/ui/SignIn.dc.html). It sits outside the router and the shell. The
 * Google button is a full navigation to the start route, which brings the
 * person back to the current path once signed in. When it replaces the shell
 * (sign-out or an expired session) it focuses its title, so focus does not
 * drop to the page; on a first load it leaves focus alone.
 */
export function SignIn({ focusTitle = false }: SignInProps) {
  const titleRef = useRef<HTMLHeadingElement>(null);

  useEffect(() => {
    document.title = "Sign in · Ops Copilot";
  }, []);

  useEffect(() => {
    if (focusTitle) {
      titleRef.current?.focus();
    }
  }, [focusTitle]);

  const result = useQuery({
    queryKey: ["signin-result"],
    queryFn: fetchSigninResult,
    retry: false,
    gcTime: 0,
  });

  const returnTo = window.location.pathname + window.location.search;
  const startHref = `/oauth/google/start?return_to=${encodeURIComponent(returnTo)}`;

  return (
    <div className="oc-root oc-signin">
      <div className="oc-signin-wrap">
        <main className="glass glass-strong signin-main oc-signin-main">
          <div>
            <h1 className="h1 oc-signin-title" ref={titleRef} tabIndex={-1}>
              Sign in to Ops Copilot
            </h1>
            <p className="muted oc-signin-sub">
              Use the Google account an admin added to the allowlist.
            </p>
          </div>
          <a className="btn btn-google" href={startHref}>
            <GoogleMark />
            Sign in with Google
          </a>
          <OutcomeBanner result={result.data} />
          <p className="hint oc-signin-hint">
            Only people on the allowlist can sign in. Apps such as Claude Code connect separately
            and ask for your consent first.
          </p>
        </main>

        <aside className="glass-dark signin-brand oc-signin-brand">
          <div className="oc-signin-id">
            <span className="oc-signin-mark" aria-hidden="true">
              <span className="oc-brand-sq oc-brand-sq-blue"></span>
              <span className="oc-brand-sq oc-brand-sq-green"></span>
            </span>
            <div className="oc-brand-text">
              <span className="oc-signin-name">Ops Copilot</span>
              <span className="oc-brand-sub">Internal tool</span>
            </div>
          </div>
          <div className="oc-signin-pitch">
            <p className="oc-signin-tagline">Alerts investigated, fixes suggested, nothing touched.</p>
            <ul className="oc-signin-list">
              <li>New Relic and Azure alerts start an investigation</li>
              <li>Daily CVE scan of your declared stacks</li>
              <li>Team documents, searchable by Claude</li>
            </ul>
          </div>
          <span className="oc-signin-foot">Reports go to email and Google Chat.</span>
        </aside>
      </div>
    </div>
  );
}
