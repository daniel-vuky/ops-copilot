# 11. Set conventions for the OAuth server

Date: 2026-12-01

## Status

Amended by [0034](0034-show-a-page-for-authorization-errors-of-unproven-clients.md), [0036](0036-refuse-ambiguous-redirect-hosts-and-show-hosts-in-one-form.md) and [0037](0037-judge-token-requests-when-they-are-written-and-end-grace-pairs-on-time.md)

Amends [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §9 and §10. Clarifies 0002 §8 and §11, and [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §3 and §7. Applies 0007 §5 to the consent forms, [0009](0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md) §2 to `/oauth/*` bodies and [0006](0006-set-conventions-for-the-job-scheduler.md) §5 to the cleanup job.

## Context

MCP clients such as Claude Code and claude.ai reach the document tools on `/mcp` through the embedded OAuth server of 0002 §8–11. Three tickets build it: discovery and registration ([UC-04 #19](https://github.com/daniel-vuky/ops-copilot/issues/19)), authorization and consent ([UC-05 #20](https://github.com/daniel-vuky/ops-copilot/issues/20)), and tokens ([UC-06 #21](https://github.com/daniel-vuky/ops-copilot/issues/21)). Later tickets depend on what they store and how: checking tokens on `/mcp` ([UC-07 #22](https://github.com/daniel-vuky/ops-copilot/issues/22)), the Settings list of connections ([UC-09 #24](https://github.com/daniel-vuky/ops-copilot/issues/24)) and token retention ([SU-12 #43](https://github.com/daniel-vuky/ops-copilot/issues/43)).

0002 fixes the flow, the lifetimes and the client rules. It leaves open:

1. how the server is built and where its code lives;
2. its routes, and what it stores;
3. where a pending authorization request lives, and how it survives the Google sign-in detour of 0007;
4. what happens when a client omits `resource` or `scope`, and in which order an authorization request is checked;
5. how a code exchange and a refresh stay correct when requests race;
6. which client authentication methods a client may use;
7. limits beyond registration, and size bounds on what anonymous callers send;
8. the consent page's forms, outcomes and stylesheet.

### Option A: An OAuth library (`ory/fosite`, `go-oauth2/oauth2`)

- Pro: protocol code written by others.
- Con: generic storage interfaces, grant types and token formats would have to be disabled or bent to 0002's rules: hashed storage, a grace pair held in memory only, reuse revocation, the loopback port rule. It is a large dependency for one grant with one scope and one resource.

### Option B: An external identity server

Ruled out: CLAUDE.md and 0001 keep the tool to one binary with no identity server.

### Option C: A small server written for these rules (chosen)

- Pro: every rule of 0002 maps to code we can read and test, on the store and scheduler we already have.
- Con: the protocol code is ours to keep correct.

Daniel chose option C and approved the decisions below.

## Decision

1. **Code layout.** A domain package `internal/oauth` with adapters `internal/oauth/adapters/sqlite` and `internal/oauth/adapters/httpapi`. It uses `internal/auth` for the allowlist check (0007 §1), the web session, the start of a Google sign-in with a server-built target, and token generation and hashing. The client IP follows 0002 §7 as `internal/platform/adapters/httpserver` reads it. The bounded per-IP limiter of 0007 §2 moves to `httpserver`, so both packages use it.
2. **Routes** (outside `/api`, all with `Cache-Control: no-store`):
   - `GET /.well-known/oauth-authorization-server`, `GET /.well-known/oauth-protected-resource`, `GET /.well-known/oauth-protected-resource/mcp`;
   - `POST /oauth/register`, `GET /oauth/authorize`, `GET /oauth/consent?request=<id>`, `GET /oauth/consent/signin?request=<id>`, `POST /oauth/consent`, `POST /oauth/signout`, `POST /oauth/token`, `POST /oauth/revoke`;
   - `GET /oauth/assets/consent.css`, the consent page's stylesheet, embedded in the binary.

   Every `POST /oauth/*` body has a limit of 16 KiB and the read deadline of 0009 §2, with `n` taken as that 16 KiB limit. A body over the limit answers 413 and a stalled body 400, each in the route's own format: `invalid_request` for token and revocation, `invalid_client_metadata` for registration, and the error page for the consent and sign-out forms. The drain of 0009 §3 does not apply.
3. **Stored data.** Four STRICT tables. Times are in Unix ms (0005 §1). Every foreign key cascades on delete and has an index. Further indexes: `oauth_clients (created_at) WHERE completed_at IS NULL` for cleanup and the cap, `oauth_codes (expires_at)`, and `oauth_connections (email)` for the Settings list.
   - `oauth_clients`:
     - a row id and a `client_id` (32 random bytes, base64url, unique);
     - `secret_hash` (SHA-256; NULL for a public client) and `auth_method` (`none`, `client_secret_post` or `client_secret_basic`);
     - `name` (at most 100 characters) and `redirect_uris` (a JSON array of 1 to 10 URIs, each at most 2,048 bytes);
     - `created_at`, and `completed_at`, set by its first successful code exchange.
   - `oauth_codes`: the code's hash (key), its client, the `redirect_uri` sent, `code_challenge`, `resource`, `scope`, the person's email and `hd`, `created_at`, `expires_at` (10 minutes later) and `used_at`.
   - `oauth_connections`, one per authorization:
     - a row id, its client, and the hash of the code it came from: a plain unique column, not a foreign key, so deleting expired codes never touches a connection;
     - `redirect_uri`, the person's email and `hd`, `resource` and `scope`;
     - `created_at`, which is the code's creation time, and `expires_at`, 30 days later (0002 §11);
     - `revoked_at`, and `last_used_at`, which UC-07 writes through the store's last-used helper.

     **Revoking a connection** sets its `revoked_at`, deletes its tokens and drops its grace entries (decision 12). A revoked connection is never used again. Every revocation (decisions 11, 12, 14, and Settings in UC-09) follows this rule.
   - `oauth_tokens`:
     - the token's hash (key), its connection, and `kind` (`access` or `refresh`);
     - `created_at` and `expires_at`: an access token ends 1 hour later or at its connection's expiry, whichever comes first; a refresh token ends at its connection's expiry;
     - `rotated_at`, on a refresh token that was replaced.
4. **Pending authorization requests live in memory (clarifies 0002 §10).**
   - "Stored server-side" means in the process, as with the sealed login of 0007 §3, relying on one process (0001 §1).
   - Each request has a random 32-byte id and lives 10 minutes. At most 1,000 exist; when full, the oldest is dropped.
   - A restart ends every pending request, which then shows "This request has expired".
5. **Checking an authorization request, in order (amends 0002 §10).**
   1. A query over 8 KiB, or a `state` over 512 bytes, shows the page "This request can't be completed".
   2. A missing or unknown `client_id` shows "Unknown app".
   3. A missing `redirect_uri`, or one that does not match a registered URI, shows "This request can't be completed". Matching is exact, except that a loopback URI may differ in port (RFC 8252 §7.3, 0002 §9).
   4. From here on, errors redirect to the client with `error`, `state` and `iss` (RFC 9207):
      - `unsupported_response_type` unless `response_type=code`;
      - `invalid_request` when `code_challenge` is not exactly 43 base64url characters, `code_challenge_method` is not `S256`, or `resource` is present and is not `PUBLIC_URL` + `/mcp`;
      - `invalid_scope` for any scope other than `docs:read`.
   - A request without `resource` is taken as asking for `PUBLIC_URL` + `/mcp`, the only resource. A request without `scope` is taken as asking for `docs:read`, the only scope.
6. **The sign-in detour (clarifies 0007 §3 and §7).**
   - With a valid web session, `/oauth/authorize` redirects to `GET /oauth/consent?request=<id>`. Without one, it sends the browser to `GET /oauth/consent/signin?request=<id>`. That route starts a Google sign-in whose return target is `/oauth/consent?request=<id>`, built by a typed constructor in `internal/auth`, never from browser input. It is used in place of the example target `/oauth/authorize` of 0007 §7.
   - `GET /oauth/consent` without a session shows "Sign in to continue", with a button to the signin route.
   - The page shows a refused or failed sign-in only when the login cookie's return target is this consent target: "<email> is not allowed to use Ops Copilot" or "Sign-in did not complete", each with "Try again". It never shows another sign-in's outcome.
7. **Consent and sign-out forms (applies 0007 §5).**
   - **Allow and Deny** post to `POST /oauth/consent` with the request id, the decision and a token.
     - The token is base64url(SHA-256(`"ops-copilot consent v1\x00"` + the session cookie value + `"\x00"` + the request id)), compared in constant time.
     - The answer consumes the request.
     - On Allow, the session and the allowlist are checked, and the code records that session's email and `hd`. The client is read again; a client deleted meanwhile shows "Unknown app".
     - Deny redirects with `error=access_denied`, `state` and `iss`. Allow redirects with `code`, `state` and `iss`.
   - **Sign out** posts to `POST /oauth/signout` with a token built the same way under the label `"ops-copilot oauth signout v1"`, with the request id as subject.
     - The id must be a well-formed 43-character id.
     - The route signs out and redirects to `/oauth/consent?request=<id>`, built with `url.Values`.
8. **Pages (applies 0002 §6).**
   - Consent and error pages are rendered with `html/template`, so client-supplied text is always escaped. They link only to `/oauth/assets/consent.css`, with no inline style or script, and follow `design/ui/Consent.dc.html`.
   - The redirect host is shown as host[:port], with "(this computer)" for a loopback host.
   - A refused request shows "Too many requests, try again in a minute".
9. **Registration (amends 0002 §9).**
   - `redirect_uris` is required: 1 to 10 URIs. Each is https, or http on `127.0.0.1`, `[::1]` or `localhost`, with an ASCII host and no fragment or user info.
   - `client_name` is optional: at most 100 characters, with no control or format characters (Unicode Cc and Cf, which include the bidi controls).
   - `token_endpoint_auth_method` defaults to `client_secret_basic`, as RFC 7591 says, unless it is `none`. `grant_types` and `response_types`, when present, must be within `authorization_code`, `refresh_token` and `code`. `scope`, when present, must be `docs:read`. Other metadata is ignored.
   - Success answers `201` with a JSON body (RFC 7591 §3.2.1). Errors use RFC 7591 §3.2.2.
   - The answer echoes the accepted metadata with `client_id` and `client_id_issued_at`. A confidential client also gets `client_secret` (32 random bytes, shown once) and `client_secret_expires_at: 0`.
   - The 500-client cap counts clients without `completed_at`. It is enforced inside the registration's transaction by deleting the oldest such client.
10. **Cleanup (applies 0006 §5).** A recurring job `oauth.cleanup` runs every hour. It deletes clients without `completed_at` created more than 24 hours ago, and codes that expired more than 10 minutes ago. Expired tokens and connections stay until retention (SU-12).
11. **Code exchange.** The client authenticates first (decision 13). Then, in one write transaction:
    - An unknown code, or a code of another client, answers `invalid_grant` and changes nothing.
    - The code is marked used only if it was unused: `UPDATE … SET used_at = ? WHERE code_hash = ? AND used_at IS NULL`.
    - If no row changed, the code was already used: the connection made from it is revoked. The transaction commits, and the answer is `invalid_grant` (0002 §10).
    - Otherwise the code's expiry, `redirect_uri` (required, equal to the one sent at authorization), `code_verifier` (S256) and `resource` (when sent) are checked, and the allowlist admits the person. A failed check still commits the code as used, so a code is never tried twice, and answers `invalid_grant`.
    - On success the connection, an access token and a refresh token are created, and the client's `completed_at` is set if it was unset.
12. **Refresh and the grace pair (clarifies 0002 §11).**
    - Refreshes of one token are serialised in the process by 256 locks chosen by the token's hash. The lock covers the read, the write transaction and the memory entry.
    - The token must be a refresh token of this client, its connection live and unexpired, and the allowlist must admit the person.
    - In one write transaction, the token is marked rotated only if it was not (`… AND rotated_at IS NULL`). The connection's earlier access tokens are deleted, and a new pair is issued.
    - The new pair is held in memory for 30 seconds under the old token's hash and the client's id. At most 10,000 such entries exist; when full, the oldest is dropped.
    - A rotated token presented by the same client within 30 seconds gets that pair, after the connection and the allowlist are checked again. The entry is dropped when its pair's refresh token rotates or the connection is revoked.
    - A rotated token after 30 seconds revokes the connection. A rotated token within 30 seconds with no entry, as after a restart, answers `invalid_grant` without revoking.
    - A refresh token presented by another client answers `invalid_grant` and changes nothing.
13. **Client authentication (amends 0002 §9).**
    - A confidential client may use either `client_secret_basic` or `client_secret_post`, whichever it registered, because MCP client libraries differ. It may never send no secret.
    - A public client sends its `client_id` only.
    - Secrets are compared as SHA-256 hashes in constant time.
    - A failure answers `401 invalid_client`, with `WWW-Authenticate: Basic` when Basic was used.
14. **Revocation (clarifies 0002 §11).** `POST /oauth/revoke` (RFC 7009) authenticates the client as in decision 13. It then revokes the connection of the access or refresh token if that connection belongs to the client, and drops its grace entries. An unknown or foreign token answers 200 and changes nothing.
15. **Tokens and their check.**
    - Codes, access tokens and refresh tokens are 43-character values from the token generator of `internal/auth`.
    - Responses follow RFC 6749 §5.1 and §5.2, with `token_type: "Bearer"`, `expires_in` (the seconds until the access token's expiry), `scope: "docs:read"`, `Cache-Control: no-store` and `Pragma: no-cache`.
    - An access token is valid on `/mcp` (UC-07) when all of these hold: its `kind` is `access`; it is unexpired; its connection is neither revoked nor expired; the connection's `resource` is `PUBLIC_URL` + `/mcp`; and the allowlist admits the person.
16. **Limits (amends 0002 §9 and §10).** The per-IP limits are:
    - registration: 10 per hour (0002 §9);
    - `/oauth/authorize`: 30 per minute;
    - `/oauth/token` and `/oauth/revoke`: 60 per minute.

    Each limiter counts IPv6 addresses per /64 and holds at most 10,000 addresses, as in 0007 §2. A refused request answers 429: as JSON for registration, token and revocation, and as a page for authorization.
17. **Nothing secret in logs.** Request logs record the path only. Error descriptions are fixed strings. No code, token, secret, `state` or code verifier enters a log line.
18. **Metadata (clarifies 0002 §8).**
    - The issuer is `PUBLIC_URL`.
    - Authorization server metadata lists:
      - the four endpoints of decision 2;
      - `response_types_supported: ["code"]`;
      - `grant_types_supported: ["authorization_code","refresh_token"]`;
      - `code_challenge_methods_supported: ["S256"]`;
      - `scopes_supported: ["docs:read"]`;
      - `token_endpoint_auth_methods_supported` and `revocation_endpoint_auth_methods_supported`: `["none","client_secret_post","client_secret_basic"]`;
      - `authorization_response_iss_parameter_supported: true`.
    - Protected resource metadata names the resource `PUBLIC_URL` + `/mcp`, the authorization server `PUBLIC_URL`, `scopes_supported: ["docs:read"]` and `bearer_methods_supported: ["header"]`.
    - No route sends CORS headers.

## Consequences

**Easier:**

- UC-07 checks a token with one lookup and the rule of decision 15.
- UC-09 lists a person's connections with their app name, redirect host and last use.
- SU-12 deletes expired tokens and connections from known columns.
- Racing refreshes and code redemptions stay correct within the one process. Anonymous callers are bounded in requests, request size and memory.
- Every rule of 0002 §8–11 is code in this repository, tested against the RFC examples.

**Harder:**

- A restart ends authorizations in progress and the 30-second grace pairs. A client refreshing at that moment may have to sign in again.
- The root protected-resource document names `PUBLIC_URL` + `/mcp`, as 0002 §8 asks. That differs from RFC 9728 §3.3's path rule.
- claude.ai registers clients and exchanges tokens from shared Anthropic addresses, so all of its users share the per-IP limits.
- `GET /oauth/consent/signin` can be triggered from another site and replaces a sign-in in flight, as `/oauth/google/start` already can (0007 §3).
- A client that sends a wrong `code_verifier` once loses that code.
- A flood of anonymous requests from many addresses can push out pending authorizations (the 1,000 cap) and clients that have not yet completed an authorization (the 500 cap); their people start the connection again.
- The OAuth protocol code is ours to maintain.
