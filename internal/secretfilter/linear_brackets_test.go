package secretfilter_test

import (
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// TestTextLinearOnBracketValues runs 4 MiB inputs built to make the bracket
// values of ADR 0013 §5 rescan the line: values that start with '{' or '['
// followed by more brackets, strings and markers. The bracket ends come from
// one pass per line, so each input runs in linear time; the bound is far
// above a linear run and far below a quadratic one.
func TestTextLinearOnBracketValues(t *testing.T) {
	if testing.Short() {
		t.Skip("4 MiB inputs")
	}
	const limit = 20 * time.Second
	units := map[string]string{
		"arrays of objects":           "pwd: [{",
		"double braces":               "pwd: {{",
		"brackets then text":          "pwd: [a",
		"objects in arrays, strings":  `password: [{"a":`,
		"escaped strings in brackets": `pwd: [{\"a]\":`,
		"closers of the other kind":   "pwd: [{]",
		"markers in brackets":         "pwd: {[REDACTED:secret]",
		"matched brackets":            "pwd: [a] ",
		"redacted brackets read on":   "pwd:{[REDACTED:secret]}",
		"redacted brackets then text": "pwd: [[REDACTED:secret]]x ",
	}
	for name, unit := range units {
		in := strings.Repeat(unit, secretfilter.MaxInput/len(unit))
		start := time.Now()
		if _, err := secretfilter.Text(in, secretfilter.Options{}); err != nil {
			t.Fatalf("%s: Text: %v", name, err)
		}
		if d := time.Since(start); d > limit {
			t.Errorf("%s: Text took %v on 4 MiB, want under %v", name, d, limit)
		} else {
			t.Logf("%s: %v", name, d)
		}
	}
}
