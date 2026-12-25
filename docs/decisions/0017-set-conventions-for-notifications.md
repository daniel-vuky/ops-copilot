# 17. Set conventions for notifications

Date: 2026-12-10

## Status

Amended by [0032](0032-set-conventions-for-retention.md)

Clarifies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §12 (the variables, the adapters' outbound calls, what a send records) and [0003](0003-investigate-through-a-locked-down-tool-surface.md) §6 (what "a URL that is not on `PUBLIC_URL`" is, how email and the Chat card are rendered). Applies [0006](0006-set-conventions-for-the-job-scheduler.md) §1–§4 and §7 and [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §3 and §13 to sends.

## Context

[UC-15 #32](https://github.com/daniel-vuky/ops-copilot/issues/32) builds the `Notifier` port of 0001 §12, its SMTP and Google Chat adapters, the send job and its retry schedule, the sanitiser of 0003 §6, the send-time recipient check and the Notifications panel of Settings. Later tickets queue their notifications through it: new CVE findings ([UC-16 #33](https://github.com/daniel-vuky/ops-copilot/issues/33), 0004 §5), the queue-full notice and report notifications ([UC-21 #38](https://github.com/daniel-vuky/ops-copilot/issues/38), [UC-24 #41](https://github.com/daniel-vuky/ops-copilot/issues/41)) and admin notices from the `cli` adapter ([UC-22 #39](https://github.com/daniel-vuky/ops-copilot/issues/39)).

The ADRs leave open:

1. where the code lives and what the port looks like;
2. the environment variables, and how SMTP is secured;
3. how the adapters call out, and which failures are worth a retry;
4. the tables, and what later tickets may rely on in them;
5. exactly which text counts as a link, and what "on `PUBLIC_URL`" means;
6. how email and the Chat card are built, and how a header is kept from being injected;
7. the routes for the Settings panel and the test send.

### Option A: One ADR for the notification contract (chosen)

- Pro: four later tickets queue through one documented call and one table; the sanitiser's rules can be checked against one text.
- Con: one more ADR.

### Option B: Settle each point in the code of UC-15

- Rejected: the sanitiser rules and the send states are security and data contracts that UC-16, UC-21, UC-22 and UC-24 depend on; CLAUDE.md Rule 2 asks for an ADR.

### SMTP and HTTP libraries: the standard library (chosen), or a mail package

- `net/smtp` is frozen but complete for one authenticated, TLS-protected submission; `net/http` covers the Chat webhook. A third-party mail package would add a dependency for features (HTML parts, attachments, pooling) this tool must not use.

For this ticket Daniel asked Claude to follow its own proposals and to open the pull request when done, and his standing instruction is that review findings are settled by the Fable review's recommendation. Claude proposed these decisions to him in the session that started UC-15; they are accepted on that delegated approval, with a note at the top of the pull request that lands them. The decisions below are those proposals as corrected by the two Fable ADR reviews of UC-15.

## Decision

### Code and port

1. **Package.** The domain is `internal/notify`: the message and send types, the sanitiser, the message builders, the queue calls, the send job and the channel states. Adapters: `internal/notify/adapters/smtp`, `internal/notify/adapters/googlechat`, `internal/notify/adapters/sqlite` and `internal/notify/adapters/httpapi`. Domain code never imports `net/smtp`, `net/http` or `crypto/tls`; a new rule in `internal/archtest` enforces it, beside the adapter rule of 0001 §1.
2. **The `Notifier` port.** One `Notifier` per channel, `email` or `chat`. It reports its channel and its non-secret target (decision 4). The domain builds the whole message as pure functions: for email the RFC 5322 bytes (headers, RFC 2047 subject, quoted-printable body), for Chat the JSON body. `Send(ctx, delivery)` only transports them: a `Delivery` carries those bytes and, for email, the recipients. For email, `Send` also returns the recipients the server refused with a 5xx (decision 6), with or without an error. It returns a nil error only when the server accepted the message. Its errors carry text built from fixed phrases and status codes only (decision 7) and say whether a retry can help. A channel whose variables are not set has no `Notifier`; the domain treats it as "not configured".

### Configuration

3. **Variables** (read at start; a bad value stops the start with a `VarError` that never quotes it, as the other variables do):
   - `SMTP_HOST`: a host name or IP literal. Empty means email is not configured; any other `SMTP_*` variable set while it is empty is an error.
   - `SMTP_TLS`: `starttls` (default) or `tls`. `starttls` requires the server to offer STARTTLS and refuses to send otherwise; `tls` opens TLS on connect. There is no unencrypted mode. TLS is at least 1.2, verifies the certificate against the system roots for `SMTP_HOST`, and has no option to skip verification.
   - `SMTP_PORT`: 1–65535; default 587 for `starttls`, 465 for `tls`.
   - `SMTP_USERNAME` and `SMTP_PASSWORD`: both or neither. With them, the adapter authenticates only after TLS is up, with `AUTH PLAIN` when the server offers it, else `AUTH LOGIN`; a server that offers neither fails the attempt permanently. `SMTP_PASSWORD` is a `config.Secret`.
   - `SMTP_FROM`: required when `SMTP_HOST` is set; one address with the syntax of `ALLOWED_EMAILS` (0007 §1). It is the envelope sender and the `From` address.
   - `GOOGLE_CHAT_WEBHOOK_URL`: empty means Chat is not configured. Otherwise it must be `https://chat.googleapis.com/v1/spaces/<space>/messages`, the host compared ignoring ASCII case, the path not percent-encoded, where `<space>` is 1–64 letters, digits, `-` or `_`; with exactly the query parameters `key` and `token`, once each and not empty; no user info, no fragment, no port other than 443. It is a `config.Secret`: the key and the token are credentials.
4. **Targets.** What Settings and the API show of a channel: for email, `SMTP_HOST:SMTP_PORT · SMTP_FROM`; for Chat, `space <space>`. Neither ever holds the password, the key, the token or the full webhook URL.

### Outbound calls

5. **Google Chat.** The adapter owns one `http.Client`: a 15 s timeout, proxy from the environment as Go's default transport does, Go's default TLS settings, and no redirect followed (a 3xx fails the attempt permanently). It POSTs the body of decision 16 with `Content-Type: application/json; charset=UTF-8`, and reads at most 4 KiB of the answer, which it discards. A 2xx is success; 408, 429, 5xx, a network error and a time-out can be retried; any other status fails permanently.
6. **SMTP.** The adapter dials with a 10 s connect timeout and sets one deadline on the connection for the whole session: the earlier of the context's deadline and 60 s; cancelling the context closes the connection. `EHLO` names the host of `PUBLIC_URL`. A message goes as one transaction with one `RCPT TO` per recipient.
   - A recipient refused with a 5xx is left out and returned to the domain, which records it in `skipped_recipients` with its reply code; the message goes to the rest. When no recipient is accepted, the attempt fails permanently. A 4xx on any `RCPT` ends the transaction before `DATA`, and the attempt can be retried.
   - Permanent: no STARTTLS offered under `starttls`, a certificate that fails verification, no usable AUTH mechanism, a 5xx reply to `AUTH`, `MAIL` or `DATA`. Retried: a dial or I/O error, a TLS handshake I/O error, a time-out, a 4xx reply.
7. **Error text.** An adapter never wraps a Go error whose text may hold the request URL (`*url.Error`) or the credentials. Its error text is a fixed phrase for the step that failed (`chat: request failed: timeout`, `smtp: STARTTLS not offered`, …), plus the HTTP status code, or the SMTP reply code and the enhanced status code (kept only when it matches `d.d{1,3}.d{1,3}` at the start of the reply text); the rest of the SMTP reply text is never kept, since it often echoes a recipient. Before the handler stores `notification_sends.last_error`, the text goes through `jobs.ScrubURLs`, then `secretfilter.Text` (no exemptions; the fixed text `error text withheld` when the filter fails), then a cut to 1 KiB, as 0006 §7 and 0012 §13 do for job errors.

### Storage

8. **Tables** (migration `0011_notifications.sql`, STRICT, times as Unix milliseconds per 0005 §1):
   - `notifications`: `id`, `kind` (text: `test` now; `cve`, `queue_full`, `report` and `admin` for later tickets, checked by the domain, not by a `CHECK`, so a new kind needs no migration), `title`, `severity` (`critical`, `high`, `medium` or `low`, 0001 §8, or NULL), `project` (or NULL), `summary`, `link_path` (or NULL), `created_at`, `created_by` (an email, or NULL for the system).
   - `notification_sends`: `id`, `notification_id` (foreign key, `ON DELETE CASCADE`), `channel` (`CHECK` `email` or `chat`), `recipients` (JSON array of emails; `[]` for Chat), `skipped_recipients` (JSON array of `{"email", "reason"}`, filled at send time; `reason` is `not_allowed`, `invalid` or the SMTP reply code), `state` (`CHECK` `queued`, `retrying`, `sent`, `failed` or `skipped`), `attempts`, `last_error` (or NULL), `created_at`, `updated_at`, `finished_at` (or NULL).
   - Indexes: on `notification_id`; a partial index on `(channel, updated_at DESC, id DESC) WHERE state IN ('sent', 'retrying', 'failed')` for the channel state; a partial index on `(channel) WHERE state IN ('queued', 'retrying')` for `pending` (decision 18).
   - Rows are kept until a later ADR sets their retention (SU-12), like finished job rows (0006 §9).
9. **What a send's states mean.** `queued`: no attempt has finished. `retrying`: an attempt failed and another is due. `sent`: the server accepted it. `failed`: no attempt is left, the failure was permanent, or the job was cancelled. `skipped`: no recipient was left at send time (decision 13). `sent`, `failed` and `skipped` are final and never change.

### Queueing and sending

10. **The queue call.** `Queue(ctx context.Context, n Notification, recipients []string) (int64, error)`, where `Notification` is `{Kind, Title, Severity, Project, Summary, LinkPath, CreatedBy string}`.
    - It runs inside the caller's `Write` with its context (0005 §2), as `jobs.Enqueue` does, so a notification is queued in the same transaction as what caused it (0004 §5). It returns the notification's id; a caller that needs to find the sends later (the delivery panel of UC-24) stores that id in its own row.
    - It does not run the secret filter. A caller passes only fixed text, or text that already passed `secretfilter` (0003 §5).
    - Text is never refused for length or encoding, so a long title cannot roll back the caller's own rows: invalid UTF-8 becomes U+FFFD, and `title` (200 bytes), `project` (400 bytes) and `summary` (4,000 bytes) are each cut at a rune boundary, ending in `...` when cut. Each bound includes the `...`. A caller builds the title from fixed text plus data, so it is never empty. `Queue` returns an error only for an unknown kind, an empty title, a severity outside the four values, a bad `link_path` (decision 16), a recipient `NormalizeEmail` refuses, more than 50 recipients after deduplication, or a store or `Enqueue` error. Validation runs before any row is written; after a store or `Enqueue` error the caller must return that error from its `Write`, which rolls everything back.
    - It creates one send per configured channel: email only with at least one recipient, Chat whenever configured. Each send queues one `notify.send` job whose payload is `{"send_id": N}`. With no configured channel it stores the notification and no send.
11. **The test call.** `QueueTest(ctx, channel, adminEmail) (int64, error)` opens its own `Write`, stores the test notification (decision 17) and one send on that channel only, and enqueues it with `jobs.UniqueKey("test:" + channel)`; it returns the send id. `jobs.ErrAlreadyActive` rolls the `Write` back and is answered `409 duplicate`; a channel with no `Notifier` is refused before the `Write`.
12. **The `notify.send` job kind.** Retry delays 1, 5 and 15 min, so 4 attempts (0001 §12, 0006 §4); 2 running at once; 90 s per attempt. Its `OnFailed` hook, for `ReasonFailed` and `ReasonCancelled` alike, sets the send `failed` with the job's last error (scrubbed as in decision 7), `attempts` from `job.Attempt`, `updated_at` and `finished_at`, only when the send is not already final (0006 §3).
13. **One attempt.** The handler:
    1. loads the send and its notification; a final send returns at once (0006 §1);
    2. fails permanently with `channel not configured` if the channel has no `Notifier` now;
    3. for email, checks each recipient with `Allowlist.ReceivesMail` (0012 §3) and against the address syntax of decision 15; those refused are recorded in `skipped_recipients` (`not_allowed` or `invalid`). With none left, the send becomes `skipped` and the job succeeds;
    4. sanitises and builds the message (decisions 14–16); if the sanitiser or a builder fails, nothing is sent and the job fails permanently with a fixed phrase (`sanitiser failed`, `message too large`);
    5. calls `Send`. On success, one `Write` sets the send `sent`, its attempts, the recipients the server refused, `updated_at` and `finished_at`. On failure, one `Write` records the attempts, `last_error` and `skipped_recipients`; it sets the state `retrying` when another attempt is due (`job.Attempt < job.MaxAttempts` and the error is not permanent) and leaves the state alone otherwise, so the hook makes it `failed`. The handler returns the error, marked permanent when the adapter says no retry can help. Each attempt checks and tries every stored recipient again, and its `Write` replaces `skipped_recipients` with that attempt's list.

    The handler's state `Write`s run under `context.WithoutCancel` of its context with a 5 s limit, as the scheduler's finish does. If the `sent` `Write` fails, the handler returns that error, not marked permanent: the job is retried and the message may go twice. It never returns nil while the send is not final. If the `retrying` `Write` fails, it still returns the send error; the hook brings the row up to date.

    A message the server accepted can be sent again when its acceptance was not seen (a lost SMTP reply, a Chat time-out after Google accepted it) or not recorded (a failed `sent` `Write`, a lost finish, 0006 Consequences).

### Sanitiser and rendering

14. **The sanitiser** is a pure function of the text and `PUBLIC_URL`, applied to every field of the message (title, severity, project, summary) before building for either channel. It is single-pass over each field and uses no backtracking regular expression. It fails, with a fixed error text and no output, on invalid UTF-8, on a field over 16 KiB, or when `PUBLIC_URL` is not in its canonical form `https://host[:port]`.
    - **Normalising.** Each field is put in NFKC (`golang.org/x/text/unicode/norm`, already allowed in domain code); then every character in `unicode.Cf`, `unicode.Variation_Selector` or `unicode.Other_Default_Ignorable_Code_Point` is deleted. NFKC turns `…` into `...` and full-width forms into ASCII. After normalising, each field is cut again at a rune boundary to its queue-time bound (title 200, project 400, summary 4,000 bytes), since NFKC can expand text.
    - **Control characters.** In every field, C0 and C1 controls other than LF, and U+2028 and U+2029, become a space. In the one-line fields (title, severity, project) LF becomes a space too.
    - **Tokens.** The text is split into tokens at Unicode white space; the white space between tokens is kept as it is. Leading `(`, `<`, `[`, `{`, `"` and `'`, and trailing `.`, `,`, `;`, `:`, `!`, `?`, `)`, `>`, `]`, `}`, `"` and `'` are set aside and kept. Detection reads the whole token; the keep test reads the token without the punctuation set aside.
    - **A link** is a token that contains, anywhere in it:
      - `://` or `\\`;
      - `www` followed by a dot, `www` matched ignoring ASCII case;
      - one of the schemes `http:`, `https:`, `mailto:`, `tel:`, `sms:`, `callto:`, `sip:`, `sips:`, `skype:`, `facetime:`, `ftp:`, `file:`, `data:`, `blob:`, `javascript:`, `vbscript:`, `xmpp:`, `geo:`, `magnet:`, `news:`, `webcal:` or `intent:`, matched ignoring ASCII case;
      - an `@` followed by a dotted name (an email address);
      - a dotted name: two or more labels of letters and combining marks (Unicode L and M), digits and `-`, whose last label is 2–63 letters and combining marks or starts with `xn--`;
      - an IPv4 literal (four dot-separated groups of digits), or `[` followed by hex digits and `:` (an IPv6 literal).

      A dot here is `.`, U+2024, U+3002, U+FE52, U+FF0E or U+FF61.
    - **Kept links.** A link is kept only if the token equals `PUBLIC_URL` (its canonical form from config; scheme and host compared ignoring ASCII case) followed by nothing, by `/`, or by a path that passes the `link_path` rule of decision 16. It is compared as a string and never parsed, so a kept link has no user info, port, query, fragment, `%`, backslash or character outside ASCII letters, digits, `/`, `-`, `_` and `.`. Every other link, including the host of `PUBLIC_URL` written without a scheme or with an explicit port, a second URL after an on-origin one, and every look-alike host that only starts with its text, becomes `[link removed]`.
    - So file names such as `main.go` are removed too: the rule fails closed rather than keep a list of top-level domains.
15. **Email.**
    - Plain text only: `Content-Type: text/plain; charset=utf-8`, `Content-Transfer-Encoding: quoted-printable`, `MIME-Version: 1.0`.
    - Headers: `From: Ops Copilot <SMTP_FROM>`; `To:` the recipients left after decision 13.3, one address per folded line; `Subject: [Ops Copilot] <title>`, built from the sanitised one-line title cut again to 200 bytes, as RFC 2047 Q-encoded words of at most 75 bytes when not ASCII, folded at 78 bytes where a fold point exists and never over 998; `Date`; `Message-ID: <notify-<send id>.<notification created_at ms>@<host of PUBLIC_URL>>`, the same on every attempt so a mail server can drop a duplicate; `Auto-Submitted: auto-generated`.
    - No header carries a CR or LF from data: the subject comes from the sanitised one-line title, and a recipient is used only if it matches the address syntax of `ALLOWED_EMAILS` (0007 §1), which admits no control character, space, comma, quote or angle bracket; any other is skipped at send time and recorded.
    - Body: the title, `Severity:` and `Project:` lines when set, a blank line, the summary, a blank line and the link.
16. **The link and the Chat card.**
    - `link_path` is validated at queue time: it starts with `/`, holds only ASCII letters, digits, `/`, `-`, `_` and `.`, has no `//` and no `.` or `..` segment, and is at most 200 bytes. The link is `PUBLIC_URL + link_path`, added after sanitising.
    - The Chat body is one `cardsV2` card with `fallbackText` the title and no `text`: header title the title, header subtitle `severity · project` (the parts that are set), one text paragraph with the summary, and one button "Open in Ops Copilot" whose `openLink` URL is the link (JSON-encoded, not HTML-escaped). Every text field is HTML-escaped after sanitising, so neither Chat's HTML subset nor its `<url|text>` link syntax can be injected. The JSON is encoded with `SetEscapeHTML(false)`; a body over 32,000 bytes (Chat's limit) fails permanently.
17. **The test message.** Kind `test`, title `Test notification`, summary `This is a test message from Ops Copilot, sent from Settings by an admin.`, link path `/settings`, no severity or project, `created_by` the admin's email. For email it goes to the admin who asked, on email only; for Chat to the space, on Chat only.

### API and screen

18. **Routes** (behind the `/api` guard of 0007 §6; errors use its envelope and existing codes):
    - `GET /api/notifications/channels`, any member: both channels, email first, each with `channel`, `configured`, `target` (null when not configured), `state`, `failed_attempts`, `last_at` and `pending`, plus `display_tz`. `state` comes from the channel's latest send in `sent`, `retrying` or `failed`: `working`, `retrying` (with `failed_attempts` the number of attempts that failed so far) or `failed`; `none` when there is none; `not_configured` when the channel has no `Notifier`. `last_at` is that send's `updated_at` (RFC 3339, UTC), or null. `pending` is true when the channel has a send in `queued` or `retrying`.
    - `POST /api/notifications/test`, admins only (0002 §3; `403 forbidden` for a member): a JSON body of at most 64 KiB, unknown fields refused, `{"channel": "email" | "chat"}`. `202` with `{"send_id": N}`. `400 bad_request` for a bad body or channel; `413 too_large` for a body over the bound (0012 §4); `409 duplicate` (0012 §8) when the channel is not configured, or when a test send on it is still `queued` or `retrying`.
    - No answer and no log line holds `SMTP_PASSWORD`, the webhook URL, its key or token, a recipient list or message text.
19. **Settings.** The Notifications panel shows, to every member, each channel with its name, its target and a pill: Working, Retrying (with the failed-attempt count), Failed, No sends yet or Not configured. Admins see "Send test" on each configured channel; members do not. While any channel is `pending`, the panel refreshes every 5 s. The "Recipients for the Unassigned project" field (0012 §15) sits in the same panel, for admins.

## Consequences

**Easier:**

- UC-16, UC-21, UC-22 and UC-24 queue a notification with one call inside their own transaction, and the delivery panel of UC-24 reads `notification_sends` as it is.
- What reaches a mailbox or a Chat space is fixed by pure, testable functions; a look-alike host, a bare domain or a second URL glued to an on-origin one cannot become a link, and a header cannot be injected.
- No new dependency; the SMTP password and the webhook credentials stay in `config.Secret` and never reach the database, an answer or a log line.

**Harder:**

- The sanitiser removes harmless file names and abbreviations that look like domains (`main.go`, `Node.js`) and any on-origin link with a query; notification text is short, and the full text stays in the UI.
- Phone numbers, dates and street addresses that mobile mail clients link themselves are not removed, and a single-label host with no scheme is not a link.
- A server that only offers unencrypted SMTP, or authentication other than `PLAIN` and `LOGIN` (OAuth only), cannot be used; an SMTP server with a private CA works only through `SSL_CERT_FILE`.
- The Chat target shows the space id, not the space's display name, which the webhook URL does not carry.
- A message the server accepted can be sent twice when its acceptance was not seen or not recorded; the stable `Message-ID` lets mail servers drop the copy.
- Notification rows hold recipient emails until retention lands (SU-12).
