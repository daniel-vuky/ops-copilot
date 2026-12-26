# 34. Show a page for authorization errors of unproven clients

Date: 2026-12-26

## Status

Amended by [0036](0036-refuse-ambiguous-redirect-hosts-and-show-hosts-in-one-form.md)

Amends [0011](0011-set-conventions-for-the-oauth-server.md) §5 (an authorization error redirects only to a client that has completed an authorization) and §9 (the registration rules the code applies beyond its text). Applies [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §9 and §10, 0011 §7, §8, §11 and §17 and [0032](0032-set-conventions-for-retention.md) §5 without changing them.

## Context

Anyone may register a client (0002 §9). Once `client_id` and `redirect_uri` are checked, 0011 §5.4 answers every error it then finds in the request with a redirect to that client. So anyone can register a redirect URI on a site of their own and use `/oauth/authorize?client_id=…&redirect_uri=…&response_type=x` as a link on `PUBLIC_URL` that sends the browser there at once, with no sign-in and no click. The redirect carries no code or token, but the link borrows the name of this origin for phishing. [SU-25 #73](https://github.com/daniel-vuky/ops-copilot/issues/73) asks for a decision.

RFC 9700 §4.11.2 describes this risk. It says the server should redirect by itself only when it trusts the redirect URI, and may show the person a page instead. It also says the server must authenticate the person before any redirect, and it names a second risk: a person who declines on the consent page is still sent to the client. This decision deals with the first risk (see Consequences).

The registration code is also stricter than the text of 0011 §9 in a few places, and no ADR says so.

Daniel left the choices of this ticket to the Fable review, in advance (2026-12-26).

### Option A: a page for clients that have not completed an authorization (chosen)

- Pro: `completed_at` is set only by a code exchange, which needs a person on the allowlist who pressed Allow (0011 §7, §11). A stranger cannot set it alone, so a stranger's client redirects by itself only after a person on the allowlist has allowed it.
- Pro: a client in use keeps the error redirects of RFC 6749 §4.1.2.1.
- Con: an app that sends a bad request on its very first connection is not told; the person sees the page instead.
- Con: `completed_at` is never cleared, so this trust does not end.

### Option B: a page for every client

- Pro: one rule, and no error redirect on this route at all.
- Con: a client in use no longer learns that its request was wrong, although the server has a reason to trust its redirect URI.

### Option C: a page with a link to the client

- Pro: the person can still go back to the app.
- Con: it puts a stranger's link on a page of this origin, which is the thing to prevent.

## Decision

1. **Errors of 0011 §5.4 (amends 0011 §5).** The checks, their order and their error codes stay. How the error is answered depends on the client:
   - A client with `completed_at` set gets the redirect with `error`, `state` and `iss`, as before.
   - For a client without it, the server shows the page "This request can't be completed" with status 400 and no `Location`, as for 0011 §5.1 and §5.3. The page names neither the client nor its redirect URI, and links only to Ops Copilot.
   - The rule is the same for a loopback redirect URI. Its port is free (0011 §5.3), so an error redirect could otherwise send a browser to any port of the person's own computer.
   - `completed_at` belongs to the client, not to one redirect URI: each registered URI of such a client gets the redirect, a loopback one on any port. It is never cleared. Revoking the client's connections, their expiry, or removing the person from the allowlist does not change it (0011 §3, 0032 §5).
2. **What does not change.** A valid request of any client is stored and goes on to sign-in and consent (0011 §6). The redirects that answer the consent form, Allow and Deny (0011 §7), stay for every client. Each needs the form token of 0011 §7, which is derived from the session cookie value and the request id. Another site cannot build it for someone else's browser. Allow also needs a valid session; Deny needs only a well-formed cookie value, so it does not prove a signed-in person (see Consequences).
3. **Registration rules (amends 0011 §9).** The code already applies these, and they stay. They narrow or complete the text of 0011 §9:
   - `grant_types`, when present, holds only `authorization_code` and `refresh_token`, and must contain `authorization_code`. `response_types`, when present, holds only `code`. An empty list is refused for both.
   - `token_endpoint_auth_method`, when present, is exactly `none`, `client_secret_post` or `client_secret_basic`. Any other value is refused.
   - The answer always gives `grant_types` as `authorization_code` and `refresh_token`, `response_types` as `code` and `scope` as `docs:read`, whatever accepted values were sent (RFC 7591 §3.2.1).
   - A redirect URI starts with `https://` or `http://` in lower case and has a host. A URI that does not parse is refused. A `#` anywhere in it is refused, an empty fragment included.
   - Its host is a name made of letters, digits and inner hyphens (at most 253 bytes; labels of 1 to 63 bytes; no empty label, so no trailing dot; an IPv4 address counts as such a name), or an IPv6 address in brackets with no zone. Letters may be in either case; the URI is stored and matched as written.
   - With `http`, the host is exactly `127.0.0.1`, `[::1]` or `localhost`, written so: `http://LOCALHOST`, `http://127.0.0.2` and `http://[0:0:0:0:0:0:0:1]` are refused. With `https`, any host of the form above is accepted.
   - A port, when present, is 1 to 65535 with no leading zero. A colon with no port after it is refused.

## Consequences

**Easier:**

- A link to `/oauth/authorize` sends a browser to a client's site by itself only when a person on the allowlist has allowed that client before. A client that anyone merely registered gets no such redirect.
- A valid request is answered as before, so a client that connects today still connects. A client that a person has connected keeps the error redirects of RFC 6749 §4.1.2.1.

**Harder:**

- A client that has not yet completed an authorization and sends a wrong request gets no answer at its redirect URI: the app waits until it gives up, and the person reads the page. Nothing tells the app or the log which check failed; the request stays in the browser's address bar. A developer who tests a new client sees only the page until the first connection works.
- `completed_at` now also decides whom the server redirects to. Whatever sets it in the future must keep the meaning "a person on the allowlist connected this app".
- A person on the allowlist who is tricked into pressing Allow for a stranger's app gives that app a code and, from the code exchange on, this redirect for good: no screen or job ends it. The consent page and its host line remain the only defence there.
- Deny still sends the person to the redirect URI of a client nobody has allowed (RFC 9700 §4.11.2). That is outside #73 and is tracked in [SU-42 #119](https://github.com/daniel-vuky/ops-copilot/issues/119).
- For a client that has completed an authorization, the error redirect still comes before sign-in, as in 0011 §5.4; the trust above stands in for it.
- The other follow-ups of the OAuth review stay in [SU-28 #76](https://github.com/daniel-vuky/ops-copilot/issues/76). Its further host rules will amend decision 3.
