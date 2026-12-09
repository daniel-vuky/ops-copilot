package manifest

import (
	"encoding/json"
	"errors"
	"io"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// walker reads one JSON document token by token (ADR 0016 decision 8).
// Every structural token passes its depth counter, skipped values
// included, and nesting deeper than stacks.MaxDepth refuses the file with
// ReasonTooDeep. Nothing but a scalar is decoded: objects and arrays are
// handled one member or element at a time, and skipped token by token.
//
// Its methods return a *stacks.ParseError for a refused file, or the
// error of the reader unchanged.
type walker struct {
	dec   *json.Decoder
	depth int
}

// newWalker returns a walker over r.
func newWalker(r io.Reader) *walker {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	return &walker{dec: dec}
}

// next returns the next token and counts its depth.
func (w *walker) next() (json.Token, error) {
	t, err := w.dec.Token()
	if err != nil {
		return nil, jsonError(err)
	}
	if d, ok := t.(json.Delim); ok {
		switch d {
		case '{', '[':
			w.depth++
			if w.depth > stacks.MaxDepth {
				return nil, &stacks.ParseError{Reason: stacks.ReasonTooDeep}
			}
		case '}', ']':
			w.depth--
		}
	}
	return t, nil
}

// document reads the whole input as one JSON object: fn is called with
// each top-level member's key and must consume its value. A first token
// other than '{' (an array or a scalar) refuses the file with
// ReasonUnknownFormat before any depth builds; anything but blanks after
// the object refuses it with ReasonInvalidJSON.
func (w *walker) document(fn func(key string) error) error {
	t, err := w.next()
	if err != nil {
		return err
	}
	if t != json.Delim('{') {
		return unknownFormat()
	}
	if err := w.members(fn); err != nil {
		return err
	}
	return w.end()
}

// end checks that only blanks are left.
func (w *walker) end() error {
	_, err := w.dec.Token()
	switch {
	case err == nil:
		return invalidJSON()
	case errors.Is(err, io.EOF):
		return nil
	}
	return jsonError(err)
}

// members calls fn with the key of each member of the object whose '{'
// was just read, then reads its '}'. fn must consume the member's value.
func (w *walker) members(fn func(key string) error) error {
	for {
		t, err := w.next()
		if err != nil {
			return err
		}
		key, ok := t.(string)
		if !ok {
			// The decoder allows only a string key or '}' here; anything
			// else is refused rather than trusted to end the object.
			if t != json.Delim('}') {
				return invalidJSON()
			}
			return nil
		}
		if err := fn(key); err != nil {
			return err
		}
	}
}

// elements calls fn once per element of the array whose '[' was just
// read, then reads its ']'. fn must consume the element.
//
// More reports true on any error, truncated input included (encoding/json
// on json/v2, as the pinned Go builds it), so the error comes back through
// fn's first next(). The closing next() below reads the ']', or reports a
// mismatched close such as '}'.
func (w *walker) elements(fn func() error) error {
	for w.dec.More() {
		if err := fn(); err != nil {
			return err
		}
	}
	_, err := w.next() // ']', or the error that ended the input
	return err
}

// object reads an object value member by member through fn; any other
// value refuses the file with ReasonUnknownFormat.
func (w *walker) object(fn func(key string) error) error {
	t, err := w.next()
	if err != nil {
		return err
	}
	if t != json.Delim('{') {
		return unknownFormat()
	}
	return w.members(fn)
}

// array reads an array value element by element through fn; any other
// value refuses the file with ReasonUnknownFormat.
func (w *walker) array(fn func() error) error {
	t, err := w.next()
	if err != nil {
		return err
	}
	if t != json.Delim('[') {
		return unknownFormat()
	}
	return w.elements(fn)
}

// arrayOrNull reads an array value element by element through fn, or a
// null as an array without elements; any other value refuses the file
// with ReasonUnknownFormat.
func (w *walker) arrayOrNull(fn func() error) error {
	t, err := w.next()
	if err != nil {
		return err
	}
	switch t {
	case nil:
		return nil
	case json.Delim('['):
		return w.elements(fn)
	}
	return unknownFormat()
}

// scalar reads a scalar value: a string, a json.Number, a bool or nil. An
// object or an array refuses the file with ReasonUnknownFormat.
func (w *walker) scalar() (json.Token, error) {
	t, err := w.next()
	if err != nil {
		return nil, err
	}
	if _, ok := t.(json.Delim); ok {
		return nil, unknownFormat()
	}
	return t, nil
}

// str reads a string value; any other value refuses the file with
// ReasonUnknownFormat.
func (w *walker) str() (string, error) {
	t, err := w.scalar()
	if err != nil {
		return "", err
	}
	s, ok := t.(string)
	if !ok {
		return "", unknownFormat()
	}
	return s, nil
}

// skip reads the next value without keeping it, token by token.
func (w *walker) skip() error {
	t, err := w.next()
	if err != nil {
		return err
	}
	if t != json.Delim('{') && t != json.Delim('[') {
		return nil
	}
	for level := 1; level > 0; {
		t, err := w.next()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			level++
		case json.Delim('}'), json.Delim(']'):
			level--
		}
	}
	return nil
}

// jsonError maps a decoder error: a *stacks.ParseError (from the text
// reader) is kept; a syntax error or input that ends early becomes
// ReasonInvalidJSON; any other error is the reader's, returned unchanged.
func jsonError(err error) error {
	var pe *stacks.ParseError
	var se *json.SyntaxError
	switch {
	case errors.As(err, &pe):
		return pe
	case errors.As(err, &se), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return invalidJSON()
	}
	return err
}

func invalidJSON() error   { return &stacks.ParseError{Reason: stacks.ReasonInvalidJSON} }
func unknownFormat() error { return &stacks.ParseError{Reason: stacks.ReasonUnknownFormat} }
