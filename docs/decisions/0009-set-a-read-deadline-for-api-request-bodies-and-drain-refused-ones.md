# 9. Set a read deadline for /api request bodies and drain refused ones

Date: 2026-11-30

## Status

Accepted

Amends [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §6. Clarifies [0008](0008-set-conventions-for-documents.md) §6.

## Context

Two follow-ups of document upload ([UC-02 #17](https://github.com/daniel-vuky/ops-copilot/issues/17)) concern how `/api` reads request bodies:

- [SU-15 #58](https://github.com/daniel-vuky/ops-copilot/issues/58): no deadline applies to a request body. The server sets `ReadHeaderTimeout` only, so a signed-in member whose upload stalls keeps a goroutine and a temporary file until the connection dies.
- [SU-18 #61](https://github.com/daniel-vuky/ops-copilot/issues/61): an upload refused before its body is read can get a dropped connection instead of the JSON error. This covers the guard's `401` and `403 csrf`, `404` for a deleted document, `415` and `413` by declared length. net/http reads at most 256 KiB of an unread body and then closes the connection. A browser still sending reports "the server could not be reached", and the SPA's single CSRF retry may not run.

Both fixes act on every `/api` request body. They sit in front of the guard of 0007 §6, so they also apply to anonymous clients, and every later `/api` route with a body inherits them. Because they change what an anonymous client can make the server do, they are recorded here rather than left in code.

### Option A: Deadline and drain inside each upload handler

- Pro: no new platform rule.
- Con: the guard's `401` and `403` are answered before any handler runs, so the realistic cases (an expired session, a stale CSRF token) stay broken. Each later route would also choose its own deadline.

### Option B: One body policy around `/api`, outside the guard (chosen)

- Pro: one rule for every `/api` body, covering the guard's refusals, with no change to the guard, its order or its error codes.
- Con: an anonymous client can hold a connection for a bounded time while it sends a refused body slowly.

[SU-18 #61](https://github.com/daniel-vuky/ops-copilot/issues/61) also named answering with `Connection: close` only. It was not chosen: net/http already closes the connection, and the dropped connection is exactly what browsers report as unreachable.

Daniel chose option B on 2026-11-30, from the design of SU-15, SU-17, SU-18, SU-20 and SU-21.

## Decision

1. **One body policy in front of the `/api` guard (amends 0007 §6).**
   - A platform middleware wraps the whole `/api` tree, outside the guard, with no exceptions within `/api`.
   - It checks no credential and decides no answer. The guard's order, its rule of no exceptions and its error codes stay as 0007 §6 sets them.
   - Bodies on `/oauth/*`, `/hooks/*`, `/mcp` and the SPA are outside this ADR. The tickets that build those routes decide their bodies.
2. **Read deadline.**
   - A request with a body (a `Content-Length` other than 0, or a chunked body) gets a read deadline of `now + 30 s + n / 128 KiB/s`. Here `n` is:
     - the declared length, when it is at most the drain limit (decision 3);
     - the drain limit, when the length is unknown;
     - 0, when the declared length is over the drain limit.
   - The deadline runs until the last byte of the body is read; net/http then clears it, so it does not limit the handler's work afterwards.
   - A request without a body gets no deadline, since a read deadline would cancel its context while its handler runs.
   - When a body read times out, the route answers `400 bad_request`, like a body cut short, with a message saying the body stopped arriving. No error code is added. The timeout also cancels the request's context, so a route's cleanup must not rely on that context.
   - The 30 s, the 128 KiB/s and the 16 drains of decision 3 are fixed. Changing them needs a new ADR.
3. **Drain of a refused body.** After the handler returns, the middleware reads and discards the rest of the body. net/http then sends the answer and keeps the connection. The drain runs only when all of these hold:
   - the body is not at its end, and no read of it failed;
   - the answer has not started: the handler did not flush and wrote less than net/http buffers before it sends the header (2,048 bytes in Go 1.27);
   - the request did not ask for `100 Continue` with a body the handler never read (such a body is never requested, so there is nothing to drain);
   - neither the declared length nor the bytes already read exceed the drain limit;
   - fewer than 16 drains are running.

   The drain:
   - **Bytes.** It reads at most the drain limit minus what was read, plus one byte.
   - **Time.** It runs under a deadline of `now + 30 s + remaining / 128 KiB/s`. `remaining` is the declared length minus the bytes read, or the drain limit minus the bytes read when the length is unknown.
   - **Shutdown.** It stops at once when the server shuts down.
   - **No drain.** When no drain runs, or a drain ends before the body does, and the body is not at its end, the read deadline is cut to at most `now + 30 s`. net/http then handles the body as before this ADR: it reads at most 256 KiB, and closes the connection when more is left.

   **Drain limit.** The drain limit is the largest body bound of any `/api` route, computed at start. Today that is the documents bound: `DOCUMENT_MAX_FILE_MB` MiB plus 1 MiB for the multipart framing, which the upload routes put on a whole request. A later route with a larger bound raises it, and with it what an anonymous client can make the server read and how long it can hold a drain; that route's review weighs it. The drain limit is not a body limit; each route still bounds its own body.
4. **Drained bytes are never kept (clarifies 0008 §6).** 0008 §6's "reading stops one byte past the limit" applies to what is read and staged as the upload. The drain reads further on the wire only to discard. It never stages or keeps a byte.

## Consequences

**Easier:**

- An expired session, a stale CSRF token, a deleted document or a wrong type gets its JSON error. This holds even for a client that sends its whole body before reading, when the body is within the drain limit and arrives within its deadline. The SPA's CSRF retry then runs.
- A stalled upload ends after its deadline, and its temporary file is removed (0008 §1).
- A later `/api` route with a body needs no deadline code of its own.
- Every refused body is now bounded in time. Before this ADR, net/http's own read of a refused chunked body, or of a small declared one, had no deadline at all.

**Harder:**

- **Anonymous connections.** An anonymous client can hold one connection and goroutine while it sends a refused body slowly:
  - up to about 198 s at the default `DOCUMENT_MAX_FILE_MB` of 20, and about 838 s at the cap of 100, while a drain runs (these hold while the documents bound is the drain limit; a route that raises it raises them);
  - up to 30 s once the drain is skipped.

  The 16 caps the drains, not the held connections: each held connection is bounded in time, not in number. For comparison, an idle connection is already kept for 120 s.
- **Shared drain slots.** The middleware cannot tell an expired session from an anonymous client. A client that keeps 16 slow drains running takes the fix away from members, whose refusals then close as before this ADR.
- **Cases that still close.** These refusals still close the connection:
  - `413 too_large` by declared length;
  - a refusal to a request that asked for `100 Continue`;
  - a refused body over the drain limit;
  - a body slower than its drain deadline.
- **Slow links.** A body of `n` bytes must arrive within `30 s + n / 128 KiB/s`. At the default limits a full 21 MiB body needs about 109 KiB/s on average; at 64 KiB/s, a body over about 3.75 MiB fails.
- **Chunked bodies.** A small chunked body gets the long deadline, since its length is unknown.
- **Wiring mistakes.** A route whose bound is left out of the drain limit gets 30 s for its whole body and no drain.
