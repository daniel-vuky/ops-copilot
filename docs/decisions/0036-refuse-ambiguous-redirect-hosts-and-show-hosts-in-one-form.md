# 36. Refuse ambiguous redirect hosts and show hosts in one form

Date: 2026-12-26

## Status

Accepted

Amends [0011](0011-set-conventions-for-the-oauth-server.md) §8 (how the redirect host is shown) and §9 (`client_name`; its redirect URI rules through 0034 §3), and [0034](0034-show-a-page-for-authorization-errors-of-unproven-clients.md) §3 (which redirect URIs are registered). Clarifies 0011 §5 and §11 to §14. Applies [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §9 and §10 and [0014](0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) §9 and §11 without changing them.

## Context

Anyone may register a client (0002 §9). When a person is asked to allow it, the only facts on the consent page that the client does not simply claim are the redirect host and the mark "(this computer)" (0011 §8). 0034 calls the consent page and its host line the only defence against a stranger's app that someone is tricked into allowing. [SU-28 #76](https://github.com/daniel-vuky/ops-copilot/issues/76) lists where that line, or the name above it, can mislead:

- The host is shown as registered. `cIaude.example.test`, with a capital `I`, can be read as `claude.example.test`. A browser goes to the lower-case name in any case.
- A browser reads a host whose last label is a number as an IPv4 address (WHATWG URL Standard, "ends in a number"). `https://2130706433/`, `https://0x7f.1/` and `https://127.1/` all go to 127.0.0.1. The page shows them as they are, which tells a person nothing, and without "(this computer)".
- The mark is given only to the exact texts `127.0.0.1`, `::1` and `localhost`. With `https`, `LOCALHOST`, `127.0.0.2` and `[::ffff:127.0.0.1]` are accepted and go to the person's own computer, unmarked. So do `0.0.0.0` and `[::]` on Linux and macOS.
- A redirect URI may hold characters that RFC 3986 does not allow in a URI, such as a space, `"`, `<`, `\` or a letter outside ASCII. Programs disagree on how to read them.
- A `client_name` of spaces only leaves an empty line where the page should say that the app gave no name. A line or paragraph separator (U+2028, U+2029) is accepted, although 0011 §9 refuses control characters such as the line feed.

The ticket also asks to make three sentences of 0011 plain. They describe what the code does already.

Daniel left the choices of this ticket to the Fable review, in advance (2026-12-26).

### Option A: refuse what is ambiguous, and show the rest in one form (chosen)

- Pro: the page shows a name or an address that a person can read, and the browser goes to exactly that.
- Pro: no client in ordinary use registers such a host or character. No top-level domain is a number.
- Con: registration has more rules.

### Option B: accept everything, and translate it for display

- Pro: no registration is refused that is accepted today.
- Con: the server would have to read hosts exactly as every browser does. Each difference is a page that shows a wrong host.

### Option C: lower-case what is registered

- Pro: one form everywhere, stored as well as shown.
- Con: matching is exact (0011 §5.3), so a client that sends the URI it registered would no longer match, and RFC 7591 clients expect their own values back.

## Decision

1. **Hosts that are numbers (amends 0034 §3).** When the last label of a host name is a number, the host must be an IPv4 address in its usual form: four decimal numbers from 0 to 255 joined by dots, with no leading zero. Any other such host is refused. A label is a number when it holds only decimal digits, or is `0x` or `0X` followed by zero or more hexadecimal digits. This is the test of the URL Standard, so what a browser would turn into an address is either already in the usual form or refused. IPv6 addresses in brackets are accepted as in 0034 §3.
   - The unspecified address is refused as well: `0.0.0.0`, and `::` in any spelling, also IPv4-mapped (`::ffff:0.0.0.0`). Nothing may be sent to it (RFC 1122 §3.2.1.3, RFC 4291 §2.5.2), and Linux and macOS take it as the computer itself.
2. **Characters of a redirect URI (amends 0034 §3).** Every byte of a redirect URI is one that RFC 3986 §2 allows in a URI: a letter or digit of ASCII, one of `-._~`, one of `:/?#[]@!$&'()*+,;=`, or `%`. Any other byte is refused. Every `%` is followed by two hexadecimal digits (RFC 3986 §2.1). The other rules of 0034 §3 still apply, so a `#` stays refused.
3. **How a redirect host is shown (amends 0011 §8).** The consent page and the list of connections (0014 §9) show the host in lower case. "(this computer)", and `loopback` in that list, mark a host that is, in any letter case, `localhost`, or an address that is a loopback address: 127.0.0.0/8, `::1` in any spelling, or an IPv4-mapped IPv6 address (`::ffff:0:0/96`) whose IPv4 address is in 127.0.0.0/8, such as `[::ffff:127.0.0.1]` or `[::ffff:7f00:1]`.
   - An IPv6 address is shown as written, in lower case, not in its short form.
   - This is for display only. Redirect URIs are stored, returned, matched and redirected to as written, and the hosts allowed with `http`, and the free port, stay those of 0034 §3 and 0011 §5.3.
4. **`client_name` (amends 0011 §9).** Line and paragraph separators (Unicode Zl and Zp) are refused, like control and format characters. A name made only of space characters (Unicode Zs) counts as no name: nothing is stored, and the answer leaves `client_name` out. Any other name is kept as sent.
5. **Clients registered before.** Nothing stored is checked again or changed. Decision 3 applies to them when they are shown. Clients that never completed an authorization are deleted within about 24 hours (0011 §10). A client that a person has allowed keeps what it registered: a numeric host in another form is still shown as registered, in lower case, without the mark, and a name of spaces only still leaves an empty line on the consent page.
6. **The wording of 0011 (clarifies it; the code does not change).**
   - §5, §11, §12 and §14: a parameter the server reads that is sent more than once is refused, not read as its first or last value (RFC 6749 §3.1, §3.2). At `/oauth/authorize` the answer is that of the check the parameter belongs to; for `client_id` it is the page "This request can't be completed". At `/oauth/token` and `/oauth/revoke` it is `invalid_request`. `client_id`, `client_secret`, `grant_type` and the `token` of a revocation are checked before the client authenticates; the parameters of a grant (`code`, `redirect_uri`, `code_verifier`, `resource`, `refresh_token`, `scope`) after, so for those a failed authentication answers `invalid_client` first.
   - §11: `redirect_uri` is always required in a code exchange, because it is always required at authorization (§5.3).
   - §13: a confidential client may send its secret by `client_secret_basic` or by `client_secret_post`, also when it registered the other of the two. It may not use both in one request.

## Consequences

**Easier:**

- For a client registered from now on, the host line is a lower-case name or an address, never a number a browser would translate, and a redirect to a loopback address or `localhost` says so.
- A redirect URI registered from now on holds only the characters of RFC 3986.

**Harder:**

- A client that registers a numeric host in another form, or a URI with a raw space, a lone `%` or a letter outside ASCII, now gets `invalid_redirect_uri`. It must write the address in its usual form and percent-encode the rest.
- These still register, and are for the person to notice:
  - letters that look alike in lower case, such as `l` and `1`, and `xn--` names, which are shown in that ASCII form;
  - a name that starts like an address or a known site, such as `127.0.0.1.example.test` or `claude.ai.example.test`;
  - a public name whose DNS record points at a loopback address: the server resolves nothing;
  - a `client_name` made only of other invisible characters, such as U+3164 or U+2800. No complete definition of "invisible" exists.
- A client that leaves `redirect_uri` out of the code exchange, as drafts of OAuth 2.1 allow, gets `invalid_grant`, as before.
- `localhost` names such as `app.localhost`, which many browsers also send to the person's own computer, are not marked. The host line shows them in full.
- A client registered before with characters that decision 2 refuses keeps its exact redirect URI, but loses the free port on a loopback one (0011 §5.3), because that comparison applies the registration rules.
- The other follow-ups of the OAuth review stay in [SU-28 #76](https://github.com/daniel-vuky/ops-copilot/issues/76).
