# 7. Set conventions for web sign-in and sessions

Date: 2026-11-29

## Status

Amended by [0008](0008-set-conventions-for-documents.md), [0009](0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md), [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) and [0016](0016-set-conventions-for-declared-stacks.md)

Amends [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §5 and §6, and clarifies 0002 §1–4 and §11–13 and [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §2 and §5.

## Context

Building Google sign-in ([UC-01 #16](https://github.com/daniel-vuky/ops-copilot/issues/16)) raised points that 0002 §1–7 leave open. Later tickets build on the answers: OAuth discovery and registration ([UC-04 #19](https://github.com/daniel-vuky/ops-copilot/issues/19)), the consent page ([UC-05 #20](https://github.com/daniel-vuky/ops-copilot/issues/20)), OAuth tokens ([UC-06 #21](https://github.com/daniel-vuky/ops-copilot/issues/21)), API keys ([UC-08 #23](https://github.com/daniel-vuky/ops-copilot/issues/23)) and every `/api` screen. Changing them later means reworking all of these:

1. 0002 §2 says the allowlist is checked on every request, for sessions, tokens and keys alike, but not what a "person" is, what a credential stores, or whether the `hd` condition of §4 applies again after sign-in.
2. 0002 §4 does not say where the sign-in routes live. 0001 §2 reserves `/api/*`, `/oauth/*`, `/.well-known/*`, `/hooks/*`, `/mcp` and `/healthz`; every other path is the UI.
3. The authorization code flow needs `state`, `nonce` and a PKCE verifier kept between the redirect to Google and its return, and 0002 does not say where. The first design kept them in SQLite rows, and review found that an anonymous client could then fill the table or keep the single writer busy, and lock everyone out of signing in.
4. 0002 §5 and §6 fix the session cookie's attributes and require a CSRF token "tied to the session", without naming the cookie, the token, how the browser sends it, or what `/api` answers when a check fails.
5. Nothing says how a new `/api` route is protected, so a route added without a wrapper would be open.
6. 0001 §5 sets retention for tokens, but not for web sessions.

### Option A: Settle each point in the code of UC-01

- Pro: no new document.
- Con: five later tickets would build on rules no ADR records.

### Option B: One ADR for the web sign-in and session contract (chosen)

- Pro: every later credential and `/api` route has one place to read the rules it must follow.
- Con: one more ADR.

For point 3, keeping the in-progress login in a cookie sealed with a key made at each start was chosen over SQLite rows (anonymous clients could exhaust them) and over a sealed cookie under a configured key (a new secret to manage and rotate). Daniel chose option B and these answers on 2026-11-29, from the UC-01 design.

## Decision

1. **A person is a lower-cased ASCII email (clarifies 0002 §1–4 and §11–13).**
   - There is no users table, and identity is the email, not Google's `sub`. A non-ASCII email is refused, and emails are lower-cased with an ASCII-only fold.
   - The role is computed from `ADMIN_EMAILS` on every request and never stored.
   - **Credential check.** One function, `Check(email, hostedDomain)`, decides whether a credential (web session, OAuth token, API key) may be used. It admits an email listed in `ALLOWED_EMAILS`, whatever its `hd`; or an email whose domain is listed in `ALLOWED_DOMAINS` when `hostedDomain` (the `hd` claim) equals that domain. It refuses everything else.
   - Every credential holds, itself or through the row it belongs to, the email and `hd` of the sign-in that created it, and runs `Check` on every request. That `hd` is a snapshot from sign-in; the check re-applies the configuration, it does not ask Google again.
   - **Mail recipients are a different check.** Whether an address may receive mail (0001 §7, UC-10, UC-15) is a separate, differently named function: an email listed in `ALLOWED_EMAILS`, or one whose domain is listed in `ALLOWED_DOMAINS`, with no `hd`. It never admits a credential.
2. **Sign-in routes (clarifies 0002 §4 and 0001 §2).**
   - Sign-in starts at `GET /oauth/google/start?return_to=…`, Google returns to `GET /oauth/google/callback`, and the sign-in screen reads the outcome of a refused or failed sign-in from `GET /oauth/google/result`. The redirect URI is `PUBLIC_URL` + `/oauth/google/callback`.
   - The authorization request asks for `prompt=select_account`, so a refused person can choose another account.
   - `GET /oauth/google/result` answers JSON `{"state":"refused","email":…}`, `{"state":"failed"}` or `{"state":"none"}`. An outcome stays readable until it expires or the next sign-in starts.
   - The Google provider is discovered on first use, never at start, so the binary starts even when Google is unreachable.
   - The callback is limited before it reaches Google:
     - at most 10 callbacks per minute per client IP (the 0002 §7 rule, IPv6 counted per /64) reach the code exchange; the counters are in memory and hold at most 10,000 addresses, the least recently seen dropped first;
     - at most 4 code exchanges run at once, and a callback waits up to 5 s for a free slot.

     A callback refused by either limit fails, and the person is told to try again.
   - Responses of all `/oauth/google/*` routes carry `Cache-Control: no-store`.
3. **The in-progress login lives in a sealed cookie, not in the database (clarifies 0002 §4).**
   - `__Host-oc_login` holds `state`, `nonce`, the PKCE verifier, the return target and an expiry 10 minutes ahead, as JSON sealed with AES-256-GCM.
   - The key is 32 random bytes made at each start and never stored. This relies on one process (0001 §1). A restart, which the updater does on every new image (0001 §15), ends every login in flight; the person signs in again.
   - One sign-in per browser is in flight at a time; a second one replaces the first.
   - On success the cookie is cleared. On a refused or failed sign-in it is replaced by the outcome (with the refused email), the browser is sent to the pending target (or to `/` when no pending target could be read), and the sign-in screen shows the outcome from `/oauth/google/result`. No email ever appears in a URL. A ticket that builds a server-side target (decision 7) says how its page shows the outcome.
   - No database write happens until the allowlist admits a verified identity; a refused or failed sign-in writes nothing.
4. **Session cookie, storage and lifetime (amends 0002 §5).**
   - `__Host-oc_session` holds a random id of 32 bytes, base64url without padding (43 characters).
   - The `sessions` table stores the SHA-256 of that 43-character cookie value, the email, the display name and the `hd` claim.
   - A session lasts 7 days from sign-in, with no extension and no "last used" stamp.
   - Signing in while holding a valid session replaces that session.
   - Both cookies are `Secure`, `HttpOnly`, `SameSite=Lax`, `Path=/` and carry no `Domain`.
   - Sign-out and replacement delete the row at once. Retention deletes an expired row 30 days after its expiry, the same env period as tokens (clarifies 0001 §5).
5. **CSRF (amends 0002 §6).**
   - A GET, HEAD or OPTIONS `/api` route never changes state, so CSRF is keyed on the method.
   - The SPA token is base64url without padding of SHA-256(`"ops-copilot csrf v1\x00"` + the 43-character session cookie value). It is derived, never stored.
   - `GET /api/me` returns it, and the browser sends it in the `X-CSRF-Token` header on every `/api` request whose method is not GET, HEAD or OPTIONS.
   - Server-rendered forms cannot send headers or run scripts (0002 §6), so they post to routes outside `/api`, under `/oauth/*`, with a hidden form-field token. That token is derived from the 43-character session cookie value under its own label and the form's subject (for the consent page, the authorization request id), and compared in constant time. UC-05 therefore adds its own form sign-out next to the consent page. The SPA signs out with `POST /api/auth/signout`.
6. **One guard in front of all of `/api` (clarifies 0002 §2 and §3).**
   - Every `/api` route is mounted behind a single guard, which has no exceptions. A route that must answer without a session lives outside `/api`, as `/oauth/google/result` does. Adding a public `/api` route needs a new ADR.
   - The guard checks, in order: the session, the allowlist (decision 1) and CSRF (decision 5). An admin-only route then checks the role.
   - Every `/api` error uses the envelope `{"error":{"code","message"}}`. The codes are:
     - `401 unauthenticated`: no, unknown or expired session, or an email the allowlist no longer admits;
     - `403 csrf`: a missing or wrong token;
     - `403 forbidden`: a member on an admin-only route;
     - `404 not_found` and `405 method_not_allowed`;
     - `500 internal`: for example when the session store fails, so a transient fault never signs anyone out.
   - Every `/api` response carries `Cache-Control: no-store`.
7. **Return targets (clarifies 0002 §4).**
   - A target supplied by the browser is accepted only if it is a same-origin relative path. It must have no scheme or host, no `//` or `\`, no escaped slash or backslash, no dot segment (plain or percent-encoded), no control character, and no reserved prefix of 0001 §2. Anything else becomes `/`.
   - A target whose sealed login cookie would exceed 3,800 bytes also becomes `/`.
   - A server-built target, such as resuming an authorization request at `/oauth/authorize` (UC-05), is a separate, explicitly typed target and does not loosen this rule.

## Consequences

**Easier:**

- An anonymous client cannot write to the database through sign-in, and a new `/api` route is protected by default.
- Later tokens and keys reuse one credential check with the same `hd` rule, and mail recipients cannot be confused with credentials.
- No new secret has to be generated, stored or rotated.
- A transient store fault answers 500 instead of signing people out.

**Harder:**

- A restart during someone's sign-in, routine with the updater, makes them click "Sign in with Google" again. A sign-in begun from an MCP client's authorization loses its way back and must be started again from the client.
- An anonymous client can still make the binary call Google's token endpoint, within the limits of decision 2. Behind a proxy, `TRUSTED_IP_HEADER` must be set, or every caller shares the proxy's address and one busy source uses up everyone's 10 callbacks a minute. A flood from many addresses can still make sign-ins fail while it lasts; existing sessions are not affected.
- The `hd` check guards against configuration changes only. A person admitted through a domain whose Google account is later removed keeps their session until it runs out (at most 7 days), and their connections (30 days) and API keys (365 days) until they expire or an admin revokes them (0002 §3).
- Identity is the email. A person removed from the allowlist keeps their rows; re-adding the email revives their unexpired session, connections and keys, even if the address now belongs to someone else. An admin should revoke a leaver's credentials, not only remove the email.
- A real sign-in needs TLS even in local development, because `PUBLIC_URL` is https and the cookies are `Secure` with the `__Host-` prefix.
