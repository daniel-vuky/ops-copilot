package knowledge

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxNameBytes is the most bytes a cleaned name keeps (ADR 0008 §6).
const maxNameBytes = 255

// typesByExt maps a lower-case extension, without its dot, to its type.
var typesByExt = map[string]Type{
	"md":       TypeMarkdown,
	"markdown": TypeMarkdown,
	"pdf":      TypePDF,
	"docx":     TypeDOCX,
	"drawio":   TypeDrawio,
}

// TypeFromName returns the type named by raw's extension, the text after its
// last dot, compared without regard to ASCII case (ADR 0008 §6). It reads
// the raw client name, before CleanName. It returns ErrBadRequest for an
// empty name and ErrUnsupportedType for any other extension or none.
func TypeFromName(raw string) (Type, error) {
	if raw == "" {
		return "", ErrBadRequest
	}
	dot := strings.LastIndexByte(raw, '.')
	if dot < 0 {
		return "", ErrUnsupportedType
	}
	typ, ok := typesByExt[asciiLower(raw[dot+1:])]
	if !ok {
		return "", ErrUnsupportedType
	}
	return typ, nil
}

// asciiLower returns s with only its ASCII upper-case letters lowered, so a
// non-ASCII letter that Unicode folds to ASCII (U+212A KELVIN SIGN to "k")
// never matches an extension.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// CleanName returns the client's file name as it is kept for display (ADR
// 0008 §6): control characters removed, then cut to at most 255 bytes at a
// UTF-8 character boundary. It returns ErrBadRequest when raw is not valid
// UTF-8 or nothing is left.
func CleanName(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", ErrBadRequest
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxNameBytes))
	for _, r := range raw {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxNameBytes {
			break
		}
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return "", ErrBadRequest
	}
	return b.String(), nil
}
