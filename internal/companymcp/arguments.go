package companymcp

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
)

// maxArgsBytes is the largest argument document of a call (ADR 0021 decision
// 1, ADR 0023 decision 6).
const maxArgsBytes = 64 << 10

// The fixed texts that refuse the arguments of a call, one for each rule of
// ADR 0023 decision 6. None repeats a part of the arguments.
const (
	textArgsLarge  = "The arguments are over 64 KiB"
	textObject     = "The arguments must be one JSON object in valid UTF-8, with no member given twice"
	textUndeclared = "An argument is not in the tool's input schema; use the names there, in the same letter case"
	textSpelling   = "An argument is the repository argument in another letter case; leave it out"
	textOffset     = OffsetArg + " must be a whole number from 0 to 2147483647"
	textRepository = "The repository argument must be exactly one of the repositories in the tool's input schema"
)

// checkedCall is a call that may leave.
type checkedCall struct {
	// args is what is forwarded: the arguments written again from what was
	// checked, without result_offset.
	args json.RawMessage
	// offset is result_offset, 0 when it was not given.
	offset int
}

// check checks the arguments of a call of f for a project with repos, which
// are read at call time (ADR 0023 decision 6). repoArg must be a string that
// is one of repos byte for byte. Its error is a *UserError with a fixed text.
//
// Only what was checked is forwarded, so the company MCP has no second member,
// spelling or encoding to read in place of the checked one. A second spelling
// is refused even when the company's own schema has it.
func check(f fitTool, repoArg string, repos []string, raw json.RawMessage) (checkedCall, error) {
	if len(raw) > maxArgsBytes {
		return checkedCall{}, &UserError{Text: textArgsLarge}
	}
	args, ok := decodeObject(raw)
	if !ok {
		return checkedCall{}, &UserError{Text: textObject}
	}
	offset, given := args[OffsetArg]
	delete(args, OffsetArg)

	undeclared, spelling := false, false
	for name := range args {
		if _, ok := f.properties[name]; !ok {
			undeclared = true
		} else if isSecondSpelling(name, repoArg) {
			spelling = true
		}
	}
	switch {
	case undeclared:
		return checkedCall{}, &UserError{Text: textUndeclared}
	case spelling:
		return checkedCall{}, &UserError{Text: textSpelling}
	}

	var call checkedCall
	if given {
		if call.offset, ok = wholeNumber(offset); !ok {
			return checkedCall{}, &UserError{Text: textOffset}
		}
	}
	if repo, ok := args[repoArg].(string); !ok || !slices.Contains(repos, repo) {
		return checkedCall{}, &UserError{Text: textRepository}
	}
	var err error
	if call.args, err = encodeJSON(args); err != nil {
		return checkedCall{}, &UserError{Text: textObject}
	}
	return call, nil
}

// wholeNumber returns a decoded JSON value that is a number of digits only,
// from 0 to 2^31-1.
func wholeNumber(value any) (int, bool) {
	number, ok := value.(json.Number)
	if !ok || strings.HasPrefix(number.String(), "-") {
		return 0, false
	}
	n, err := strconv.Atoi(number.String())
	if err != nil || n > math.MaxInt32 {
		return 0, false
	}
	return n, true
}
