package stacks

import (
	"errors"
	"strconv"
)

// Errors of the Service. The HTTP adapter maps them to the codes of ADR
// 0007 §6, ADR 0008 and ADR 0016 decision 10. Their text never holds a
// package name, a version, a file name from the client or file content.
var (
	// ErrNotFound reports an unknown project, or a file or hand entry
	// that is unknown or belongs to another project (404 not_found).
	ErrNotFound = errors.New("stacks: not found")
	// ErrUnassigned reports a write to the stack of "Unassigned", which
	// has none (400 bad_request; ADR 0016 decision 13).
	ErrUnassigned = errors.New("stacks: the Unassigned project has no stack")
	// ErrBusy reports an upload that found no parse slot within its wait
	// (503 busy with Retry-After: 5; ADR 0016 decisions 9 and 10).
	ErrBusy = errors.New("stacks: busy")
	// ErrTooLarge reports a file over STACK_MAX_FILE_MB (413 too_large).
	ErrTooLarge = errors.New("stacks: file too large")
	// ErrTooManyEntries reports a hand entry past MaxHandEntries (400
	// bad_request).
	ErrTooManyEntries = errors.New("stacks: too many hand entries")
	// ErrDuplicate reports a hand entry equal, after normalisation, to one
	// the project already has (409 duplicate). The Repository returns it
	// from the unique index.
	ErrDuplicate = errors.New("stacks: duplicate hand entry")
)

// InvalidEntryError reports a hand entry that breaks a rule of ADR 0016
// decision 12 (400 bad_request). Reason is a fixed phrase that never
// quotes the entry, so the error may be shown and logged.
type InvalidEntryError struct {
	Reason string
}

// Error implements error.
func (e *InvalidEntryError) Error() string {
	return "stacks: invalid entry: " + e.Reason
}

// The reasons of a ParseError: fixed strings shown to the client as they
// are (ADR 0016 decision 15). A new reason must also be added to
// knownReason, or the service maps it to ReasonInternal.
const (
	ReasonInvalidJSON        = "the file is not valid JSON"
	ReasonTooDeep            = "the file nests deeper than 64 levels"
	ReasonLineTooLong        = "a line is longer than 64 KiB"
	ReasonTooMany            = "the file lists more than 20,000 packages"
	ReasonBadEntry           = "an entry has a name or version that is not printable ASCII or is too long"
	ReasonNotUTF8            = "the file is not UTF-8 text"
	ReasonUnsupportedVersion = "this lockfile version is not supported"
	ReasonUnknownFormat      = "the file is not in the format its name calls for"
	ReasonYAMLFeature        = "the file uses YAML features pnpm does not write " +
		"(anchors, aliases, tags or inline values)"
	ReasonInternal = "the file could not be read"
)

// knownReason reports whether r is one of the Reason constants.
func knownReason(r string) bool {
	switch r {
	case ReasonInvalidJSON, ReasonTooDeep, ReasonLineTooLong, ReasonTooMany, ReasonBadEntry,
		ReasonNotUTF8, ReasonUnsupportedVersion, ReasonUnknownFormat, ReasonYAMLFeature, ReasonInternal:
		return true
	}
	return false
}

// ParseError reports a file the parser refuses (400 bad_request; ADR 0016
// decisions 4, 6 and 8). Reason is one of the Reason constants; Line is
// the 1-based line it was found on, or 0 when none applies. It never holds
// file content, so it may be shown and logged.
type ParseError struct {
	Reason string
	Line   int
}

// Message returns the text shown to the client: Reason, followed by
// " (line N)" when Line is positive.
func (e *ParseError) Message() string {
	if e.Line > 0 {
		return e.Reason + " (line " + strconv.Itoa(e.Line) + ")"
	}
	return e.Reason
}

// Error implements error.
func (e *ParseError) Error() string {
	return "stacks: " + e.Message()
}
