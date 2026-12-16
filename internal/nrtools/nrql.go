package nrtools

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxQueryBytes is the most bytes of a query Claude sends (ADR 0022 decision
// 3). The LIMIT line is added after the check.
const maxQueryBytes = 4000

// limitLine is added to a query that sets no LIMIT. It starts with a line end
// because the query may end in a line comment.
const limitLine = "\nLIMIT 100"

// prepared is a query that may be sent.
type prepared struct {
	// text is what to send: the query, with limitLine when limitAdded.
	text string
	// limitAdded says that limitLine was added.
	limitAdded bool
	// renames says that the word AS is in the query, so a result field may
	// have any name (ADR 0022 decision 6).
	renames bool
}

// prepareNRQL checks query against the rules of ADR 0022 decision 3 and adds
// LIMIT 100 where none stands outside every bracket. It reads the query once,
// and the first rule broken decides the text. Every error is a *UserError
// with a fixed text.
func prepareNRQL(query string) (prepared, error) {
	if len(query) > maxQueryBytes {
		return prepared{}, &UserError{Text: textQueryLong}
	}
	var (
		scan    = nrqlScanner{src: query}
		first   = true
		show    bool
		limit   bool
		renames bool
		closers []byte // the closing bracket of each open one, innermost last
	)
	for {
		tok, err := scan.next()
		if err != nil {
			return prepared{}, err
		}
		// These two come before the rule on the first token: their texts
		// say more of "DELETE FROM x".
		switch {
		case tok.isWord("DELETE"):
			return prepared{}, &UserError{Text: textQueryDelete}
		case tok.isMark(';'):
			return prepared{}, &UserError{Text: textQuerySemicolon}
		}
		if first {
			if !startsQuery(tok) {
				return prepared{}, &UserError{Text: textQueryStart}
			}
			first, show = false, tok.isWord("SHOW")
			continue
		}
		switch tok.kind {
		case tokenEnd:
			if len(closers) > 0 {
				return prepared{}, &UserError{Text: textQueryBrackets}
			}
			if show || limit {
				return prepared{text: query, renames: renames}, nil
			}
			return prepared{text: query + limitLine, limitAdded: true, renames: renames}, nil
		case tokenWord:
			limit = limit || len(closers) == 0 && tok.isWord("LIMIT")
			renames = renames || tok.isWord("AS")
		case tokenMark:
			switch tok.mark {
			case '(':
				closers = append(closers, ')')
			case '[':
				closers = append(closers, ']')
			case '{':
				closers = append(closers, '}')
			case ')', ']', '}':
				last := len(closers) - 1
				if last < 0 || rune(closers[last]) != tok.mark {
					return prepared{}, &UserError{Text: textQueryBrackets}
				}
				closers = closers[:last]
			}
		}
	}
}

// startsQuery reports whether tok may be the first token of a query.
func startsQuery(tok token) bool {
	return tok.isWord("SELECT") || tok.isWord("FROM") || tok.isWord("SHOW") || tok.isWord("WITH")
}

// tokenKind says what a token is.
type tokenKind uint8

const (
	tokenEnd    tokenKind = iota // the end of the query
	tokenWord                    // a run of letters, digits, '_' and '.'
	tokenQuoted                  // a string, or a name in backticks
	tokenMark                    // any other single character
)

// token is one token of a query.
type token struct {
	kind tokenKind
	word string // of a tokenWord
	mark rune   // of a tokenMark
}

// isWord reports whether t is the whole word upper, which is in ASCII upper
// case, in any ASCII case.
func (t token) isWord(upper string) bool {
	return t.kind == tokenWord && equalFoldASCII(t.word, upper)
}

// isMark reports whether t is the character mark.
func (t token) isMark(mark rune) bool { return t.kind == tokenMark && t.mark == mark }

// nrqlScanner reads a query as the tokens of ADR 0022 decision 3. Every
// character passes char or is part of a word, so a control character is
// found in strings and comments too.
type nrqlScanner struct {
	src string
	pos int
}

// next returns the next token after any white space and comments.
func (s *nrqlScanner) next() (token, error) {
	for s.pos < len(s.src) {
		switch {
		case s.has("--"), s.has("//"):
			if err := s.lineComment(); err != nil {
				return token{}, err
			}
			continue
		case s.has("/*"):
			if err := s.blockComment(); err != nil {
				return token{}, err
			}
			continue
		}
		if word := s.word(); word != "" {
			return token{kind: tokenWord, word: word}, nil
		}
		r, err := s.char()
		if err != nil {
			return token{}, err
		}
		switch r {
		case ' ', '\t', '\n', '\r':
		case '\'', '"', '`':
			return token{kind: tokenQuoted}, s.quoted(r)
		default:
			return token{kind: tokenMark, mark: r}, nil
		}
	}
	return token{kind: tokenEnd}, nil
}

// has reports whether the rest of the query starts with prefix.
func (s *nrqlScanner) has(prefix string) bool {
	return strings.HasPrefix(s.src[s.pos:], prefix)
}

// char reads one character and refuses invalid UTF-8 and every control
// character but a tab, a line feed and a carriage return.
func (s *nrqlScanner) char() (rune, error) {
	r, size := utf8.DecodeRuneInString(s.src[s.pos:])
	invalid := r == utf8.RuneError && size <= 1
	if invalid || unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
		return 0, &UserError{Text: textQueryCharacter}
	}
	s.pos += size
	return r, nil
}

// word reads the word that starts here, "" when none does.
func (s *nrqlScanner) word() string {
	rest := s.src[s.pos:]
	end := strings.IndexFunc(rest, func(r rune) bool { return !isWordRune(r) })
	if end < 0 {
		end = len(rest)
	}
	s.pos += end
	return rest[:end]
}

// lineComment reads to the line end, a line feed or a carriage return, or to
// the end of the query.
func (s *nrqlScanner) lineComment() error {
	for s.pos < len(s.src) {
		r, err := s.char()
		if err != nil {
			return err
		}
		if r == '\n' || r == '\r' {
			return nil
		}
	}
	return nil
}

// blockComment reads a comment from its "/*" through the first "*/".
func (s *nrqlScanner) blockComment() error {
	s.pos += len("/*")
	for s.pos < len(s.src) {
		if s.has("*/") {
			s.pos += len("*/")
			return nil
		}
		if _, err := s.char(); err != nil {
			return err
		}
	}
	return &UserError{Text: textQueryUnclosed}
}

// quoted reads the rest of a string or backtick name through its closing
// quote. In a string a backslash takes the next character with it.
func (s *nrqlScanner) quoted(quote rune) error {
	escaped := false
	for s.pos < len(s.src) {
		r, err := s.char()
		switch {
		case err != nil:
			return err
		case escaped:
			escaped = false
		case r == quote:
			return nil
		case r == '\\' && quote != '`':
			escaped = true
		}
	}
	return &UserError{Text: textQueryUnclosed}
}

// isWordRune reports whether r is part of a word. Any Unicode letter is, so a
// name in another script is one word; of the digits only the ASCII ones are.
func isWordRune(r rune) bool {
	return r == '_' || r == '.' || '0' <= r && r <= '9' || unicode.IsLetter(r)
}

// equalFoldASCII reports whether a and b are equal when A to Z are taken as a
// to z. strings.EqualFold would also take U+017F, the long s, for an s.
func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

// lowerASCII returns c in lower case when it is one of A to Z.
func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}
