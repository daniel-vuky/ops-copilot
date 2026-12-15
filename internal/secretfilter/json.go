package secretfilter

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

// The JSON entry of ADR 0012 §10: one streaming pass over the tokens of the
// document, written back compact with the keys in their order and the
// numbers as their text.

// wholeValueMarker replaces the whole value of a secret-named key
// (ADR 0012 §10): a string, an object or an array, and a number under a key
// whose last segment names a credential (ADR 0013 §6).
const wholeValueMarker = `"[REDACTED:secret]"`

// jsonStages are the stage lists the JSON filter runs on the strings of a
// document (ADR 0012 §10).
type jsonStages struct {
	// values filters a string value as free text: the stages of Text.
	values []stage
	// identifiers filters the value of an identifier field: the stages of
	// Text without the entropy rule.
	identifiers []stage
	// keys filters an object key: every stage of Text (ADR 0013 §6).
	keys []stage
}

// defaultJSONStages are the stage lists JSON runs.
var defaultJSONStages = jsonStages{
	values:      textStages,
	identifiers: withoutKinds(textStages, highEntropyStage.kind),
	keys:        textStages,
}

// withoutKinds returns a copy of stages without the stages of the given
// kinds, in the same order.
func withoutKinds(stages []stage, kinds ...string) []stage {
	out := make([]stage, 0, len(stages))
	for _, st := range stages {
		keep := true
		for _, k := range kinds {
			keep = keep && st.kind != k
		}
		if keep {
			out = append(out, st)
		}
	}
	return out
}

// JSON filters the JSON document raw and returns it with every match
// replaced by [REDACTED:<kind>] (ADR 0012 §10 and §11, ADR 0013 §2 and §6).
//
//   - The document is rewritten in one streaming pass (json.Decoder.Token
//     with UseNumber): the keys keep their order, numbers keep their text,
//     nothing is HTML-escaped and the output is compact.
//   - The value of a secret-named key (wholeKeyName: any byte that is not
//     an ASCII letter or digit splits the key's segments, ADR 0013 §2) is
//     replaced whole with "[REDACTED:secret]" when it is a string, an
//     object or an array, and when it is a number and the key's last
//     segment names a credential (ADR 0013 §6: password, pin, otp, key,
//     but not token_ttl, max_tokens or session_id); booleans and null
//     stay.
//   - Object keys are filtered as free text with every stage of Text and
//     the same Options (ADR 0013 §6): under ToolOutput a 40-hex key keeps
//     its exemption, as in text; Identifiers match values only. A token, a
//     connection string password or a key=value secret written in a key is
//     masked; a key is never replaced for being secret-named itself.
//   - Every other string is filtered as free text, with the stages of Text
//     and the same Options. Decoded strings hold no JSON escapes.
//   - With o.ToolOutput, a string whose dotted key path ends with one of
//     o.Identifiers, on whole segments, skips the entropy rule only. Array
//     elements add no segment, and a literal dotted key matches the same
//     path. The path holds the keys as filtered, as a second pass reads
//     them.
//
// Input over MaxInput, invalid JSON, a document holding no value, data
// after the value and nesting deeper than 10,000 levels (the decoder's
// limit, which json.Valid shares) answer ErrInput; any other failure, a
// recovered panic included, answers ErrInternal. On error the output is nil
// (ADR 0012 §12).
func JSON(raw []byte, o Options) ([]byte, error) {
	return filterJSON(raw, o, &defaultJSONStages)
}

// filterJSON is JSON with its stage lists as a parameter. It recovers a
// panic from any stage or from the walk as ErrInternal.
func filterJSON(raw []byte, o Options, stages *jsonStages) (out []byte, err error) {
	if len(raw) > MaxInput {
		return nil, ErrInput
	}
	defer func() {
		if recover() != nil {
			out, err = nil, ErrInternal
		}
	}()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	w := jsonWriter{o: o, stages: stages, out: make([]byte, 0, len(raw))}
	if o.ToolOutput {
		w.identifiers = nonEmpty(o.Identifiers)
	}
	for {
		tok, terr := dec.Token()
		if terr != nil {
			// Invalid or truncated JSON, or no value at all: the input is
			// bytes.Reader, so every error comes from the input.
			return nil, ErrInput
		}
		w.token(tok)
		if w.done() {
			break
		}
	}
	if _, terr := dec.Token(); !errors.Is(terr, io.EOF) {
		return nil, ErrInput // a second value or trailing data
	}
	return w.out, nil
}

// nonEmpty returns the non-empty identifiers, or nil when there are none:
// an empty identifier would match no path, so it is dropped.
func nonEmpty(ids []string) []string {
	var out []string
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// The bits of a container frame in jsonWriter.frames.
const (
	frameObject   uint8 = 1 << iota // the container is an object
	frameKey                        // the object's next token is a key or '}'
	frameNonEmpty                   // the container holds a value already
)

// jsonWriter writes the filtered document token by token. Its memory is the
// output, one byte per open container, and, when identifiers apply, the
// dotted key path and one int32 per key on it.
type jsonWriter struct {
	o      Options
	stages *jsonStages
	out    []byte
	// frames holds one frame per open container, innermost last.
	frames []uint8
	// skip is the depth of the secret object or array being skipped, 0 when
	// none is.
	skip int
	// secret reports that the next value is under a secret-named key, and
	// number that a number there is replaced too (ADR 0013 §6).
	secret, number bool
	// identifiers are the non-empty Options.Identifiers when ToolOutput is
	// set, otherwise nil, in which case path and keyStarts stay empty.
	identifiers []string
	// path is the dotted key path of the next value, its keys as filtered;
	// keyStarts holds, for each key on it, the length of path before that
	// key. The keys on it are disjoint parts of the input, each marker
	// standing for at least one byte, so path stays under 30 × MaxInput
	// (see pos32).
	path      []byte
	keyStarts []int32
}

// done reports whether the top-level value is complete.
func (w *jsonWriter) done() bool { return len(w.frames) == 0 && w.skip == 0 }

// token writes one token of the document. The decoder has checked the
// grammar, so a '}' or ']' always closes an open container and a string
// token where an object expects a key is the key.
func (w *jsonWriter) token(tok json.Token) {
	if w.skip > 0 {
		w.skipToken(tok)
		return
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			w.openContainer('{', frameObject|frameKey)
		case '[':
			w.openContainer('[', 0)
		case '}':
			w.closeContainer('}')
		default:
			w.closeContainer(']')
		}
	case string:
		if n := len(w.frames); n > 0 && w.frames[n-1]&frameKey != 0 {
			w.key(t)
			return
		}
		w.beginValue()
		w.stringValue(t)
		w.endValue()
	case json.Number:
		w.beginValue()
		if w.secret && w.number {
			w.out = append(w.out, wholeValueMarker...)
		} else {
			w.out = append(w.out, t...)
		}
		w.endValue()
	case bool:
		w.beginValue()
		if t {
			w.out = append(w.out, "true"...)
		} else {
			w.out = append(w.out, "false"...)
		}
		w.endValue()
	case nil:
		w.beginValue()
		w.out = append(w.out, "null"...)
		w.endValue()
	default:
		panic("secretfilter: unexpected JSON token") // recovered as ErrInternal
	}
}

// openContainer writes the start of an object or array, or the marker that
// replaces it whole under a secret-named key, in which case its tokens are
// skipped.
func (w *jsonWriter) openContainer(delim byte, frame uint8) {
	w.beginValue()
	if w.secret {
		w.out = append(w.out, wholeValueMarker...)
		w.skip = 1
		return
	}
	w.out = append(w.out, delim)
	w.frames = append(w.frames, frame)
}

// closeContainer writes the end of the innermost object or array and ends
// it as a value.
func (w *jsonWriter) closeContainer(delim byte) {
	w.out = append(w.out, delim)
	w.frames = w.frames[:len(w.frames)-1]
	w.endValue()
}

// skipToken reads one token of a secret object or array, already written
// as its marker, and ends the value when its container closes.
func (w *jsonWriter) skipToken(tok json.Token) {
	switch tok {
	case json.Delim('{'), json.Delim('['):
		w.skip++
	case json.Delim('}'), json.Delim(']'):
		w.skip--
		if w.skip == 0 {
			w.endValue()
		}
	}
}

// key writes an object key, filtered with the key stages and the call's
// Options (ADR 0013 §6), and its colon, and records whether the key is
// secret-named, whether a number under it is replaced, and where it puts
// the path. The name rule reads the key as it is, not as filtered. The path
// reads it as filtered, as a second pass over the output reads it, so a
// literal dotted key whose last segment a first pass masked is no
// identifier on either pass (it masks more, and a second pass changes
// nothing).
func (w *jsonWriter) key(k string) {
	n := len(w.frames) - 1
	if w.frames[n]&frameNonEmpty != 0 {
		w.out = append(w.out, ',')
	}
	w.frames[n] &^= frameKey
	fk := applyStages(k, w.o, w.stages.keys)
	w.out = appendJSONString(w.out, fk)
	w.out = append(w.out, ':')
	c := wholeKeyName(k)
	w.secret, w.number = c.secret, c.number
	if w.identifiers != nil {
		w.keyStarts = append(w.keyStarts, pos32(len(w.path)))
		if len(w.path) > 0 {
			w.path = append(w.path, '.')
		}
		w.path = append(w.path, fk...)
	}
}

// stringValue writes a string value: the marker under a secret-named key,
// otherwise the string filtered as free text, without the entropy rule for
// an identifier.
func (w *jsonWriter) stringValue(s string) {
	if w.secret {
		w.out = append(w.out, wholeValueMarker...)
		return
	}
	stages := w.stages.values
	if w.isIdentifier() {
		stages = w.stages.identifiers
	}
	w.out = appendJSONString(w.out, applyStages(s, w.o, stages))
}

// isIdentifier reports whether the path of the next value ends with one of
// the identifiers on whole segments: it is the identifier, or ends with '.'
// and the identifier. A literal dotted key thus matches like nested keys.
func (w *jsonWriter) isIdentifier() bool {
	for _, id := range w.identifiers {
		p := len(w.path) - len(id)
		if p >= 0 && string(w.path[p:]) == id && (p == 0 || w.path[p-1] == '.') {
			return true
		}
	}
	return false
}

// beginValue writes the comma before an array element. In an object the
// comma comes before the key.
func (w *jsonWriter) beginValue() {
	if n := len(w.frames); n > 0 && w.frames[n-1]&(frameObject|frameNonEmpty) == frameNonEmpty {
		w.out = append(w.out, ',')
	}
}

// endValue closes a value: the next value is no longer under its key, the
// container holds a value, and an object expects its next key, the value's
// key leaving the path.
func (w *jsonWriter) endValue() {
	w.secret, w.number = false, false
	n := len(w.frames)
	if n == 0 {
		return
	}
	w.frames[n-1] |= frameNonEmpty
	if w.frames[n-1]&frameObject == 0 {
		return
	}
	w.frames[n-1] |= frameKey
	if w.identifiers != nil {
		last := len(w.keyStarts) - 1
		w.path = w.path[:w.keyStarts[last]]
		w.keyStarts = w.keyStarts[:last]
	}
}

// AppendJSONString appends s to dst as a JSON string with its quotes,
// exactly as JSON writes the strings of a document, so a caller can tell how
// long a string will be in its output (ADR 0021 §12 and §13). It does not
// filter s.
func AppendJSONString(dst []byte, s string) []byte {
	return appendJSONString(dst, s)
}

// appendJSONString appends s to dst as a JSON string. It escapes '"', '\'
// and control characters only (no HTML escaping), and writes a byte that is
// not valid UTF-8 as U+FFFD, so the output is always valid JSON.
func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				dst = append(dst, s[start:i]...)
				dst = utf8.AppendRune(dst, utf8.RuneError)
				start = i + 1
			}
			i += size
			continue
		}
		if c >= 0x20 && c != '"' && c != '\\' {
			i++
			continue
		}
		dst = append(dst, s[start:i]...)
		switch c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\n':
			dst = append(dst, `\n`...)
		case '\r':
			dst = append(dst, `\r`...)
		case '\t':
			dst = append(dst, `\t`...)
		default:
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		}
		i++
		start = i
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}
