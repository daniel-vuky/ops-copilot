# 37. Judge token requests when they are written and end grace pairs on time

Date: 2026-12-26

## Status

Accepted

Amends [0011](0011-set-conventions-for-the-oauth-server.md) §11 (a code used again after its row was deleted) and §16 (`Retry-After`). Clarifies 0011 §2 (`no-store`), §3, §7, §11, §12, §14 and §15 (which clock reading counts, where an unknown code or token is checked, when a grace pair leaves memory, how long a refresh waits). Applies [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §7, §10 and §11, [0005](0005-set-conventions-for-the-sqlite-store.md) §1 and §2, [0014](0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) §4 and [0032](0032-set-conventions-for-retention.md) §5 without changing them.

## Context

The review of the OAuth server left points in [SU-28 #76](https://github.com/daniel-vuky/ops-copilot/issues/76) that 0036 did not settle:

- **Grace pairs outlive their 30 seconds.** 0002 §11 and 0011 §12 hold a refreshed pair, in plain text, in memory for 30 seconds. An expired pair is dropped only when another refresh happens, the same token is presented again or its connection is revoked. On a quiet server that can be hours.
- **The clock is read too early.** A code exchange, a refresh, a revocation and the consent answer read the clock and then wait for the one writer, up to 30 seconds (0005 §2). The times they store, and the expiry they check, are then those of the start of the wait. A refresh that waited almost 30 seconds stores a `rotated_at` that is almost 30 seconds old, so a retry queued behind it can count as a replay and revoke the connection.
- **A code used again is noticed only while its row exists.** 0011 §10 deletes a code about 10 to 70 minutes after it expired. After that the code is unknown, and 0011 §11 changes nothing. The connection made from it still holds the code's hash (0011 §3).
- **An unknown token takes the writer.** Anyone may register a public client (0002 §9). Each unknown code or token it sends opens a write transaction, which every other write of the tool waits for.
- **A refresh waits for its lock without an end.** The locks of 0011 §12 ignore that the client went away.
- A 429 of the OAuth routes does not say when to try again, and the answers the router itself makes under `/oauth/` and `/.well-known/` lack `Cache-Control: no-store`.

Daniel left the choices of this ticket to the Fable review, in advance (2026-12-26).

### Option A: a timer for each grace pair (chosen)

- Pro: a pair leaves memory 30 seconds after it was stored, whatever else happens, and whatever the wall clock does.
- Con: up to 10,000 timers, which are small.

### Option B: a sweep every 30 seconds

- Pro: one timer.
- Con: a pair stays up to 60 seconds, and a goroutine needs a start and a stop.

### Option C: hold no pair, and refuse a retried refresh

- Pro: no token in memory.
- Con: 0002 §11 asks for the pair, because a client whose answer was lost would have to sign in again.

## Decision

1. **Grace pairs end on time (clarifies 0011 §12).** Each entry gets a timer of 30 seconds when it is stored, and the timer drops it. An entry dropped earlier, as 0011 §12 says, stops its timer. Expiry is still checked when an entry is read. "Leaves memory" means that the server holds no reference to it: the Go runtime reuses the bytes at a later garbage collection.
2. **"Now" is read inside the write transaction (clarifies 0011 §3, §7, §11, §12, §14 and §15).** The answer to the consent form, the code exchange, the refresh and the revocation of 0011 §14 read the clock once, as the first thing in their `Write`. That one reading gives every time they store, every expiry they check and `expires_in`. So waiting for the writer counts: a code or a token that expires during the wait is refused.
   - One point is judged earlier. Whether a rotated token was presented within its 30 seconds is judged by a reading taken when the refresh arrives, before it waits for its lock or for the writer. So a wait inside the server never turns a retry into a reuse.
   - The pair is still given out only while it is held (decision 1). A retry that arrived in time but finds the pair gone answers `invalid_grant` without revoking, as 0011 §12 says for a token with no entry.
   - Registration, cleanup and revocation from Settings are not changed.
3. **A code used again after cleanup (amends 0011 §11).** When the code presented is unknown, but a connection of the same client was made from it, the connection is revoked, as for a code marked used, and the answer is `invalid_grant`. This holds until retention deletes the connection (0032 §5). A code whose connection belongs to another client still changes nothing.
4. **Unknown codes and tokens do not take the writer (clarifies 0011 §11, §12 and §14).** Before the write transaction, and before the lock of a refresh, the server looks the code or token up on the reader connections. When it is unknown, or belongs to another client, the answer is that of 0011 and no transaction is opened. For a code, "unknown" means that no connection was made from it either (decision 3). For a refresh, an access token counts as unknown. What the lookup finds decides nothing else: the transaction reads everything again. A lookup that fails answers `server_error`, never "unknown".
5. **Waiting for a refresh lock ends with the request (clarifies 0011 §12).** A refresh whose request ends while it waits for the lock stops waiting, changes nothing and answers `server_error`. There is no other bound. Each refresh that holds the lock waits for the writer at most as 0005 §2 says; one behind several others waits for each of them, or until its client gives up.
6. **`Retry-After` (amends 0011 §16).** Every 429 of 0011 §16 carries `Retry-After` with the length of the limit's window in seconds: `3600` for registration, `60` for the others, also on the page of `/oauth/authorize`. As in 0014 §4, it is the longest wait that can be needed, not the time left.
7. **`no-store` (clarifies 0011 §2).** Every answer the router gives under `/oauth/` and `/.well-known/`, and for `/oauth` and `/.well-known` themselves, carries `Cache-Control: no-store`, also for a path that no route serves and for a redirect to the cleaned path.
8. **A warning at start (applies 0002 §7).** When `TRUSTED_IP_HEADER` is empty, the server logs one warning at start: behind a proxy, all clients then share one rate limit. It starts all the same, because without a proxy the setting is right.

## Consequences

**Easier:**

- A copy of the server's memory holds the tokens of the last 30 seconds only, plus what the garbage collector has not reused.
- Stored times are those of the transaction, and a retry is judged by when it arrived. A slow writer no longer turns a retry into a reuse.
- A stolen code that is used later than its row lives still ends the connection made from it.
- A stranger's client cannot keep the one writer busy with made-up codes and tokens.

**Harder:**

- A code or token presented just before its end can be refused when the writer is busy. A retry that arrives at the end of the 30 seconds can find the pair gone: it gets `invalid_grant` and the connection stays, but a client that never received the pair must connect again.
- Whoever holds a used code and the client's id, and for a confidential client its secret, can end the connection made from it for as long as the connection is stored, not only until cleanup.
- A good exchange, refresh or revocation makes one or two more indexed reads.
- A client that waits as long as `Retry-After` says can wait longer than it has to, up to an hour for registration.
- A server without a proxy logs a warning at each start that asks for nothing.
