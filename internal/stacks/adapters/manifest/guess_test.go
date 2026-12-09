package manifest

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

func TestGuess(t *testing.T) {
	t.Parallel()

	const (
		npm      = stacks.Npm
		composer = stacks.Packagist
		pypi     = stacks.PyPI
	)
	tests := []struct {
		eco        stacks.Ecosystem
		file       stacks.FileName
		constraint string
		want       string
		exact      bool
	}{
		// npm package.json.
		{npm, stacks.PackageJSON, "1.2", "1.2.0", false},
		{npm, stacks.PackageJSON, "1", "1.0.0", false},
		{npm, stacks.PackageJSON, "1.2.3", "1.2.3", true},
		{npm, stacks.PackageJSON, " 1.2.3 ", "1.2.3", true},
		{npm, stacks.PackageJSON, "=1.2.3", "1.2.3", true},
		{npm, stacks.PackageJSON, "v1.2.3", "1.2.3", true},
		{npm, stacks.PackageJSON, "1.2.3-beta.1", "1.2.3-beta.1", true},
		{npm, stacks.PackageJSON, "^7.0.0", "7.0.0", false},
		{npm, stacks.PackageJSON, "~4.6", "4.6", false},
		{npm, stacks.PackageJSON, ">=2.1.0 <3", "2.1.0", false},
		{npm, stacks.PackageJSON, ">= 1.0", "1.0", false},
		{npm, stacks.PackageJSON, "1.0 - 2.0", "1.0", false},
		{npm, stacks.PackageJSON, "^1 || ^2", "1", false},
		{npm, stacks.PackageJSON, "^2 || ^1.5", "1.5", false},
		{npm, stacks.PackageJSON, "^10.0.0 || ^9.1.0", "9.1.0", false},
		{npm, stacks.PackageJSON, "<2 || ^3", "", false},
		{npm, stacks.PackageJSON, "<2", "", false},
		{npm, stacks.PackageJSON, "<=2", "", false},
		{npm, stacks.PackageJSON, "!=1.0", "", false},
		{npm, stacks.PackageJSON, "*", "", false},
		{npm, stacks.PackageJSON, "x", "", false},
		{npm, stacks.PackageJSON, "", "", false},
		{npm, stacks.PackageJSON, "latest", "", false},
		{npm, stacks.PackageJSON, "^1.2.3 next", "", false},
		{npm, stacks.PackageJSON, ">=", "", false},
		{npm, stacks.PackageJSON, "^1 ||", "", false},
		{npm, stacks.PackageJSON, "1.2.x", "1.2.0", false},
		{npm, stacks.PackageJSON, "1.x", "1.0.0", false},
		{npm, stacks.PackageJSON, "^1.x", "1.0", false},
		{npm, stacks.PackageJSON, ">1.2.3", "1.2.3", false},
		{npm, stacks.PackageJSON, "1..2", "", false},
		{npm, stacks.PackageJSON, "1.2.", "", false},
		{npm, stacks.PackageJSON, "^1..2 || ^3", "", false},
		{npm, stacks.PackageJSON, "1.2..3-beta", "", false},
		// Composer composer.json.
		{composer, stacks.ComposerJSON, "1.2", "1.2", true},
		{composer, stacks.ComposerJSON, "v1.2.3", "1.2.3", true},
		{composer, stacks.ComposerJSON, "==1.2.3", "1.2.3", true},
		{composer, stacks.ComposerJSON, "^5.4|^6.0", "5.4", false},
		{composer, stacks.ComposerJSON, "^5.4 || ^6.0", "5.4", false},
		{composer, stacks.ComposerJSON, ">=1.2,<2", "1.2", false},
		{composer, stacks.ComposerJSON, "^7.4@dev", "7.4", false},
		{composer, stacks.ComposerJSON, "1.0.0 as 2.0.0", "1.0.0", true},
		{composer, stacks.ComposerJSON, "1.2.3#abc123", "1.2.3", true},
		{composer, stacks.ComposerJSON, "1.0.*", "1.0.0", false},
		{composer, stacks.ComposerJSON, "dev-main", "", false},
		{composer, stacks.ComposerJSON, "dev-main#abc123", "", false},
		{composer, stacks.ComposerJSON, "2.x-dev", "", false},
		{composer, stacks.ComposerJSON, "dev-main as 1.0.x-dev", "", false},
		{composer, stacks.ComposerJSON, "*", "", false},
		{composer, stacks.ComposerJSON, "@dev", "", false},
		{composer, stacks.ComposerJSON, "1..2", "", false},
		// PyPI requirements.txt.
		{pypi, stacks.Requirements, "==1.2", "1.2", true},
		{pypi, stacks.Requirements, "===1.0", "1.0", true},
		{pypi, stacks.Requirements, "==1.2.*", "1.2.0", false},
		{pypi, stacks.Requirements, "~=1.4.2", "1.4.2", false},
		{pypi, stacks.Requirements, ">=1.4,!=1.5,<2", "1.4", false},
		{pypi, stacks.Requirements, "!=1.5", "", false},
		{pypi, stacks.Requirements, "", "", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.eco)+"/"+string(tt.file)+"/"+tt.constraint, func(t *testing.T) {
			t.Parallel()
			got, exact := guess(tt.eco, tt.file, tt.constraint)
			if got != tt.want || exact != tt.exact {
				t.Fatalf("guess(%q) = %q, %v; want %q, %v", tt.constraint, got, exact, tt.want, tt.exact)
			}
		})
	}
}

func TestGuessIsLinear(t *testing.T) {
	t.Parallel()

	var b strings.Builder
	for i := 0; ; i++ {
		alt := "^" + strconv.Itoa(1000000-i) + ".0.0"
		if b.Len()+len(alt)+4 > stacks.MaxLineBytes {
			break
		}
		if i > 0 {
			b.WriteString(" || ")
		}
		b.WriteString(alt)
	}
	spec := b.String()
	lowest := spec[strings.LastIndex(spec, "^")+1:]

	start := time.Now()
	got, exact := guess(stacks.Npm, stacks.PackageJSON, spec)
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("guess took %v on %d bytes, want under 100ms", d, len(spec))
	}
	if got != lowest || exact {
		t.Fatalf("guess = %q, %v; want %q, false", got, exact, lowest)
	}

	got, exact = guess(stacks.Npm, stacks.PackageJSON, strings.Repeat("1", stacks.MaxLineBytes+1))
	if got != "" || exact {
		t.Fatalf("guess over the bound = %q, %v; want \"\", false", got, exact)
	}
	got, exact = guess(stacks.Npm, stacks.PackageJSON, "^"+strings.Repeat("1.", 5<<20)+"1")
	if got != "" || exact {
		t.Fatalf("guess of 10 MB = %q, %v; want \"\", false", got, exact)
	}
}
