// Package secretfilter holds the in-process secret filter of ADR 0003 §5 and
// ADR 0012 §10–12. It runs on alert payloads, tool results, reports and job
// error texts, and replaces each match with [REDACTED:<kind>].
//
// Text filters free text, and JSON filters a JSON document in one streaming
// pass, running the same stages on its strings (ADR 0012 §10). The kinds
// run as a fixed list of stages in the order of ADR 0012 §11; no stage
// replaces text that an earlier stage replaced, so replaced text is never
// matched again. The azure_key, connection_string and secret stages read
// the earlier stages' markers as context, as a second pass over the output
// would (ADR 0013 §4 and §5), so a second pass over the output of Text or
// JSON changes nothing (FuzzText, FuzzJSON and TestTextProperties check
// it), with two exceptions. Four rules keep the rest so:
//   - A known format that can end inside a run of letters and digits takes
//     the rest of that run (aws_access_key, newrelic_key), so no text glued
//     after its marker gains a left edge on a second pass.
//   - In a JSON key, or a quoted or bracketed key read whole, a run of
//     letters and digits glued to a marker is part of the marker's segment
//     (wholeKeyName), so a match that started inside a run (slack_webhook
//     in tokenhooks.slack.com/…) leaves no word a second pass reads.
//   - In such a key a marker closes the brackets open before it
//     (wholeKeyName), since it may stand for a closing bracket a value took
//     ([token=abc] pin 12 becomes [token=[REDACTED:secret] pin 12), so both
//     passes keep or drop the same digit segments.
//   - The identifier path of JSON holds its keys as filtered, as a second
//     pass reads them.
//
// The first exception is a URL cut by a later stage. Effect: a second pass
// replaces, with [REDACTED:connection_string], the text around the markers
// of the password of a scheme://user:password@ whose authority holds a
// secret or high_entropy marker; no other text changes, and a third pass
// changes nothing (TestTextURLCutByALaterStage). Cause, the only one: the
// user or the password held a byte that ends it ('/', '?', '#',
// whitespace, a quote or a backslash) inside text that the secret or
// high_entropy stage replaces (A://u:!<base64 with '/'>@h), so the first
// pass, whose connection_string stage runs before those stages, reads no
// URL there, and a second pass reads the URL with their marker in it.
//
// The second is a quoted Password= or Pwd= value of a connection string
// that the first pass leaves as markers beside other text, or as text that
// starts with a doubled quote. Effect: a second pass reads the value as the
// connection_string stage does (on its line, to a quote that is not
// doubled: a doubled quote stands for the quote) and replaces it whole
// with [REDACTED:connection_string]; when the value so read ends at a line
// end, the secret-key rule then replaces the text from there to its next
// quote of that kind that a backslash does not escape (or the end of the
// text) with [REDACTED:secret], which a further pass may read the same
// way. No other text changes, and the output is stable after at most one
// more pass per line end in it
// (TestTextConnectionStringValueTakenOnASecondPass). Causes, all of one
// kind: the connection_string stage, which runs first, takes the value's
// first line (a line end stops it) or none of it, and the secret-key rule,
// which reads no doubled quote, reads a backslash as an escape and reads on
// across lines, takes the rest but leaves text in it. That stage takes
// none of a value that starts at a line end, is a lone backslash, has no
// ';' before its key or after where that stage ends it, or lies inside an
// earlier Password= or Pwd= value that it read and did not take (it reads
// no key inside a value it read). The text left is:
//   - the text after the first quote of a doubled one, where the
//     secret-key rule ends the value (Server=h;Password="a, a line end,
//     then b""x"; keeps x on the first pass, ADR 0013 §7), also after a
//     quote it reads as escaped (password=" \"key'x""'";) or at the start
//     of the value, where that rule reads an empty value (a ;Pwd= value of
//     three apostrophes after key="password=""" on the same line, whose
//     key that rule replaces);
//   - the word of an authentication scheme before its marker, when a ';'
//     follows where the secret-key rule ends the value
//     (password="Digest \"";, or "Basic " before a line end).
//
// The connection_string stage would have to repeat the secret-key rule to
// avoid the second class.
//
// A stage runs its pattern on a piece of text only when one of its
// literals is present in it.
//
// Filter filters as Text does and gives a View, which keeps where each match
// was: a caller that shows a part of a text filters text wider than the
// part and takes the part with View.Slice, where a match on its edge shows
// as a whole marker (ADR 0021 §9). Cut shortens filtered text without
// splitting a marker, and AppendJSONString writes a string as JSON does, for
// a caller that must know its length there. Both live here because the
// marker's grammar and the form of a string in the output are this
// package's, and a copy elsewhere could drift from them.
//
// The filter fails closed (ADR 0012 §12): an input over MaxInput answers
// ErrInput, and any other failure, a recovered panic included, answers
// ErrInternal. An error never comes with output, and the error texts are
// fixed strings that never quote input.
//
// It is a pure domain package: the standard library only, no logger, no file
// system and no network (ADR 0001 §1, ADR 0012 §10), so it cannot log or send
// a matched value.
package secretfilter
